package hubchat

import (
	"context"
	"strings"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

// VisibilityScope captures the DECISIONS #20 minimal public-channel visibility intersection.
type VisibilityScope struct {
	ConversationVisibility string   `json:"conversation_visibility"` // "space" | "private"
	GuardPolicy            string   `json:"guard_policy"`
	EffectivePrincipals    []string `json:"effective_principals"`
	StrippedPrivateACL     bool     `json:"stripped_private_acl"`
}

// BuildEffectiveVisibilityScope enforces DECISIONS #20 (zero-leak default in public #channels):
// when conv.Visibility == "space", effective principals are strictly narrowed to ["space:<key>"]
// using extsdk.DerivePublicChannelPrincipal, stripping individual user/department/owner privileges
// so restricted files can never leak.
func BuildEffectiveVisibilityScope(conv *Conversation, principal extsdk.Principal) VisibilityScope {
	spaceKey := strings.TrimSpace(conv.SpaceID)
	if spaceKey == "" {
		spaceKey = strings.TrimSpace(conv.SpaceSlug)
	}
	if spaceKey == "" {
		spaceKey = "default"
	}
	if extsdk.IsPublicChannelVisibility(conv.Visibility) {
		derived := extsdk.DerivePublicChannelPrincipal(principal, spaceKey, nil)
		effective := []string{"space:" + spaceKey}
		if raw, ok := derived.Attr("caller_principals"); ok {
			if list, ok := raw.([]string); ok && len(list) > 0 {
				effective = append([]string(nil), list...)
			}
		}
		return VisibilityScope{
			ConversationVisibility: "space",
			GuardPolicy:            GuardPolicyDEC20Public,
			EffectivePrincipals:    effective,
			StrippedPrivateACL:     true,
		}
	}
	principals := []string{"space:" + spaceKey}
	if uid := strings.TrimSpace(principal.UserID); uid != "" {
		principals = append(principals, "user:"+uid)
	}
	return VisibilityScope{
		ConversationVisibility: "private",
		GuardPolicy:            GuardPolicyPrivate,
		EffectivePrincipals:    principals,
		StrippedPrivateACL:     false,
	}
}

func isOrgAdmin(p extsdk.Principal) bool {
	if p.IsPublicChannelPrincipal() {
		return false
	}
	role := strings.ToLower(strings.TrimSpace(p.Role))
	return role == extsdk.RoleOwner || role == extsdk.RoleAdmin
}

func requireAuthenticated(p extsdk.Principal) error {
	if strings.TrimSpace(p.UserID) == "" {
		return ErrForbidden
	}
	return nil
}

func authorizeOrg(p extsdk.Principal, targetOrgID string) error {
	pOrg := strings.TrimSpace(p.OrgID)
	tOrg := strings.TrimSpace(targetOrgID)
	if tOrg != "" && pOrg != tOrg {
		return ErrForbidden
	}
	return nil
}

func isWriteSpaceRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "write", "member", "editor", "admin", "owner", "*":
		return true
	default:
		return false
	}
}

func isReadSpaceRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "read", "viewer", "observer", "write", "member", "editor", "admin", "owner", "*":
		return true
	default:
		return false
	}
}

