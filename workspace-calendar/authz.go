package calendar

import (
	"context"
	"fmt"
	"strings"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

// RequireAuthenticated ensures the caller carries a valid authenticated identity
// (or a host-derived public channel principal for read-only public queries).
func RequireAuthenticated(p extsdk.Principal) error {
	if strings.TrimSpace(p.UserID) == "" && !p.IsPublicChannelPrincipal() {
		return fmt.Errorf("%w: authenticated principal is required", ErrForbidden)
	}
	return nil
}

// IsOrgAdmin reports whether p has organization-level admin or owner privileges.
func IsOrgAdmin(p extsdk.Principal) bool {
	if p.IsPublicChannelPrincipal() {
		return false
	}
	r := strings.ToLower(strings.TrimSpace(p.Role))
	return r == extsdk.RoleOwner || r == extsdk.RoleAdmin
}

func roleCanWrite(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case extsdk.RoleOwner, extsdk.RoleAdmin, extsdk.RoleFDE, extsdk.RoleMember, "editor", "write":
		return true
	default:
		return false
	}
}

func roleCanRead(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case extsdk.RoleOwner, extsdk.RoleAdmin, extsdk.RoleFDE, extsdk.RoleMember, "editor", "write", extsdk.RoleViewer, "read", extsdk.RoleChannelPublic:
		return true
	default:
		return false
	}
}

func publicChannelBoundSpaceID(p extsdk.Principal) string {
	for _, key := range []string{"public_space_id", "space_id"} {
		if rawID, ok := p.Attr(key); ok {
			if sid := strings.TrimSpace(fmt.Sprint(rawID)); sid != "" {
				return sid
			}
		}
	}
	return ""
}

func hasReadScope(p extsdk.Principal) bool {
	return p.HasScope("space:read") || p.HasScope("space:write") || p.HasScope("read") || p.HasScope("write")
}

func hasWriteScope(p extsdk.Principal) bool {
	return p.HasScope("space:write") || p.HasScope("write")
}

func lookupSpaceRole(p extsdk.Principal, spaceID, spaceSlug string) (string, bool) {
	if len(p.SpaceRoles) == 0 {
		return "", false
	}
	for _, candidate := range []string{strings.TrimSpace(spaceSlug), strings.TrimSpace(spaceID)} {
		if candidate == "" {
			continue
		}
		if role, ok := p.SpaceRoles[candidate]; ok {
			return role, true
		}
		for k, v := range p.SpaceRoles {
			if strings.EqualFold(strings.TrimSpace(k), candidate) {
				return v, true
			}
		}
	}
	return "", false
}

// CheckSpaceAccess verifies that p may read or write resources in (spaceID, spaceSlug).
func CheckSpaceAccess(p extsdk.Principal, spaceID, spaceSlug string, requireWrite bool) error {
	if err := RequireAuthenticated(p); err != nil {
		return err
	}
	if requireWrite && strings.TrimSpace(p.OrgID) == "" {
		return fmt.Errorf("%w: authenticated org_id is required for write operations", ErrForbidden)
	}
	spaceID = strings.TrimSpace(spaceID)
	spaceSlug = strings.TrimSpace(spaceSlug)

	if p.IsPublicChannelPrincipal() {
		if requireWrite {
			return fmt.Errorf("%w: public channel principal cannot perform write operations", ErrForbidden)
		}
		boundSlug := strings.TrimSpace(p.SpaceSlug)
		boundID := publicChannelBoundSpaceID(p)
		hasRoles := len(p.SpaceRoles) > 0
		if boundSlug == "" && boundID == "" && !hasRoles {
			return fmt.Errorf("%w: public channel principal has no bound space", ErrForbidden)
		}
		rolesAuthorized := false
		if hasRoles {
			sr, ok := lookupSpaceRole(p, spaceID, spaceSlug)
			if !ok || !roleCanRead(sr) {
				return fmt.Errorf("%w: space access denied", ErrForbidden)
			}
			rolesAuthorized = true
		}
		boundIDMatched := boundID != "" && spaceID != "" && strings.EqualFold(boundID, spaceID)
		boundSlugMatched := boundSlug != "" && spaceSlug != "" && strings.EqualFold(boundSlug, spaceSlug)
		if boundSlug != "" {
			if spaceSlug != "" {
				if !boundSlugMatched {
					return fmt.Errorf("%w: public channel principal is restricted to space %q", ErrForbidden, boundSlug)
				}
			} else if !boundIDMatched && !rolesAuthorized {
				return fmt.Errorf("%w: public channel principal is restricted to space %q", ErrForbidden, boundSlug)
			}
		}
		if boundID != "" {
			if spaceID != "" {
				if !boundIDMatched {
					return fmt.Errorf("%w: public channel principal is restricted to its bound space", ErrForbidden)
				}
			} else if !boundSlugMatched && !rolesAuthorized {
				return fmt.Errorf("%w: public channel principal is restricted to its bound space", ErrForbidden)
			}
		}
		return nil
	}

	// Enforce explicit scopes when present on the Principal envelope.
	if len(p.Scopes) > 0 {
		if requireWrite && !hasWriteScope(p) {
			return fmt.Errorf("%w: missing required scope space:write", ErrForbidden)
		}
		if !requireWrite && !hasReadScope(p) {
			return fmt.Errorf("%w: missing required scope space:read", ErrForbidden)
		}
	}

	admin := IsOrgAdmin(p)

	// Enforce per-space ACL map whenever provided on Principal.
	if len(p.SpaceRoles) > 0 {
		if sr, ok := lookupSpaceRole(p, spaceID, spaceSlug); ok {
			if requireWrite && !roleCanWrite(sr) {
				return fmt.Errorf("%w: space role %q lacks write permission", ErrForbidden, sr)
			}
			if !requireWrite && !roleCanRead(sr) {
				return fmt.Errorf("%w: space role %q lacks read permission", ErrForbidden, sr)
			}
			return nil
		}
		if !admin {
			return fmt.Errorf("%w: principal has no membership in requested space", ErrForbidden)
		}
	} else {
		// When SpaceRoles is absent, still enforce Principal.SpaceSlug boundary for non-admins.
		// Fail closed if spaceSlug is blank (e.g. caller supplied only space_id or resource lacks space_slug).
		if pSlug := strings.TrimSpace(p.SpaceSlug); pSlug != "" && !admin {
			if spaceSlug == "" || !strings.EqualFold(pSlug, spaceSlug) {
				return fmt.Errorf("%w: principal cannot access space %q outside %q", ErrForbidden, spaceSlug, pSlug)
			}
		}
	}

	// Enforce org-level role floor.
	if role := strings.TrimSpace(p.Role); role != "" {
		if requireWrite && !roleCanWrite(role) {
			return fmt.Errorf("%w: role %q lacks write permission", ErrForbidden, role)
		}
		if !requireWrite && !roleCanRead(role) {
			return fmt.Errorf("%w: role %q lacks read permission", ErrForbidden, role)
		}
	}
	return nil
}

