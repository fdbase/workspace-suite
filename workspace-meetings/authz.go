package meetings

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

type accessLevel int

const (
	accessRead accessLevel = iota + 1
	accessWrite
	accessAdmin
)

// requireAuthenticated verifies that principal carries both a UserID and OrgID.
func requireAuthenticated(p extsdk.Principal) error {
	if strings.TrimSpace(p.UserID) == "" || strings.TrimSpace(p.OrgID) == "" {
		return fmt.Errorf("%w: authenticated principal with user_id and org_id is required", ErrUnauthorized)
	}
	return nil
}

func principalAttrString(p extsdk.Principal, key string) string {
	v, ok := p.Attr(key)
	if !ok || v == nil {
		return ""
	}
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

// authorizeAccess checks OrgID tenant isolation, RBAC role, scopes, public_space_id/space_id attrs,
// SpaceRoles, and SpaceSlug ACL with fail-closed semantics.
func authorizeAccess(p extsdk.Principal, targetOrgID, targetSpaceID, targetSpaceSlug string, level accessLevel) error {
	if err := requireAuthenticated(p); err != nil {
		return err
	}

	pOrg := strings.TrimSpace(p.OrgID)
	tOrg := strings.TrimSpace(targetOrgID)
	if tOrg != "" && !strings.EqualFold(pOrg, tOrg) {
		return fmt.Errorf("%w: cross-organization access denied", ErrForbidden)
	}

	// Scope checks when scopes are explicitly populated on the principal.
	if len(p.Scopes) > 0 {
		switch level {
		case accessRead:
			if !hasReadScope(p) {
				return fmt.Errorf("%w: principal lacks read scope", ErrForbidden)
			}
		case accessWrite, accessAdmin:
			if !hasWriteScope(p) {
				return fmt.Errorf("%w: principal lacks write scope", ErrForbidden)
			}
		}
	}

	isPublicChan := p.IsPublicChannelPrincipal()
	isOrgAdmin := !isPublicChan && isOrgAdminRole(p.Role)

	// DECISIONS #20: synthetic channel_public principal is strictly read-only.
	if isPublicChan && level != accessRead {
		return fmt.Errorf("%w: public channel principal is read-only", ErrForbidden)
	}

	// Admin-only operations (e.g. org-wide purge_raw_at compliance sweep).
	if level == accessAdmin && !isOrgAdmin {
		return fmt.Errorf("%w: admin or owner role required", ErrForbidden)
	}

	tSpaceID := strings.TrimSpace(targetSpaceID)
	tSpaceSlug := strings.TrimSpace(targetSpaceSlug)
	pubSpaceID := principalAttrString(p, "public_space_id")
	attrSpaceID := principalAttrString(p, "space_id")
	pSpaceSlug := strings.TrimSpace(p.SpaceSlug)

	// 1. Enforce DECISIONS #20 public_space_id binding strictly.
	if isPublicChan {
		if pubSpaceID == "" && len(p.SpaceRoles) == 0 && pSpaceSlug == "" {
			return fmt.Errorf("%w: public channel principal lacks space binding", ErrForbidden)
		}
		if pubSpaceID != "" && tSpaceID != "" && !strings.EqualFold(tSpaceID, pubSpaceID) {
			return fmt.Errorf("%w: public channel principal cannot access other space", ErrForbidden)
		}
	} else if pubSpaceID != "" && tSpaceID != "" && !strings.EqualFold(tSpaceID, pubSpaceID) && !isOrgAdmin {
		return fmt.Errorf("%w: public_space_id mismatch", ErrForbidden)
	}

	// 2. Enforce verified principal Attr("space_id") binding (protects legacy adopted tables without space_slug).
	if attrSpaceID != "" && tSpaceID != "" && !strings.EqualFold(tSpaceID, attrSpaceID) && !isOrgAdmin {
		roleByID, hasID := lookupExactSpaceRole(p.SpaceRoles, tSpaceID)
		if !hasID || !spaceRoleAllows(roleByID, level) {
			return fmt.Errorf("%w: principal space_id does not match target space", ErrForbidden)
		}
	}

	// 3. Evaluate SpaceRoles across BOTH targetSpaceID and targetSpaceSlug (never let one bypass a denial on the other).
	explicitSpaceGrant := false
	if len(p.SpaceRoles) > 0 && (tSpaceID != "" || tSpaceSlug != "") {
		roleByID, hasID := lookupExactSpaceRole(p.SpaceRoles, tSpaceID)
		roleBySlug, hasSlug := lookupExactSpaceRole(p.SpaceRoles, tSpaceSlug)
		wildRole, hasWild := lookupExactSpaceRole(p.SpaceRoles, "*")

		if hasID && !spaceRoleAllows(roleByID, level) {
			return fmt.Errorf("%w: space role %q does not permit requested operation", ErrForbidden, roleByID)
		}
		if hasSlug && !spaceRoleAllows(roleBySlug, level) {
			return fmt.Errorf("%w: space role %q does not permit requested operation", ErrForbidden, roleBySlug)
		}

		// If SpaceRoles carries UUID keys and targetSpaceID is provided, require targetSpaceID to be allowed.
		if tSpaceID != "" && !hasID && !hasWild && !isOrgAdmin && spaceRolesHasUUIDKeys(p.SpaceRoles) {
			return fmt.Errorf("%w: principal has no access to target space_id", ErrForbidden)
		}

		switch {
		case hasID && spaceRoleAllows(roleByID, level):
			explicitSpaceGrant = true
		case hasSlug && spaceRoleAllows(roleBySlug, level):
			explicitSpaceGrant = true
		case hasWild && spaceRoleAllows(wildRole, level):
			explicitSpaceGrant = true
		case isOrgAdmin:
			// Org admin/owner not explicitly denied on target space.
		default:
			return fmt.Errorf("%w: principal has no access to target space", ErrForbidden)
		}
	}

	// 4. Enforce pinned principal.SpaceSlug (cannot be bypassed by supplying an unrelated space_id,
	// and fails closed on legacy adopted rows lacking space_slug).
	if pSpaceSlug != "" && !isOrgAdmin {
		if tSpaceSlug != "" && !strings.EqualFold(pSpaceSlug, tSpaceSlug) {
			roleBySlug, hasSlug := lookupExactSpaceRole(p.SpaceRoles, tSpaceSlug)
			wildRole, hasWild := lookupExactSpaceRole(p.SpaceRoles, "*")
			if !((hasSlug && spaceRoleAllows(roleBySlug, level)) || (hasWild && spaceRoleAllows(wildRole, level))) {
				return fmt.Errorf("%w: cross-space access from %q to %q denied", ErrForbidden, pSpaceSlug, tSpaceSlug)
			}
		} else if len(p.SpaceRoles) == 0 && tSpaceSlug == "" && tSpaceID != "" {
			matchesAttr := attrSpaceID != "" && strings.EqualFold(tSpaceID, attrSpaceID)
			matchesPub := pubSpaceID != "" && strings.EqualFold(tSpaceID, pubSpaceID)
			matchesDeterministic := strings.EqualFold(tSpaceID, deterministicSpaceUUID(pOrg, pSpaceSlug))
			if !matchesAttr && !matchesPub && !matchesDeterministic {
				return fmt.Errorf("%w: principal scoped to %q cannot access space_id without matching space_slug", ErrForbidden, pSpaceSlug)
			}
		}
	}

	// 5. Enforce org-level role for write operations when not explicitly granted write via SpaceRoles.
	if level == accessWrite && !explicitSpaceGrant && strings.TrimSpace(p.Role) != "" {
		if !roleAllowsWrite(p.Role) {
			return fmt.Errorf("%w: role %q is read-only", ErrForbidden, p.Role)
		}
	}

	return nil
}

func hasReadScope(p extsdk.Principal) bool {
	return p.HasScope("space:read") || p.HasScope("read") || p.HasScope("meetings:read") || p.HasScope("space:write") || p.HasScope("write")
}

func hasWriteScope(p extsdk.Principal) bool {
	return p.HasScope("space:write") || p.HasScope("write") || p.HasScope("meetings:write")
}

func isOrgAdminRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case strings.ToLower(extsdk.RoleOwner), strings.ToLower(extsdk.RoleAdmin):
		return true
	default:
		return false
	}
}