func publicChannelSpaceID(p extsdk.Principal) string {
	if raw, ok := p.Attr("public_space_id"); ok {
		if s, ok := raw.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	if strings.HasPrefix(p.UserID, "space:") {
		return strings.TrimSpace(strings.TrimPrefix(p.UserID, "space:"))
	}
	return ""
}

// authorizeSpace enforces Principal authentication, role/scope write gating, and SpaceACL checks.
func authorizeSpace(p extsdk.Principal, spaceID, spaceSlug string, needWrite bool) error {
	if err := requireAuthenticated(p); err != nil {
		return err
	}
	if p.IsPublicChannelPrincipal() {
		if needWrite {
			return ErrForbidden
		}
		pubSpace := publicChannelSpaceID(p)
		if pubSpace == "" {
			return ErrForbidden
		}
		sid := strings.TrimSpace(spaceID)
		sslug := strings.TrimSpace(spaceSlug)
		if (sid != "" && sid == pubSpace) || (sslug != "" && sslug == pubSpace) {
			return nil
		}
		return ErrForbidden
	}
	if needWrite {
		if len(p.Scopes) > 0 && !p.HasScope("space:write") && !p.HasScope("write") && !p.HasScope("*") {
			return ErrForbidden
		}
	}

	if isOrgAdmin(p) {
		return nil
	}

	// Check explicit SpaceRoles map when present on the Principal.
	if len(p.SpaceRoles) > 0 {
		matchedRole := ""
		spaceID = strings.TrimSpace(spaceID)
		spaceSlug = strings.TrimSpace(spaceSlug)
		if spaceID != "" {
			if r, ok := p.SpaceRoles[spaceID]; ok {
				matchedRole = r
			}
		}
		if matchedRole == "" && spaceSlug != "" {
			if r, ok := p.SpaceRoles[spaceSlug]; ok {
				matchedRole = r
			}
		}
		if matchedRole == "" {
			if r, ok := p.SpaceRoles["*"]; ok {
				matchedRole = r
			}
		}
		if matchedRole == "" {
			// When a principal carries explicit SpaceRoles, deny writes to unscoped targets
			// and deny access to any space not granted in SpaceRoles.
			if needWrite || spaceID != "" || spaceSlug != "" {
				return ErrForbidden
			}
			// For read of an org-wide (spaceless) resource, require at least one readable space role.
			hasAnyRead := false
			for _, r := range p.SpaceRoles {
				if isReadSpaceRole(r) {
					hasAnyRead = true
					break
				}
			}
			if !hasAnyRead {
				return ErrForbidden
			}
			return nil
		} else {
			if needWrite {
				if !isWriteSpaceRole(matchedRole) {
					return ErrForbidden
				}
				return nil
			}
			if !isReadSpaceRole(matchedRole) {
				return ErrForbidden
			}
			return nil
		}
	}

	// When no SpaceRoles map is supplied, enforce principal.SpaceSlug boundary if both are set.
	pSpace := strings.TrimSpace(p.SpaceSlug)
	tSpace := strings.TrimSpace(spaceSlug)
	if pSpace != "" && tSpace != "" && pSpace != tSpace {
		return ErrForbidden
	}

	// Reject read-only org roles (e.g. viewer) on write operations when not explicitly elevated via SpaceRoles.
	if needWrite {
		role := strings.ToLower(strings.TrimSpace(p.Role))
		if role == extsdk.RoleViewer || role == "observer" || role == extsdk.RoleChannelPublic {
			return ErrForbidden
		}
	}
	return nil
}

// allowedSpaceSlugsForPrincipal extracts explicitly allowed space keys if the principal is restricted.
// Returns (restricted=false, nil) when the principal is an org admin or carries no explicit space filter.
func allowedSpaceKeysForPrincipal(p extsdk.Principal) (bool, []string) {
	if p.IsPublicChannelPrincipal() {
		pubSpace := publicChannelSpaceID(p)
		if pubSpace == "" {
			return true, nil
		}
		return true, []string{pubSpace}
	}
	if isOrgAdmin(p) {
		return false, nil
	}
	if len(p.SpaceRoles) > 0 {
		if _, wildcard := p.SpaceRoles["*"]; wildcard {
			return false, nil
		}
		out := make([]string, 0, len(p.SpaceRoles))
		for k, role := range p.SpaceRoles {
			k = strings.TrimSpace(k)
			if k != "" && isReadSpaceRole(role) {
				out = append(out, k)
			}
		}
		return true, out
	}
	if s := strings.TrimSpace(p.SpaceSlug); s != "" {
		return true, []string{s}
	}
	return false, nil
}

func (p *Plugin) authorizeConversation(ctx context.Context, principal extsdk.Principal, conv *Conversation) error {
	if conv == nil {
		return ErrNotFound
	}
	if err := requireAuthenticated(principal); err != nil {
		return err
	}
	if err := authorizeOrg(principal, conv.OrgID); err != nil {
		return err
	}
	if err := authorizeSpace(principal, conv.SpaceID, conv.SpaceSlug, false); err != nil {
		return err
	}
	if strings.EqualFold(conv.Visibility, "space") {
		return nil
	}
	if principal.IsPublicChannelPrincipal() {
		return ErrForbidden
	}
	ok, err := p.store.IsParticipant(ctx, conv.ID, principal.UserID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrForbidden
	}
	return nil
}

func (p *Plugin) authorizeConversationPost(ctx context.Context, principal extsdk.Principal, conv *Conversation) error {
	if err := p.authorizeConversation(ctx, principal, conv); err != nil {
		return err
	}
	if err := authorizeSpace(principal, conv.SpaceID, conv.SpaceSlug, true); err != nil {
		return err
	}
	if strings.EqualFold(conv.Status, "archived") {
		return ErrArchived
	}

	part, err := p.store.GetParticipant(ctx, conv.ID, "user", principal.UserID)
	if err != nil && err != ErrNotFound {
		return err
	}
	if part != nil {
		if strings.EqualFold(part.Status, "muted") || strings.EqualFold(part.Status, "left") {
			if !isOrgAdmin(principal) && conv.OwnerID != principal.UserID {
				return ErrForbidden
			}
		}
		if strings.EqualFold(part.Role, "observer") {
			if !isOrgAdmin(principal) && conv.OwnerID != principal.UserID {
				return ErrForbidden
			}
		}
	}

	if strings.EqualFold(conv.PostingPolicy, "moderators_only") {
		if isOrgAdmin(principal) || (conv.OwnerID != "" && conv.OwnerID == principal.UserID) {
			return nil
		}
		if part != nil && strings.EqualFold(part.Status, "active") &&
			(strings.EqualFold(part.Role, "owner") || strings.EqualFold(part.Role, "moderator")) {
			return nil
		}
		return ErrForbidden
	}
	return nil
}

func (p *Plugin) authorizeConversationManage(ctx context.Context, principal extsdk.Principal, conv *Conversation) error {
	if err := p.authorizeConversation(ctx, principal, conv); err != nil {
		return err
	}
	if err := authorizeSpace(principal, conv.SpaceID, conv.SpaceSlug, true); err != nil {
		return err
	}
	if isOrgAdmin(principal) || (conv.OwnerID != "" && conv.OwnerID == principal.UserID) {
		return nil
	}
	part, err := p.store.GetParticipant(ctx, conv.ID, "user", principal.UserID)
	if err != nil && err != ErrNotFound {
		return err
	}
	if part != nil && strings.EqualFold(part.Status, "active") &&
		(strings.EqualFold(part.Role, "owner") || strings.EqualFold(part.Role, "moderator")) {
		return nil
	}
	return ErrForbidden
}

func (p *Plugin) authorizeMessageMutate(ctx context.Context, principal extsdk.Principal, conv *Conversation, msg *Message) error {
	if err := p.authorizeConversation(ctx, principal, conv); err != nil {
		return err
	}
	if err := authorizeSpace(principal, conv.SpaceID, conv.SpaceSlug, true); err != nil {
		return err
	}
	if strings.EqualFold(conv.Status, "archived") {
		return ErrArchived
	}
	if msg != nil && strings.EqualFold(msg.SenderType, "user") && strings.TrimSpace(msg.SenderID) != "" && msg.SenderID == principal.UserID {
		return nil
	}
	return p.authorizeConversationManage(ctx, principal, conv)
}

func isOwnerOrOrgAdmin(principal extsdk.Principal, conv *Conversation) bool {
	if isOrgAdmin(principal) {
		return true
	}
	return conv != nil && strings.TrimSpace(conv.OwnerID) != "" && conv.OwnerID == principal.UserID
}

func authorizeAgentProfile(principal extsdk.Principal, prof *AgentProfile, needWrite bool) error {
	if prof == nil {
		return ErrNotFound
	}
	if err := requireAuthenticated(principal); err != nil {
		return err
	}
	if err := authorizeOrg(principal, prof.OrgID); err != nil {
		return err
	}
	return authorizeSpace(principal, prof.SpaceID, prof.SpaceSlug, needWrite)
}

func authorizeGroup(principal extsdk.Principal, g *ConversationGroup, needWrite bool) error {
	if g == nil {
		return ErrNotFound
	}
	if err := requireAuthenticated(principal); err != nil {
		return err
	}
	if err := authorizeOrg(principal, g.OrgID); err != nil {
		return err
	}
	return authorizeSpace(principal, g.SpaceID, g.SpaceSlug, needWrite)
}