// CanAccessPrivateCalendar enforces owner-only visibility for private calendars.
// Fails closed when owner_id is empty for non-admin callers or for public channel principals.
func CanAccessPrivateCalendar(p extsdk.Principal, cal *Calendar) bool {
	if cal == nil {
		return false
	}
	if cal.Visibility != VisibilityPrivate {
		return true
	}
	if p.IsPublicChannelPrincipal() {
		return false
	}
	if IsOrgAdmin(p) {
		return true
	}
	ownerID := strings.TrimSpace(cal.OwnerID)
	userID := strings.TrimSpace(p.UserID)
	if ownerID == "" || userID == "" {
		return false
	}
	return strings.EqualFold(ownerID, userID)
}

// CheckCalendarAccess enforces OrgID isolation, SpaceACL, and private-calendar owner visibility.
// Returns ErrNotFound on cross-tenant OrgID mismatch to prevent cross-org resource enumeration.
func CheckCalendarAccess(p extsdk.Principal, cal *Calendar, requireWrite bool) error {
	if cal == nil {
		return ErrNotFound
	}
	if err := RequireAuthenticated(p); err != nil {
		return err
	}
	if (cal.OrgID != "" || strings.TrimSpace(p.OrgID) != "") && !strings.EqualFold(strings.TrimSpace(p.OrgID), strings.TrimSpace(cal.OrgID)) {
		return ErrNotFound
	}
	if err := CheckSpaceAccess(p, cal.SpaceID, cal.SpaceSlug, requireWrite); err != nil {
		return err
	}
	if !CanAccessPrivateCalendar(p, cal) {
		return fmt.Errorf("%w: private calendar is accessible only to its owner", ErrForbidden)
	}
	return nil
}

// CheckCalendarWritable rejects writes to read-only calendars.
func CheckCalendarWritable(cal *Calendar) error {
	if cal != nil && cal.IsReadOnly {
		return fmt.Errorf("%w: calendar %q is read-only", ErrReadOnly, cal.Name)
	}
	return nil
}

// CanViewCalendar returns true iff p passes OrgID, SpaceACL, and private-calendar checks for cal.
func CanViewCalendar(p extsdk.Principal, cal *Calendar) bool {
	return CheckCalendarAccess(p, cal, false) == nil
}

// CheckEventAccess enforces OrgID, SpaceACL, private-calendar visibility, and (on write) IsReadOnly.
func CheckEventAccess(ctx context.Context, store Store, p extsdk.Principal, ev *Event, requireWrite bool) (*Calendar, error) {
	if ev == nil {
		return nil, ErrNotFound
	}
	if err := RequireAuthenticated(p); err != nil {
		return nil, err
	}
	if (ev.OrgID != "" || strings.TrimSpace(p.OrgID) != "") && !strings.EqualFold(strings.TrimSpace(p.OrgID), strings.TrimSpace(ev.OrgID)) {
		return nil, ErrNotFound
	}
	cal, err := store.GetCalendar(ctx, ev.CalendarID)
	if err != nil {
		return nil, err
	}
	if err := CheckCalendarAccess(p, cal, requireWrite); err != nil {
		return nil, err
	}
	if requireWrite {
		if err := CheckCalendarWritable(cal); err != nil {
			return nil, err
		}
	}
	return cal, nil
}