func roleAllowsWrite(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case strings.ToLower(extsdk.RoleOwner),
		strings.ToLower(extsdk.RoleAdmin),
		strings.ToLower(extsdk.RoleFDE),
		strings.ToLower(extsdk.RoleMember),
		"editor", "write":
		return true
	default:
		return false
	}
}

func lookupExactSpaceRole(spaceRoles map[string]string, key string) (string, bool) {
	key = strings.TrimSpace(key)
	if len(spaceRoles) == 0 || key == "" {
		return "", false
	}
	if r, ok := spaceRoles[key]; ok {
		return r, true
	}
	for k, v := range spaceRoles {
		if strings.EqualFold(strings.TrimSpace(k), key) {
			return v, true
		}
	}
	return "", false
}

func spaceRolesHasUUIDKeys(spaceRoles map[string]string) bool {
	for k := range spaceRoles {
		if suitekit.IsUUID(strings.TrimSpace(k)) {
			return true
		}
	}
	return false
}

func spaceRoleAllows(spaceRole string, level accessLevel) bool {
	r := strings.ToLower(strings.TrimSpace(spaceRole))
	if r == "" || r == "none" || r == "deny" {
		return false
	}
	switch level {
	case accessRead:
		switch r {
		case "read", "viewer", "member", "editor", "write", "fde", "admin", "owner":
			return true
		default:
			return false
		}
	case accessWrite:
		switch r {
		case "member", "editor", "write", "fde", "admin", "owner":
			return true
		default:
			return false
		}
	case accessAdmin:
		switch r {
		case "admin", "owner":
			return true
		default:
			return false
		}
	default:
		return false
	}
}

// resolveCreateTenantScope validates and resolves canonical (orgID, spaceID, spaceSlug) for create operations.
// It rejects cross-org spoofing, ignores untrusted HTTP headers, blocks space_id/space_slug mismatch injection,
// enforces SpaceACL write permission, and never fabricates random UUIDs.
func resolveCreateTenantScope(p extsdk.Principal, reqOrgID, reqSpaceID, reqSpaceSlug string) (orgID, spaceID, spaceSlug string, err error) {
	if err := requireAuthenticated(p); err != nil {
		return "", "", "", err
	}
	orgID = strings.TrimSpace(p.OrgID)
	if rOrg := strings.TrimSpace(reqOrgID); rOrg != "" && !strings.EqualFold(rOrg, orgID) {
		return "", "", "", fmt.Errorf("%w: cannot create resource in another organization", ErrForbidden)
	}

	isOrgAdmin := !p.IsPublicChannelPrincipal() && isOrgAdminRole(p.Role)

	spaceSlug = strings.TrimSpace(reqSpaceSlug)
	if spaceSlug == "" {
		spaceSlug = strings.TrimSpace(p.SpaceSlug)
	}
	spaceID = strings.TrimSpace(reqSpaceID)
	verifiedSpaceID := extractVerifiedPrincipalSpaceID(p)
	if spaceID != "" && verifiedSpaceID != "" && !strings.EqualFold(spaceID, verifiedSpaceID) && !isOrgAdmin {
		return "", "", "", fmt.Errorf("%w: space_id does not match authenticated space context", ErrForbidden)
	}
	if spaceID == "" {
		spaceID = verifiedSpaceID
	}

	if spaceSlug == "" && spaceID == "" {
		return "", "", "", fmt.Errorf("%w: space_slug or space_id is required", ErrInvalidInput)
	}

	// Prevent non-admin callers from injecting an arbitrary victim space_id UUID.
	if spaceID != "" && !isOrgAdmin {
		roleByID, hasID := lookupExactSpaceRole(p.SpaceRoles, spaceID)
		wildRole, hasWild := lookupExactSpaceRole(p.SpaceRoles, "*")
		matchesVerified := verifiedSpaceID != "" && strings.EqualFold(spaceID, verifiedSpaceID)
		matchesDeterministic := spaceSlug != "" && strings.EqualFold(spaceID, deterministicSpaceUUID(orgID, spaceSlug))
		if !matchesVerified && !matchesDeterministic && !(hasID && spaceRoleAllows(roleByID, accessWrite)) && !(hasWild && spaceRoleAllows(wildRole, accessWrite)) {
			return "", "", "", fmt.Errorf("%w: space_id is not authorized by principal space claims", ErrForbidden)
		}
	}

	if err := authorizeAccess(p, orgID, spaceID, spaceSlug, accessWrite); err != nil {
		return "", "", "", err
	}

	// If caller (e.g. L2 iframe UI using get_context().spaceSlug) supplied an authorized space_slug
	// without a space_id UUID, derive a deterministic UUIDv5 bound to (orgID, spaceSlug) rather than
	// fabricating random per-row UUIDs.
	if spaceID == "" && spaceSlug != "" {
		spaceID = deterministicSpaceUUID(orgID, spaceSlug)
	}
	return orgID, spaceID, spaceSlug, nil
}