// accessScope holds validated tenant, space, and private-visibility constraints for list/search queries.
type accessScope struct {
	OrgID         string
	SpaceSlug     string
	SpaceID       string
	SpaceSlugs    []string
	SpaceIDs      []string
	FilterPrivate bool
	ViewerUserID  string
	ViewerIsAdmin bool
}

func buildReadScope(p extsdk.Principal, reqSpaceID, reqSpaceSlug string, reqSpaceSlugs []string) (accessScope, error) {
	if err := RequireAuthenticated(p); err != nil {
		return accessScope{}, err
	}
	if len(p.Scopes) > 0 && !hasReadScope(p) {
		return accessScope{}, fmt.Errorf("%w: missing required scope space:read", ErrForbidden)
	}
	if role := strings.TrimSpace(p.Role); role != "" && !roleCanRead(role) {
		return accessScope{}, fmt.Errorf("%w: role %q lacks read permission", ErrForbidden, role)
	}

	admin := IsOrgAdmin(p)
	scope := accessScope{
		OrgID:         strings.TrimSpace(p.OrgID),
		FilterPrivate: true,
		ViewerUserID:  strings.TrimSpace(p.UserID),
		ViewerIsAdmin: admin,
	}
	if p.IsPublicChannelPrincipal() {
		if strings.TrimSpace(p.SpaceSlug) == "" && publicChannelBoundSpaceID(p) == "" && len(p.SpaceRoles) == 0 {
			return accessScope{}, fmt.Errorf("%w: public channel principal has no bound space", ErrForbidden)
		}
		scope.ViewerUserID = ""
		scope.ViewerIsAdmin = false
	}

	reqSpaceID = strings.TrimSpace(reqSpaceID)
	reqSpaceSlug = strings.TrimSpace(reqSpaceSlug)

	// Validate explicit single-space request against principal space ACL.
	if reqSpaceID != "" || reqSpaceSlug != "" {
		if err := CheckSpaceAccess(p, reqSpaceID, reqSpaceSlug, false); err != nil {
			return accessScope{}, err
		}
		scope.SpaceID = reqSpaceID
		scope.SpaceSlug = reqSpaceSlug
		if p.IsPublicChannelPrincipal() {
			if boundID := publicChannelBoundSpaceID(p); boundID != "" {
				scope.SpaceID = boundID
			}
			if boundSlug := strings.TrimSpace(p.SpaceSlug); boundSlug != "" && scope.SpaceID == "" {
				scope.SpaceSlug = boundSlug
			}
		} else if len(p.SpaceRoles) == 0 && !admin {
			if pSlug := strings.TrimSpace(p.SpaceSlug); pSlug != "" {
				scope.SpaceSlug = pSlug
			}
		}
		return scope, nil
	}

	// Validate explicit multi-space request (e.g., SearchQuery.SpaceSlugs).
	if len(reqSpaceSlugs) > 0 {
		allowed := make([]string, 0, len(reqSpaceSlugs))
		for _, slug := range reqSpaceSlugs {
			slug = strings.TrimSpace(slug)
			if slug == "" {
				continue
			}
			if err := CheckSpaceAccess(p, "", slug, false); err == nil {
				allowed = append(allowed, slug)
			}
		}
		if len(allowed) == 0 {
			return accessScope{}, fmt.Errorf("%w: no authorized spaces in request", ErrForbidden)
		}
		scope.SpaceSlugs = allowed
		if p.IsPublicChannelPrincipal() {
			if boundID := publicChannelBoundSpaceID(p); boundID != "" {
				scope.SpaceID = boundID
			}
		}
		return scope, nil
	}

	if p.IsPublicChannelPrincipal() {
		boundID := publicChannelBoundSpaceID(p)
		boundSlug := strings.TrimSpace(p.SpaceSlug)
		if boundID != "" {
			scope.SpaceID = boundID
			scope.SpaceIDs = []string{boundID}
			if len(scope.SpaceSlugs) == 0 && boundSlug != "" {
				scope.SpaceSlugs = []string{boundSlug}
			}
			return scope, nil
		}
		if boundSlug != "" && len(p.SpaceRoles) == 0 {
			scope.SpaceSlug = boundSlug
			return scope, nil
		}
	}

	// Default scoping when caller did not specify space filters.
	if len(p.SpaceRoles) > 0 && !admin {
		for k, r := range p.SpaceRoles {
			if !roleCanRead(r) {
				continue
			}
			k = strings.TrimSpace(k)
			if k == "" {
				continue
			}
			scope.SpaceSlugs = append(scope.SpaceSlugs, k)
			scope.SpaceIDs = append(scope.SpaceIDs, k)
		}
		if len(scope.SpaceSlugs) == 0 {
			return accessScope{}, fmt.Errorf("%w: principal has no readable spaces", ErrForbidden)
		}
		return scope, nil
	}
	if pSlug := strings.TrimSpace(p.SpaceSlug); pSlug != "" && !admin {
		scope.SpaceSlug = pSlug
	}
	return scope, nil
}