// extractVerifiedPrincipalSpaceID reads space_id strictly from verified extsdk.Principal claims
// (never from caller-controlled HTTP headers).
func extractVerifiedPrincipalSpaceID(p extsdk.Principal) string {
	if s := principalAttrString(p, "space_id"); s != "" {
		return s
	}
	if s := principalAttrString(p, "public_space_id"); s != "" {
		return s
	}
	if len(p.SpaceRoles) == 1 {
		for k := range p.SpaceRoles {
			if suitekit.IsUUID(strings.TrimSpace(k)) {
				return strings.TrimSpace(k)
			}
		}
	}
	return ""
}

// deterministicSpaceUUID derives a stable RFC 4122 UUIDv5 for (orgID, spaceSlug) so that
// space-scoped records created with only space_slug remain stably grouped and never use random UUIDs.
func deterministicSpaceUUID(orgID, spaceSlug string) string {
	ns := []byte{0x6b, 0xa7, 0xb8, 0x10, 0x9d, 0xad, 0x11, 0xd1, 0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8}
	h := sha1.New()
	_, _ = h.Write(ns)
	_, _ = h.Write([]byte("fdbase:workspace-meetings:space:"))
	_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(orgID))))
	_, _ = h.Write([]byte(":"))
	_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(spaceSlug))))
	sum := h.Sum(nil)
	var b [16]byte
	copy(b[:], sum[:16])
	b[6] = (b[6] & 0x0f) | 0x50 // version 5
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	var out [36]byte
	hex.Encode(out[0:8], b[0:4])
	out[8] = '-'
	hex.Encode(out[9:13], b[4:6])
	out[13] = '-'
	hex.Encode(out[14:18], b[6:8])
	out[18] = '-'
	hex.Encode(out[19:23], b[8:10])
	out[23] = '-'
	hex.Encode(out[24:36], b[10:16])
	return string(out[:])
}

// filterReadableMeetings enforces OrgID and SpaceACL read filtering on a meeting slice.
func filterReadableMeetings(p extsdk.Principal, items []Meeting) []Meeting {
	out := make([]Meeting, 0, len(items))
	for _, mt := range items {
		if authorizeAccess(p, mt.OrgID, mt.SpaceID, mt.SpaceSlug, accessRead) == nil {
			out = append(out, mt)
		}
	}
	return out
}

// filterReadableRules enforces OrgID and SpaceACL read filtering on a rule slice.
func filterReadableRules(p extsdk.Principal, items []MeetingRule) []MeetingRule {
	out := make([]MeetingRule, 0, len(items))
	for _, r := range items {
		if authorizeAccess(p, r.OrgID, r.SpaceID, r.SpaceSlug, accessRead) == nil {
			out = append(out, r)
		}
	}
	return out
}
