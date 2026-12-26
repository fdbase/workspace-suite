package projects

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

//go:embed fdbase-extension.json
var embeddedManifest []byte

//go:embed migrations/0001_init.sql
var embeddedMigrationSQL string

//go:embed ui/*
var embeddedUIAssets embed.FS

const (
	DefaultSlug          = "workspace-projects"
	DefaultContextBudget = 32000

	ToolListProjects    = "projects.list"
	ToolCreateProject   = "projects.create"
	ToolGetProject      = "projects.get"
	ToolUpdateProject   = "projects.update"
	ToolDeleteProject   = "projects.delete"
	ToolAddMember       = "projects.add_member"
	ToolRemoveMember    = "projects.remove_member"
	ToolAddLink         = "projects.add_link"
	ToolUpdateLink      = "projects.update_link"
	ToolDeleteLink      = "projects.delete_link"
	ToolProposeMemory   = "projects.propose_memory"
	ToolApproveMemory   = "projects.approve_memory"
	ToolRejectMemory    = "projects.reject_memory"
	ToolArchiveMemory   = "projects.archive_memory"
	ToolSetMemoryExpiry = "projects.set_memory_expiry"
	ToolDiffMemory      = "projects.diff_memory"
	ToolContextPack     = "projects.context_pack"
)

type projectAction int

const (
	actionRead projectAction = iota
	actionWrite
	actionApprove
	actionManage
)

// Config configures the workspace-projects sidecar plugin.
type Config struct {
	Slug              string
	Version           string
	Transport         string
	Endpoint          string
	SocketPath        string
	Token             string
	HostAPIURL        string
	HeartbeatInterval time.Duration
	Store             Store
	InterfaceQuerier  OntologyInterfaceQuerier
	SourceACLChecker  SourceACLChecker
	EvidenceFetcher   EvidenceFetcher
	SessionFetcher    SessionSummaryFetcher
	Dialer            func(ctx context.Context) (wireclient.Transport, error)
}

// Plugin implements the FDBase workspace-projects out-of-process sidecar over ext/wire v2.
type Plugin struct {
	cfg      Config
	manifest *extsdk.ManifestV2
	store    Store
	client   *wireclient.Client
}

// NewPlugin parses the embedded ManifestV2 and wires all ext/wire v2 handlers.
func NewPlugin(cfg Config) (*Plugin, error) {
	m, err := extsdk.ParseManifestV2(embeddedManifest)
	if err != nil {
		return nil, fmt.Errorf("parse workspace-projects manifest: %w", err)
	}
	if strings.TrimSpace(cfg.Slug) == "" {
		cfg.Slug = m.Slug
	}
	if strings.TrimSpace(cfg.Version) == "" {
		cfg.Version = m.Version
	}
	if cfg.HeartbeatInterval == 0 {
		cfg.HeartbeatInterval = suitekit.DefaultHeartbeatInterval
	}
	if cfg.Store == nil {
		cfg.Store = NewMemoryStore()
	}

	suitekit.NormalizePluginTransport(&cfg.Transport, &cfg.Endpoint, &cfg.SocketPath, m.Runtime.Transport)
	mCopy := suitekit.ApplyRuntimeOverrides(m, cfg.Slug, cfg.Version, cfg.Transport, cfg.Endpoint)
	p := &Plugin{
		cfg:      cfg,
		manifest: mCopy,
		store:    cfg.Store,
	}

	p.client = wireclient.New(wireclient.Config{
		Slug:              cfg.Slug,
		Version:           cfg.Version,
		Transport:         cfg.Transport,
		Endpoint:          cfg.Endpoint,
		SocketPath:        cfg.SocketPath,
		Token:             cfg.Token,
		HeartbeatInterval: cfg.HeartbeatInterval,
		Manifest:          mCopy,
		Capabilities: []string{
			"fdb.tool.provider",
			"fdb.search.provider",
			"fdb.resource.resolver",
			"fdb.context.provider",
			"cap.workspace.projects/v1",
			wireclient.MethodToolList,
			wireclient.MethodToolInvoke,
			wireclient.MethodSearchQuery,
			wireclient.MethodResourceResolve,
			wireclient.MethodEventDeliver,
			wireclient.MethodHTTPInvoke,
			WireMethodContextBuild,
			WireMethodContextProvide,
			suitekit.CapabilityHTTPAssets,
			suitekit.CapabilityUIAssets,
			wireclient.MethodPluginHealth,
		},
		SearchProvider:    "ext:" + cfg.Slug,
		ResourceProviders: []string{"ext:" + cfg.Slug},
		Reconnect:         true,
		Dialer:            cfg.Dialer,
		OnDisconnect: func(err error) {
			if err != nil {
				slog.Warn("workspace-projects ext/wire v2 disconnected; retrying", "slug", cfg.Slug, "error", suitekit.ScrubSecrets(err.Error(), cfg.Token))
			}
		},
	})

	p.client.HandleHealth(p.Health).
		HandleTools(p.ToolSpecs(), p.ExecuteTool).
		HandleSearch("ext:"+cfg.Slug, p.Search).
		HandleResource([]string{"ext:" + cfg.Slug}, p.ResolveResource).
		HandleEvent(p.HandleEvent).
		HandleHTTP(p.HandleHTTP).
		HandleMethod(WireMethodContextBuild, p.handleContextWireRPC).
		HandleMethod(WireMethodContextProvide, p.handleContextWireRPC)

	return p, nil
}

// Manifest returns the validated ManifestV2.
func (p *Plugin) Manifest() *extsdk.ManifestV2 { return p.manifest }

// Store returns the backing project store.
func (p *Plugin) Store() Store { return p.store }

// Client returns the wireclient.Client.
func (p *Plugin) Client() *wireclient.Client { return p.client }

// Run connects to fdbased over ext/wire v2 and blocks until ctx is canceled.
func (p *Plugin) Run(ctx context.Context) error { return p.client.Run(ctx) }

// Close releases store resources.
func (p *Plugin) Close() {
	if p.store != nil {
		p.store.Close()
	}
}

// Health returns sidecar readiness status.
func (p *Plugin) Health(ctx context.Context) extsdk.HealthStatus {
	if err := p.store.Ping(ctx); err != nil {
		return extsdk.HealthStatus{Healthy: false, State: "degraded", Message: err.Error()}
	}
	return extsdk.HealthStatus{
		Healthy: true,
		State:   "ready",
		Details: map[string]string{"schema": SchemaName, "version": p.cfg.Version},
	}
}

func defaultSpaceSlug(spaceSlug string) string {
	if strings.TrimSpace(spaceSlug) == "" {
		return "default"
	}
	return strings.TrimSpace(spaceSlug)
}

// ProjectURI returns the canonical fdb://<space>/workspace-projects/project/<id> URI.
func ProjectURI(spaceSlug, projectID string) string {
	return fmt.Sprintf("fdb://%s/%s/project/%s", defaultSpaceSlug(spaceSlug), DefaultSlug, projectID)
}

// MemoryURI returns the canonical fdb://<space>/workspace-projects/memory/<id> URI.
func MemoryURI(spaceSlug, memoryID string) string {
	return fmt.Sprintf("fdb://%s/%s/memory/%s", defaultSpaceSlug(spaceSlug), DefaultSlug, memoryID)
}

// --- Zero-Trust Authorization & RBAC Matrix ---

func isRecognizedOrgRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case extsdk.RoleOwner, extsdk.RoleAdmin, extsdk.RoleFDE, extsdk.RoleMember, extsdk.RoleViewer:
		return true
	default:
		return false
	}
}

func isOrgAdminOrOwner(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case extsdk.RoleOwner, extsdk.RoleAdmin:
		return true
	default:
		return false
	}
}

func spacePermAllowsRead(perm string) bool {
	switch strings.ToLower(strings.TrimSpace(perm)) {
	case "read", "viewer", "write", "editor", "member", "admin", "owner":
		return true
	default:
		return false
	}
}

func spacePermAllowsWrite(perm string) bool {
	switch strings.ToLower(strings.TrimSpace(perm)) {
	case "write", "editor", "member", "admin", "owner":
		return true
	default:
		return false
	}
}

func spacePermIsAdmin(perm string) bool {
	switch strings.ToLower(strings.TrimSpace(perm)) {
	case "admin", "owner":
		return true
	default:
		return false
	}
}

func resolveSpaceRole(principal extsdk.Principal, spaceID, spaceSlug string) (string, bool) {
	if len(principal.SpaceRoles) == 0 {
		return "", false
	}
	if sid := strings.TrimSpace(spaceID); sid != "" {
		if perm, ok := principal.SpaceRoles[sid]; ok {
			return perm, true
		}
	}
	if sl := strings.TrimSpace(spaceSlug); sl != "" {
		if perm, ok := principal.SpaceRoles[sl]; ok {
			return perm, true
		}
	}
	if perm, ok := principal.SpaceRoles["*"]; ok {
		return perm, true
	}
	return "", false
}

func principalHasSpaceRead(principal extsdk.Principal, spaceID, spaceSlug string) bool {
	if len(principal.SpaceRoles) == 0 {
		if strings.TrimSpace(principal.SpaceSlug) != "" && spaceSlug != "" {
			return strings.TrimSpace(principal.SpaceSlug) == spaceSlug
		}
		return true
	}
	perm, ok := resolveSpaceRole(principal, spaceID, spaceSlug)
	return ok && spacePermAllowsRead(perm)
}

func extractReadableSpaces(principal extsdk.Principal) (ids []string, slugs []string, wildcard bool) {
	for key, perm := range principal.SpaceRoles {
		if !spacePermAllowsRead(perm) {
			continue
		}
		k := strings.TrimSpace(key)
		if k == "*" {
			return nil, nil, true
		}
		if suitekit.IsUUID(k) {
			ids = append(ids, k)
		} else if k != "" {
			slugs = append(slugs, k)
		}
	}
	return ids, slugs, false
}

func requireHumanReviewer(principal extsdk.Principal) error {
	if principal.IsPublicChannelPrincipal() {
		return fmt.Errorf("%w: public channel identity cannot approve or reject memories", ErrForbidden)
	}
	if raw, ok := principal.Attr("is_agent"); ok {
		if b, isBool := raw.(bool); isBool && b {
			return fmt.Errorf("%w: human reviewer required to approve or reject project memories", ErrForbidden)
		}
	}
	if raw, ok := principal.Attr("auth_method"); ok && raw != nil {
		m := strings.ToLower(strings.TrimSpace(fmt.Sprint(raw)))
		if m != "" && m != "cookie" && m != "human" {
			return fmt.Errorf("%w: human interactive session required to approve or reject project memories", ErrForbidden)
		}
	}
	return nil
}

// checkPrincipalTenantAndSpace enforces authentication, OrgID tenant isolation,
// DECISIONS #20 public-channel downgrade, Scopes, and SpaceACL.
func checkPrincipalTenantAndSpace(principal extsdk.Principal, proj *Project, action projectAction) error {
	if proj == nil {
		return ErrNotFound
	}
	uid := strings.TrimSpace(principal.UserID)
	if uid == "" {
		return fmt.Errorf("%w: authenticated principal is required", ErrForbidden)
	}

	// Strict OrgID tenant boundary (blocks cross-tenant IDOR on both space and private projects).
	pOrg := strings.TrimSpace(principal.OrgID)
	projOrg := strings.TrimSpace(proj.OrgID)
	if projOrg != "" {
		if pOrg == "" || pOrg != projOrg {
			return fmt.Errorf("%w: cross-tenant project access denied", ErrForbidden)
		}
	} else if pOrg != "" {
		return fmt.Errorf("%w: project tenant mismatch", ErrForbidden)
	}

	// DECISIONS #20 / L2-06: public #channel downgraded principal is strictly read-only on space-visible projects.
	if principal.IsPublicChannelPrincipal() {
		if action != actionRead {
			return fmt.Errorf("%w: public channel principal is read-only", ErrForbidden)
		}
		if proj.Visibility == VisibilityPrivate {
			return fmt.Errorf("%w: public channel principal cannot access private projects", ErrForbidden)
		}
		matchedSpace := false
		if rawID, ok := principal.Attr("public_space_id"); ok && rawID != nil {
			pubSpaceID := strings.TrimSpace(fmt.Sprint(rawID))
			if pubSpaceID != "" {
				if proj.SpaceID != "" && pubSpaceID != proj.SpaceID {
					return fmt.Errorf("%w: public channel space mismatch", ErrForbidden)
				}
				matchedSpace = true
			}
		}
		if len(principal.SpaceRoles) > 0 {
			perm, ok := resolveSpaceRole(principal, proj.SpaceID, proj.SpaceSlug)
			if !ok || !spacePermAllowsRead(perm) {
				return fmt.Errorf("%w: public channel lacks space read access", ErrForbidden)
			}
			matchedSpace = true
		}
		if ps := strings.TrimSpace(principal.SpaceSlug); ps != "" {
			if proj.SpaceSlug != "" && ps != proj.SpaceSlug {
				return fmt.Errorf("%w: public channel space_slug mismatch", ErrForbidden)
			}
			matchedSpace = true
		}
		if !matchedSpace {
			return fmt.Errorf("%w: public channel principal missing space scope", ErrForbidden)
		}
		return nil
	}

	// Verify recognized org role when supplied.
	if strings.TrimSpace(principal.Role) != "" && !isRecognizedOrgRole(principal.Role) {
		return fmt.Errorf("%w: unrecognized principal role %q", ErrForbidden, principal.Role)
	}

	// Scope check when Scopes are explicitly populated.
	if len(principal.Scopes) > 0 {
		if action == actionRead {
			if !principal.HasScope("space:read") && !principal.HasScope("read") {
				return fmt.Errorf("%w: missing space:read scope", ErrForbidden)
			}
		} else {
			if !principal.HasScope("space:write") && !principal.HasScope("write") {
				return fmt.Errorf("%w: missing space:write scope", ErrForbidden)
			}
		}
	}

	// SpaceACL enforcement via SpaceRoles or SpaceSlug.
	if len(principal.SpaceRoles) > 0 {
		perm, ok := resolveSpaceRole(principal, proj.SpaceID, proj.SpaceSlug)
		if !ok {
			return fmt.Errorf("%w: caller lacks access to project space", ErrForbidden)
		}
		if action == actionRead {
			if !spacePermAllowsRead(perm) {
				return fmt.Errorf("%w: caller lacks read permission on project space", ErrForbidden)
			}
		} else {
			if !spacePermAllowsWrite(perm) {
				return fmt.Errorf("%w: caller lacks write permission on project space", ErrForbidden)
			}
		}
	} else if ps := strings.TrimSpace(principal.SpaceSlug); ps != "" && proj.SpaceSlug != "" && ps != proj.SpaceSlug {
		return fmt.Errorf("%w: cross-space project access denied", ErrForbidden)
	}

	return nil
}

// authorizeProject enforces the full Tenant + SpaceACL + Project RBAC matrix (owner/editor/viewer).
func (p *Plugin) authorizeProject(ctx context.Context, principal extsdk.Principal, proj *Project, action projectAction) error {
	if err := checkPrincipalTenantAndSpace(principal, proj, action); err != nil {
		return err
	}
	if action == actionApprove {
		if err := requireHumanReviewer(principal); err != nil {
			return err
		}
	}

	memberRole, isMember, err := p.store.GetMemberRole(ctx, proj.ID, principal.UserID)
	if err != nil {
		return err
	}

	if proj.Visibility == VisibilityPrivate {
		if !isMember {
			return fmt.Errorf("%w: private project requires explicit membership", ErrForbidden)
		}
		switch action {
		case actionRead:
			if memberRole == MemberRoleOwner || memberRole == MemberRoleEditor || memberRole == MemberRoleViewer {
				return nil
			}
			return ErrForbidden
		case actionWrite, actionApprove:
			if memberRole == MemberRoleOwner || memberRole == MemberRoleEditor {
				return nil
			}
			return fmt.Errorf("%w: project role %q cannot mutate or approve", ErrForbidden, memberRole)
		case actionManage:
			if memberRole == MemberRoleOwner {
				return nil
			}
			return fmt.Errorf("%w: project role %q cannot manage project membership or settings", ErrForbidden, memberRole)
		default:
			return ErrForbidden
		}
	}

	// Space-visible project RBAC:
	switch action {
	case actionRead:
		return nil
	case actionWrite, actionApprove:
		// Explicit project viewer is always read-only, even on a space-visible project.
		if isMember && memberRole == MemberRoleViewer {
			return fmt.Errorf("%w: project viewer cannot mutate or approve", ErrForbidden)
		}
		// Org-level viewer cannot mutate unless explicitly elevated via space write or project editor/owner.
		if strings.EqualFold(strings.TrimSpace(principal.Role), extsdk.RoleViewer) {
			if !(isMember && (memberRole == MemberRoleOwner || memberRole == MemberRoleEditor)) {
				return fmt.Errorf("%w: viewer role cannot mutate projects", ErrForbidden)
			}
		}
		return nil
	case actionManage:
		if isMember && memberRole == MemberRoleOwner {
			return nil
		}
		if isMember && (memberRole == MemberRoleViewer || memberRole == MemberRoleEditor) {
			// Explicit non-owner project member cannot self-escalate unless org/space admin.
			if perm, ok := resolveSpaceRole(principal, proj.SpaceID, proj.SpaceSlug); ok && spacePermIsAdmin(perm) {
				return nil
			}
			if isOrgAdminOrOwner(principal.Role) {
				return nil
			}
			return fmt.Errorf("%w: project role %q cannot manage project membership or settings", ErrForbidden, memberRole)
		}
		if perm, ok := resolveSpaceRole(principal, proj.SpaceID, proj.SpaceSlug); ok && spacePermIsAdmin(perm) {
			return nil
		}
		if isOrgAdminOrOwner(principal.Role) {
			return nil
		}
		return fmt.Errorf("%w: project owner or space/org admin required", ErrForbidden)
	default:
		return ErrForbidden
	}
}

func (p *Plugin) authorizeCreateProject(principal extsdk.Principal, proj *Project) error {
	uid := strings.TrimSpace(principal.UserID)
	if uid == "" {
		return fmt.Errorf("%w: authenticated principal is required", ErrForbidden)
	}
	if principal.IsPublicChannelPrincipal() {
		return fmt.Errorf("%w: public channel principal cannot create projects", ErrForbidden)
	}
	if strings.TrimSpace(principal.Role) != "" && !isRecognizedOrgRole(principal.Role) {
		return fmt.Errorf("%w: unrecognized principal role %q", ErrForbidden, principal.Role)
	}
	if strings.EqualFold(strings.TrimSpace(principal.Role), extsdk.RoleViewer) {
		return fmt.Errorf("%w: viewer role cannot create projects", ErrForbidden)
	}
	if len(principal.Scopes) > 0 && !principal.HasScope("space:write") && !principal.HasScope("write") {
		return fmt.Errorf("%w: missing space:write scope", ErrForbidden)
	}
	if pOrg := strings.TrimSpace(principal.OrgID); pOrg != "" {
		if strings.TrimSpace(proj.OrgID) != "" && strings.TrimSpace(proj.OrgID) != pOrg {
			return fmt.Errorf("%w: cannot create project in another organization", ErrForbidden)
		}
		proj.OrgID = pOrg
	}
	if proj.SpaceSlug == "" && strings.TrimSpace(principal.SpaceSlug) != "" {
		proj.SpaceSlug = strings.TrimSpace(principal.SpaceSlug)
	}
	if len(principal.SpaceRoles) > 0 {
		perm, ok := resolveSpaceRole(principal, proj.SpaceID, proj.SpaceSlug)
		if !ok || !spacePermAllowsWrite(perm) {
			return fmt.Errorf("%w: caller lacks write permission on target space", ErrForbidden)
		}
	} else if ps := strings.TrimSpace(principal.SpaceSlug); ps != "" && proj.SpaceSlug != "" && ps != proj.SpaceSlug {
		return fmt.Errorf("%w: cannot create project in another space", ErrForbidden)
	}
	// Always bind creator as authoritative owner to prevent owner spoofing.
	proj.OwnerID = uid
	return nil
}

// ToolSpecs returns unified Agent + MCP tools for workspace-projects.
func (p *Plugin) ToolSpecs() []extsdk.ToolSpec {
	return []extsdk.ToolSpec{
		{
			Name:           ToolListProjects,
			Title:          "List Projects",
			Description:    "List projects visible to the caller in a workspace space.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL0,
			ReadOnly:       true,
			RequiredScopes: []string{"space:read"},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"space_slug": map[string]any{"type": "string"},
					"status":     map[string]any{"type": "string", "enum": []string{"active", "paused", "archived"}},
					"visibility": map[string]any{"type": "string", "enum": []string{"space", "private"}},
				},
			},
		},
		{
			Name:           ToolCreateProject,
			Title:          "Create Project",
			Description:    "Create a new project space with optional brief and visibility.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"name"},
				"properties": map[string]any{
					"space_id":   map[string]any{"type": "string"},
					"space_slug": map[string]any{"type": "string"},
					"slug":       map[string]any{"type": "string"},
					"name":       map[string]any{"type": "string"},
					"brief_md":   map[string]any{"type": "string"},
					"visibility": map[string]any{"type": "string", "enum": []string{"space", "private"}},
				},
			},
		},
		{
			Name:           ToolGetProject,
			Title:          "Get Project",
			Description:    "Fetch a project by ID if authorized.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL0,
			ReadOnly:       true,
			RequiredScopes: []string{"space:read"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolUpdateProject,
			Title:          "Update Project",
			Description:    "Update mutable fields (name, brief_md, status, visibility, context_policy) on a project.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id":             map[string]any{"type": "string"},
					"name":           map[string]any{"type": "string"},
					"brief_md":       map[string]any{"type": "string"},
					"status":         map[string]any{"type": "string", "enum": []string{"active", "paused", "archived"}},
					"visibility":     map[string]any{"type": "string", "enum": []string{"space", "private"}},
					"context_policy": map[string]any{"type": "object"},
				},
			},
		},
		{
			Name:           ToolDeleteProject,
			Title:          "Delete Project",
			Description:    "Delete a project and all its associated members, links, and memories (owner/admin only).",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL2,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolAddMember,
			Title:          "Add Project Member",
			Description:    "Add or update a member role on a project (owner/admin only).",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"project_id", "user_id"},
				"properties": map[string]any{
					"project_id": map[string]any{"type": "string"},
					"user_id":    map[string]any{"type": "string"},
					"role":       map[string]any{"type": "string", "enum": []string{"owner", "editor", "viewer"}},
				},
			},
		},
		{
			Name:           ToolRemoveMember,
			Title:          "Remove Project Member",
			Description:    "Remove a member from a project (owner/admin only; protects last private owner).",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"project_id", "user_id"},
				"properties": map[string]any{
					"project_id": map[string]any{"type": "string"},
					"user_id":    map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolAddLink,
			Title:          "Add Project Link",
			Description:    "Attach a polymorphic fdb:// or https:// resource link to a project.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"project_id", "target_uri"},
				"properties": map[string]any{
					"project_id": map[string]any{"type": "string"},
					"target_uri": map[string]any{"type": "string"},
					"relation":   map[string]any{"type": "string", "enum": []string{"source", "deliverable", "decision", "reference", "task", "stakeholder"}},
					"pinned":     map[string]any{"type": "boolean"},
					"weight":     map[string]any{"type": "number"},
					"note":       map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolUpdateLink,
			Title:          "Update Project Link",
			Description:    "Patch relation, pinned, weight, or note on an existing project link.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"project_id", "link_id"},
				"properties": map[string]any{
					"project_id": map[string]any{"type": "string"},
					"link_id":    map[string]any{"type": "string"},
					"relation":   map[string]any{"type": "string"},
					"pinned":     map[string]any{"type": "boolean"},
					"weight":     map[string]any{"type": "number"},
					"note":       map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolDeleteLink,
			Title:          "Delete Project Link",
			Description:    "Unmount a resource link from a project.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"project_id", "link_id"},
				"properties": map[string]any{
					"project_id": map[string]any{"type": "string"},
					"link_id":    map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolProposeMemory,
			Title:          "Propose Project Memory",
			Description:    "Propose a structured project memory item awaiting human approval.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"project_id", "title", "content_md"},
				"properties": map[string]any{
					"project_id":    map[string]any{"type": "string"},
					"kind":          map[string]any{"type": "string", "enum": []string{"decision", "constraint", "fact", "glossary", "stakeholder", "lesson", "open_question"}},
					"title":         map[string]any{"type": "string"},
					"content_md":    map[string]any{"type": "string"},
					"authority":     map[string]any{"type": "string", "enum": []string{"human", "agent", "inferred"}},
					"confidence":    map[string]any{"type": "number"},
					"source_links":  map[string]any{"type": "array"},
					"supersedes_id": map[string]any{"type": "string"},
					"expires_at":    map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolApproveMemory,
			Title:          "Approve Project Memory",
			Description:    "Approve a proposed memory item (requires editor/owner, non-proposer human reviewer).",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"project_id", "memory_id"},
				"properties": map[string]any{
					"project_id": map[string]any{"type": "string"},
					"memory_id":  map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolRejectMemory,
			Title:          "Reject Project Memory",
			Description:    "Reject a proposed project memory without bumping memory_version.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"project_id", "memory_id"},
				"properties": map[string]any{
					"project_id": map[string]any{"type": "string"},
					"memory_id":  map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolArchiveMemory,
			Title:          "Archive Project Memory",
			Description:    "Archive an active or proposed project memory and invalidate Context Pack cache.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"project_id", "memory_id"},
				"properties": map[string]any{
					"project_id": map[string]any{"type": "string"},
					"memory_id":  map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolSetMemoryExpiry,
			Title:          "Set Project Memory Expiry",
			Description:    "Set or clear the expires_at timestamp on a project memory item.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"project_id", "memory_id"},
				"properties": map[string]any{
					"project_id": map[string]any{"type": "string"},
					"memory_id":  map[string]any{"type": "string"},
					"expires_at": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolDiffMemory,
			Title:          "Diff Project Memory",
			Description:    "Compare a project memory against its superseded predecessor or another memory version.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL0,
			ReadOnly:       true,
			RequiredScopes: []string{"space:read"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"project_id", "memory_id"},
				"properties": map[string]any{
					"project_id": map[string]any{"type": "string"},
					"memory_id":  map[string]any{"type": "string"},
					"compare_to": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolContextPack,
			Title:          "Build Project Context Pack",
			Description:    "Assemble a deterministic 7-section token-budgeted Context Pack IR (brief, decisions, constraints, glossary, sources, sessions, tasks).",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL0,
			ReadOnly:       true,
			RequiredScopes: []string{"space:read"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"project_id"},
				"properties": map[string]any{
					"project_id":          map[string]any{"type": "string"},
					"query":               map[string]any{"type": "string"},
					"budget_tokens":       map[string]any{"type": "integer"},
					"l1_invariants":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"work_item_interface": map[string]any{"type": "string"},
				},
			},
		},
	}
}

// ExecuteTool dispatches tool invocations with strict RBAC & tenant isolation.
func (p *Plugin) ExecuteTool(ctx context.Context, inv extsdk.ToolInvocation) (*extsdk.ToolResult, error) {
	if strings.TrimSpace(inv.Principal.OrgID) != "" {
		ctx = suitekit.WithTenantContext(ctx, inv.Principal.OrgID, "")
	}
	switch inv.ToolName {
	case ToolListProjects:
		var in struct {
			SpaceSlug  string `json:"space_slug"`
			Status     string `json:"status"`
			Visibility string `json:"visibility"`
		}
		_ = json.Unmarshal(inv.Arguments, &in)
		if in.SpaceSlug == "" {
			in.SpaceSlug = inv.SpaceSlug
		}
		all, err := p.store.ListProjects(ctx, in.SpaceSlug)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		visible := make([]Project, 0, len(all))
		for i := range all {
			if in.Status != "" && all[i].Status != in.Status {
				continue
			}
			if in.Visibility != "" && all[i].Visibility != in.Visibility {
				continue
			}
			if err := p.authorizeProject(ctx, inv.Principal, &all[i], actionRead); err == nil {
				visible = append(visible, all[i])
			}
		}
		return suitekit.ToolOK(fmt.Sprintf("found %d project(s)", len(visible)), map[string]any{"projects": visible})

	case ToolCreateProject:
		var in Project
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid create payload: " + err.Error()), nil
		}
		// Clear server-owned fields to prevent ID overwrite or version spoofing.
		in.ID = ""
		in.MemoryVersion = 0
		if in.SpaceSlug == "" {
			in.SpaceSlug = inv.SpaceSlug
		}
		if err := p.authorizeCreateProject(inv.Principal, &in); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		proj, err := p.store.CreateProject(ctx, in)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(fmt.Sprintf("created project %q (%s)", proj.Name, proj.ID), proj)

	case ToolGetProject:
		var in struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.ID) == "" {
			return suitekit.ToolErr("project id is required"), nil
		}
		proj, err := p.store.GetProject(ctx, in.ID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if err := p.authorizeProject(ctx, inv.Principal, proj, actionRead); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(proj.Name, proj)

	case ToolUpdateProject:
		var in struct {
			ID            string         `json:"id"`
			Name          *string        `json:"name,omitempty"`
			BriefMD       *string        `json:"brief_md,omitempty"`
			Status        *string        `json:"status,omitempty"`
			Visibility    *string        `json:"visibility,omitempty"`
			ContextPolicy map[string]any `json:"context_policy,omitempty"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.ID) == "" {
			return suitekit.ToolErr("project id is required"), nil
		}
		proj, err := p.store.GetProject(ctx, in.ID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		act := actionWrite
		if in.Visibility != nil && !strings.EqualFold(strings.TrimSpace(*in.Visibility), proj.Visibility) {
			act = actionManage
		}
		if err := p.authorizeProject(ctx, inv.Principal, proj, act); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		updated, err := p.store.UpdateProject(ctx, in.ID, UpdateProjectInput{
			Name:          in.Name,
			BriefMD:       in.BriefMD,
			Status:        in.Status,
			Visibility:    in.Visibility,
			ContextPolicy: in.ContextPolicy,
			ActorID:       inv.Principal.UserID,
		})
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("project updated: "+updated.ID, updated)

	case ToolDeleteProject:
		var in struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.ID) == "" {
			return suitekit.ToolErr("project id is required"), nil
		}
		proj, err := p.store.GetProject(ctx, in.ID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if err := p.authorizeProject(ctx, inv.Principal, proj, actionManage); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if err := p.store.DeleteProject(ctx, in.ID); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("project deleted: "+in.ID, map[string]string{"deleted": in.ID})

	case ToolAddMember:
		var in ProjectMember
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid member payload: " + err.Error()), nil
		}
		proj, err := p.store.GetProject(ctx, in.ProjectID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if err := p.authorizeProject(ctx, inv.Principal, proj, actionManage); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		in.AddedBy = inv.Principal.UserID
		mem, err := p.store.UpsertMember(ctx, in)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("member upserted", mem)

	case ToolRemoveMember:
		var in struct {
			ProjectID string `json:"project_id"`
			UserID    string `json:"user_id"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid remove_member payload: " + err.Error()), nil
		}
		proj, err := p.store.GetProject(ctx, in.ProjectID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if err := p.authorizeProject(ctx, inv.Principal, proj, actionManage); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if err := p.store.RemoveMember(ctx, in.ProjectID, in.UserID); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("member removed", map[string]string{"deleted": in.UserID})

	case ToolAddLink:
		var in ProjectLink
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid link payload: " + err.Error()), nil
		}
		in.ID = ""
		proj, err := p.store.GetProject(ctx, in.ProjectID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if err := p.authorizeProject(ctx, inv.Principal, proj, actionWrite); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		in.OrgID = proj.OrgID
		in.SpaceID = proj.SpaceID
		in.AddedBy = inv.Principal.UserID
		if err := validateProjectLink(&in); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if !p.canReadLinkedURI(ctx, inv.Principal, proj, in.TargetURI) {
			return suitekit.ToolErr(ErrForbidden.Error()), nil
		}
		link, err := p.store.AddLink(ctx, in)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("link added", link)

	case ToolUpdateLink:
		var in UpdateLinkInput
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid update_link payload: " + err.Error()), nil
		}
		proj, err := p.store.GetProject(ctx, in.ProjectID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if err := p.authorizeProject(ctx, inv.Principal, proj, actionWrite); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		updated, err := p.store.UpdateLink(ctx, in)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("link updated", updated)

	case ToolDeleteLink:
		var in struct {
			ProjectID string `json:"project_id"`
			LinkID    string `json:"link_id"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid delete_link payload: " + err.Error()), nil
		}
		proj, err := p.store.GetProject(ctx, in.ProjectID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if err := p.authorizeProject(ctx, inv.Principal, proj, actionWrite); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if err := p.store.DeleteLink(ctx, in.ProjectID, in.LinkID); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("link deleted", map[string]string{"deleted": in.LinkID})

	case ToolProposeMemory:
		var in ProjectMemory
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid memory payload: " + err.Error()), nil
		}
		// Clear server-owned fields to prevent ID overwrite or version/status spoofing.
		in.ID = ""
		in.Version = 0
		in.Status = ""
		in.ApprovedBy = ""
		in.ApprovedAt = nil
		in.Stale = false
		in.StaleReason = ""
		proj, err := p.store.GetProject(ctx, in.ProjectID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if err := p.authorizeProject(ctx, inv.Principal, proj, actionWrite); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		// Force proposer identity from verified Principal (prevents self-approval bypass via spoofing).
		in.OrgID = proj.OrgID
		in.ProposedBy = inv.Principal.UserID
		for _, src := range in.SourceLinks {
			if strings.TrimSpace(src) != "" && !p.canReadLinkedURI(ctx, inv.Principal, proj, strings.TrimSpace(src)) {
				return suitekit.ToolErr(ErrForbidden.Error()), nil
			}
		}
		mem, err := p.store.ProposeMemory(ctx, in)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("memory proposed: "+mem.ID, mem)

	case ToolApproveMemory:
		var in struct {
			ProjectID string `json:"project_id"`
			MemoryID  string `json:"memory_id"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid approve payload"), nil
		}
		proj, err := p.store.GetProject(ctx, in.ProjectID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if err := p.authorizeProject(ctx, inv.Principal, proj, actionApprove); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		mem, err := p.store.ApproveMemory(ctx, in.ProjectID, in.MemoryID, inv.Principal.UserID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("memory approved: "+mem.ID, mem)

	case ToolRejectMemory:
		var in struct {
			ProjectID string `json:"project_id"`
			MemoryID  string `json:"memory_id"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid reject payload"), nil
		}
		proj, err := p.store.GetProject(ctx, in.ProjectID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if err := p.authorizeProject(ctx, inv.Principal, proj, actionApprove); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		mem, err := p.store.RejectMemory(ctx, in.ProjectID, in.MemoryID, inv.Principal.UserID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("memory rejected: "+mem.ID, mem)

	case ToolArchiveMemory:
		var in struct {
			ProjectID string `json:"project_id"`
			MemoryID  string `json:"memory_id"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid archive payload"), nil
		}
		proj, err := p.store.GetProject(ctx, in.ProjectID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if err := p.authorizeProject(ctx, inv.Principal, proj, actionWrite); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		mem, err := p.store.ArchiveMemory(ctx, in.ProjectID, in.MemoryID, inv.Principal.UserID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("memory archived: "+mem.ID, mem)

	case ToolSetMemoryExpiry:
		var in struct {
			ProjectID string     `json:"project_id"`
			MemoryID  string     `json:"memory_id"`
			ExpiresAt *time.Time `json:"expires_at"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid expiry payload: " + err.Error()), nil
		}
		proj, err := p.store.GetProject(ctx, in.ProjectID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if err := p.authorizeProject(ctx, inv.Principal, proj, actionWrite); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		mem, err := p.store.UpdateMemoryExpiry(ctx, in.ProjectID, in.MemoryID, in.ExpiresAt)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("memory expiry updated: "+mem.ID, mem)

	case ToolDiffMemory:
		var in struct {
			ProjectID string `json:"project_id"`
			MemoryID  string `json:"memory_id"`
			CompareTo string `json:"compare_to"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid diff payload"), nil
		}
		diff, err := p.DiffMemory(ctx, inv.Principal, in.ProjectID, in.MemoryID, in.CompareTo)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(diff.UnifiedDiff, diff)

	case ToolContextPack:
		var in AssembleContextPackInput
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.ProjectID) == "" {
			return suitekit.ToolErr("project_id is required"), nil
		}
		in.Principal = inv.Principal
		pack, err := p.AssembleContextPack(ctx, in)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(fmt.Sprintf("assembled %d sections / %d context item(s) (%d/%d tokens)", len(pack.Sections), len(pack.Items), pack.UsedTokens, pack.BudgetTokens), pack)

	default:
		return suitekit.ToolErr(fmt.Sprintf("unknown tool %q", inv.ToolName)), nil
	}
}

// DiffMemory computes a structured version diff for a memory item against its predecessor or compareToID.
func (p *Plugin) DiffMemory(ctx context.Context, principal extsdk.Principal, projectID, memoryID, compareToID string) (*MemoryDiff, error) {
	proj, err := p.store.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if err := p.authorizeProject(ctx, principal, proj, actionRead); err != nil {
		return nil, err
	}
	target, err := p.store.GetMemory(ctx, projectID, memoryID)
	if err != nil {
		return nil, err
	}
	var base *ProjectMemory
	baseID := strings.TrimSpace(compareToID)
	if baseID == "" {
		baseID = strings.TrimSpace(target.SupersedesID)
	}
	if baseID != "" {
		base, err = p.store.GetMemory(ctx, projectID, baseID)
		if err != nil {
			return nil, err
		}
	}
	return ComputeMemoryDiff(projectID, base, target), nil
}

// Search implements the SearchProvider handler over authorized projects and active memories,
// enforcing tenant, space, and private membership filters in SQL before LIMIT.
func (p *Plugin) Search(ctx context.Context, principal extsdk.Principal, q extsdk.SearchQuery) (*extsdk.SearchResponse, error) {
	if strings.TrimSpace(principal.OrgID) != "" {
		ctx = suitekit.WithTenantContext(ctx, principal.OrgID, "")
	}
	projs, err := p.store.SearchProjectsAuthorized(ctx, principal, q.Query, q.SpaceSlugs, q.Limit)
	if err != nil {
		return nil, err
	}
	hits := make([]extsdk.SearchHit, 0, len(projs))
	for i := range projs {
		proj := &projs[i]
		// Defense-in-depth authorization check.
		if err := p.authorizeProject(ctx, principal, proj, actionRead); err != nil {
			continue
		}
		hits = append(hits, extsdk.SearchHit{
			URI:       ProjectURI(proj.SpaceSlug, proj.ID),
			Title:     proj.Name,
			Snippet:   proj.BriefMD,
			Kind:      "project",
			Provider:  DefaultSlug,
			SpaceSlug: proj.SpaceSlug,
			Score:     1.0,
			UpdatedAt: proj.UpdatedAt,
			Metadata: map[string]any{
				"status":         proj.Status,
				"visibility":     proj.Visibility,
				"memory_version": proj.MemoryVersion,
			},
		})
	}
	return &extsdk.SearchResponse{Hits: hits, TotalHint: len(hits)}, nil
}

// ResolveResource resolves fdb://<space>/workspace-projects/{project|memory}/<id> URIs.
func (p *Plugin) ResolveResource(ctx context.Context, principal extsdk.Principal, rawURI string) (*extsdk.ResolvedResource, error) {
	if strings.TrimSpace(principal.OrgID) != "" {
		ctx = suitekit.WithTenantContext(ctx, principal.OrgID, "")
	}
	parsed, err := extsdk.ParseURI(rawURI)
	if err != nil {
		return nil, err
	}
	if parsed.Provider != DefaultSlug {
		return nil, fmt.Errorf("unsupported workspace-projects URI %q", rawURI)
	}
	switch parsed.Kind {
	case "project":
		proj, err := p.store.GetProject(ctx, parsed.ResourceID)
		if err != nil {
			return nil, err
		}
		if parsed.Space != "" && proj.SpaceSlug != "" && parsed.Space != proj.SpaceSlug {
			return nil, ErrNotFound
		}
		if err := p.authorizeProject(ctx, principal, proj, actionRead); err != nil {
			return nil, err
		}
		return &extsdk.ResolvedResource{
			URI:       ProjectURI(proj.SpaceSlug, proj.ID),
			Title:     proj.Name,
			Kind:      "project",
			Provider:  DefaultSlug,
			SpaceSlug: proj.SpaceSlug,
			MimeType:  "text/markdown",
			Summary:   proj.BriefMD,
			UpdatedAt: proj.UpdatedAt,
			Metadata: map[string]any{
				"slug":           proj.Slug,
				"status":         proj.Status,
				"visibility":     proj.Visibility,
				"memory_version": proj.MemoryVersion,
			},
		}, nil

	case "memory":
		mem, err := p.store.GetMemoryByID(ctx, parsed.ResourceID)
		if err != nil {
			return nil, err
		}
		proj, err := p.store.GetProject(ctx, mem.ProjectID)
		if err != nil {
			return nil, err
		}
		if parsed.Space != "" && proj.SpaceSlug != "" && parsed.Space != proj.SpaceSlug {
			return nil, ErrNotFound
		}
		if err := p.authorizeProject(ctx, principal, proj, actionRead); err != nil {
			return nil, err
		}
		return &extsdk.ResolvedResource{
			URI:       MemoryURI(proj.SpaceSlug, mem.ID),
			Title:     mem.Title,
			Kind:      "memory",
			Provider:  DefaultSlug,
			SpaceSlug: proj.SpaceSlug,
			MimeType:  "text/markdown",
			Summary:   mem.ContentMD,
			UpdatedAt: mem.UpdatedAt,
			Metadata: map[string]any{
				"project_id": mem.ProjectID,
				"kind":       mem.Kind,
				"status":     mem.Status,
				"authority":  mem.Authority,
				"version":    mem.Version,
				"stale":      mem.Stale,
			},
		}, nil

	default:
		return nil, fmt.Errorf("unsupported workspace-projects URI %q", rawURI)
	}
}

// HandleEvent reacts to space.deleted and resource.upserted/resource.deleted CloudEvents.
func (p *Plugin) HandleEvent(ctx context.Context, evt *extsdk.DomainEvent) error {
	if evt == nil {
		return nil
	}
	if orgID := suitekit.ExtractOrgIDFromEvent(evt); orgID != "" {
		ctx = suitekit.WithTenantContext(ctx, orgID, "")
	}
	switch evt.Type {
	case extsdk.EventSpaceDeleted:
		spaceID, spaceSlug := suitekit.ExtractSpaceKeysFromEvent(evt)
		if spaceID != "" || spaceSlug != "" {
			_, err := p.store.DeleteBySpace(ctx, spaceID, spaceSlug)
			return err
		}
	case extsdk.EventResourceUpserted, extsdk.EventResourceDeleted:
		uri := strings.TrimSpace(evt.Subject)
		if uri == "" && len(evt.Data) > 0 {
			var payload struct {
				URI string `json:"uri"`
			}
			_ = json.Unmarshal(evt.Data, &payload)
			uri = strings.TrimSpace(payload.URI)
		}
		if uri != "" {
			_, err := p.store.MarkMemoryStaleBySourceURI(ctx, uri, "upstream "+evt.Type)
			return err
		}
	}
	return nil
}

// HandleHTTP serves ext/wire v2 http.invoke routes for workspace-projects,
// including read-only embedded Tone UI v1.3 assets under /apps/<slug>/*.
func (p *Plugin) HandleHTTP(ctx context.Context, req wireclient.HTTPInvokeParams) (wireclient.HTTPInvokeResult, error) {
	if res, ok := suitekit.ServeStaticAsset(p.cfg.Slug, embeddedUIAssets, req); ok {
		return res, nil
	}
	if strings.TrimSpace(req.Principal.OrgID) != "" {
		ctx = suitekit.WithTenantContext(ctx, req.Principal.OrgID, "")
	}
	segs := suitekit.PathSegments(req.Path)
	method := strings.ToUpper(strings.TrimSpace(req.Method))

	// GET /mobile/summary (L1 Tone IR mobile fallback summary)
	if suitekit.IsMobileRoute(p.cfg.Slug, req.Path, "summary") {
		if method != http.MethodGet {
			return suitekit.HTTPError(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed"), nil
		}
		return p.handleHTTPMobileSummary(ctx, req), nil
	}

	if len(segs) == 1 && segs[0] == "projects" {
		switch method {
		case http.MethodGet:
			if strings.TrimSpace(req.Principal.UserID) == "" {
				return suitekit.HTTPError(http.StatusForbidden, "forbidden", ErrForbidden.Error()), nil
			}
			spaceSlug := suitekit.ParseQueryParam(req.Query, "space_slug")
			statusFilter := strings.ToLower(suitekit.ParseQueryParam(req.Query, "status"))
			visFilter := strings.ToLower(suitekit.ParseQueryParam(req.Query, "visibility"))
			queryFilter := strings.ToLower(suitekit.ParseQueryParam(req.Query, "q"))
			all, err := p.store.ListProjects(ctx, spaceSlug)
			if err != nil {
				return suitekit.HTTPError(http.StatusInternalServerError, "store_error", err.Error()), nil
			}
			visible := make([]Project, 0, len(all))
			for i := range all {
				if statusFilter != "" && all[i].Status != statusFilter {
					continue
				}
				if visFilter != "" && all[i].Visibility != visFilter {
					continue
				}
				if queryFilter != "" &&
					!strings.Contains(strings.ToLower(all[i].Name), queryFilter) &&
					!strings.Contains(strings.ToLower(all[i].BriefMD), queryFilter) {
					continue
				}
				if err := p.authorizeProject(ctx, req.Principal, &all[i], actionRead); err == nil {
					visible = append(visible, all[i])
				}
			}
			return wireclient.JSONResponse(http.StatusOK, map[string]any{"projects": visible}), nil

		case http.MethodPost:
			var proj Project
			if err := json.Unmarshal(req.Body, &proj); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
			}
			// Clear server-owned fields to prevent ID overwrite or version spoofing.
			proj.ID = ""
			proj.MemoryVersion = 0
			if err := p.authorizeCreateProject(req.Principal, &proj); err != nil {
				return mapProjectErr(err), nil
			}
			created, err := p.store.CreateProject(ctx, proj)
			if err != nil {
				return mapProjectErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusCreated, created), nil
		}
	}

	if len(segs) >= 2 && segs[0] == "projects" {
		pid := segs[1]
		proj, err := p.store.GetProject(ctx, pid)
		if err != nil {
			return mapProjectErr(err), nil
		}

		// /projects/{id}
		if len(segs) == 2 {
			switch method {
			case http.MethodGet:
				if err := p.authorizeProject(ctx, req.Principal, proj, actionRead); err != nil {
					return mapProjectErr(err), nil
				}
				return wireclient.JSONResponse(http.StatusOK, proj), nil
			case http.MethodPatch, http.MethodPut:
				var in UpdateProjectInput
				if err := json.Unmarshal(req.Body, &in); err != nil {
					return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
				}
				act := actionWrite
				if in.Visibility != nil && !strings.EqualFold(strings.TrimSpace(*in.Visibility), proj.Visibility) {
					act = actionManage
				}
				if err := p.authorizeProject(ctx, req.Principal, proj, act); err != nil {
					return mapProjectErr(err), nil
				}
				in.ActorID = req.Principal.UserID
				updated, err := p.store.UpdateProject(ctx, pid, in)
				if err != nil {
					return mapProjectErr(err), nil
				}
				return wireclient.JSONResponse(http.StatusOK, updated), nil
			case http.MethodDelete:
				if err := p.authorizeProject(ctx, req.Principal, proj, actionManage); err != nil {
					return mapProjectErr(err), nil
				}
				if err := p.store.DeleteProject(ctx, pid); err != nil {
					return mapProjectErr(err), nil
				}
				return wireclient.JSONResponse(http.StatusOK, map[string]string{"deleted": pid}), nil
			}
		}

		// /projects/{id}/members[/{user_id}]
		if segs[2] == "members" {
			if len(segs) == 3 {
				switch method {
				case http.MethodGet:
					if err := p.authorizeProject(ctx, req.Principal, proj, actionRead); err != nil {
						return mapProjectErr(err), nil
					}
					mems, err := p.store.ListMembers(ctx, pid)
					if err != nil {
						return mapProjectErr(err), nil
					}
					return wireclient.JSONResponse(http.StatusOK, map[string]any{"members": mems}), nil
				case http.MethodPost:
					if err := p.authorizeProject(ctx, req.Principal, proj, actionManage); err != nil {
						return mapProjectErr(err), nil
					}
					var mem ProjectMember
					if err := json.Unmarshal(req.Body, &mem); err != nil {
						return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
					}
					mem.ProjectID = pid
					mem.AddedBy = req.Principal.UserID
					saved, err := p.store.UpsertMember(ctx, mem)
					if err != nil {
						return mapProjectErr(err), nil
					}
					return wireclient.JSONResponse(http.StatusCreated, saved), nil
				}
			}
			if len(segs) == 4 && method == http.MethodDelete {
				if err := p.authorizeProject(ctx, req.Principal, proj, actionManage); err != nil {
					return mapProjectErr(err), nil
				}
				if err := p.store.RemoveMember(ctx, pid, segs[3]); err != nil {
					return mapProjectErr(err), nil
				}
				return wireclient.JSONResponse(http.StatusOK, map[string]string{"deleted": segs[3]}), nil
			}
		}

		// /projects/{id}/links[/{link_id}]
		if segs[2] == "links" {
			if len(segs) == 3 {
				switch method {
				case http.MethodGet:
					if err := p.authorizeProject(ctx, req.Principal, proj, actionRead); err != nil {
						return mapProjectErr(err), nil
					}
					rawLinks, err := p.store.ListLinks(ctx, pid)
					if err != nil {
						return mapProjectErr(err), nil
					}
					links := p.filterLinksForPrincipal(ctx, req.Principal, proj, rawLinks)
					return wireclient.JSONResponse(http.StatusOK, map[string]any{"links": links}), nil
				case http.MethodPost:
					if err := p.authorizeProject(ctx, req.Principal, proj, actionWrite); err != nil {
						return mapProjectErr(err), nil
					}
					var link ProjectLink
					if err := json.Unmarshal(req.Body, &link); err != nil {
						return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
					}
					link.ID = ""
					link.ProjectID = pid
					link.OrgID = proj.OrgID
					link.SpaceID = proj.SpaceID
					link.AddedBy = req.Principal.UserID
					if err := validateProjectLink(&link); err != nil {
						return mapProjectErr(err), nil
					}
					if !p.canReadLinkedURI(ctx, req.Principal, proj, link.TargetURI) {
						return mapProjectErr(ErrForbidden), nil
					}
					saved, err := p.store.AddLink(ctx, link)
					if err != nil {
						return mapProjectErr(err), nil
					}
					return wireclient.JSONResponse(http.StatusCreated, saved), nil
				}
			}
			if len(segs) == 4 {
				linkID := segs[3]
				switch method {
				case http.MethodPatch, http.MethodPut:
					if err := p.authorizeProject(ctx, req.Principal, proj, actionWrite); err != nil {
						return mapProjectErr(err), nil
					}
					var in UpdateLinkInput
					if err := json.Unmarshal(req.Body, &in); err != nil {
						return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
					}
					in.ProjectID = pid
					in.LinkID = linkID
					updated, err := p.store.UpdateLink(ctx, in)
					if err != nil {
						return mapProjectErr(err), nil
					}
					return wireclient.JSONResponse(http.StatusOK, updated), nil
				case http.MethodDelete:
					if err := p.authorizeProject(ctx, req.Principal, proj, actionWrite); err != nil {
						return mapProjectErr(err), nil
					}
					if err := p.store.DeleteLink(ctx, pid, linkID); err != nil {
						return mapProjectErr(err), nil
					}
					return wireclient.JSONResponse(http.StatusOK, map[string]string{"deleted": linkID}), nil
				}
			}
		}

		// /projects/{id}/memory[/{memory_id}[/approve|reject|archive|expiry|diff]] (also accepts /memories alias)
		if segs[2] == "memory" || segs[2] == "memories" {
			if len(segs) == 3 {
				switch method {
				case http.MethodGet:
					if err := p.authorizeProject(ctx, req.Principal, proj, actionRead); err != nil {
						return mapProjectErr(err), nil
					}
					staleOnly := strings.EqualFold(suitekit.ParseQueryParam(req.Query, "stale_only"), "true")
					includeExpParam := suitekit.ParseQueryParam(req.Query, "include_expired")
					includeExpired := includeExpParam == "" || !strings.EqualFold(includeExpParam, "false")
					mems, err := p.store.ListMemoriesFiltered(ctx, ListMemoriesFilter{
						ProjectID:      pid,
						Status:         suitekit.ParseQueryParam(req.Query, "status"),
						Kind:           suitekit.ParseQueryParam(req.Query, "kind"),
						StaleOnly:      staleOnly,
						IncludeExpired: includeExpired,
						Query:          suitekit.ParseQueryParam(req.Query, "q"),
					})
					if err != nil {
						return mapProjectErr(err), nil
					}
					return wireclient.JSONResponse(http.StatusOK, map[string]any{"memories": mems}), nil
				case http.MethodPost:
					if err := p.authorizeProject(ctx, req.Principal, proj, actionWrite); err != nil {
						return mapProjectErr(err), nil
					}
					var mem ProjectMemory
					if err := json.Unmarshal(req.Body, &mem); err != nil {
						return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
					}
					// Clear server-owned fields to prevent ID overwrite or version/status spoofing.
					mem.ID = ""
					mem.Version = 0
					mem.Status = ""
					mem.ApprovedBy = ""
					mem.ApprovedAt = nil
					mem.Stale = false
					mem.StaleReason = ""
					mem.ProjectID = pid
					mem.OrgID = proj.OrgID
					// Always bind ProposedBy to authenticated principal to prevent self-approval bypass.
					mem.ProposedBy = req.Principal.UserID
					for _, src := range mem.SourceLinks {
						if strings.TrimSpace(src) != "" && !p.canReadLinkedURI(ctx, req.Principal, proj, strings.TrimSpace(src)) {
							return mapProjectErr(ErrForbidden), nil
						}
					}
					saved, err := p.store.ProposeMemory(ctx, mem)
					if err != nil {
						return mapProjectErr(err), nil
					}
					return wireclient.JSONResponse(http.StatusCreated, saved), nil
				}
			}
			if len(segs) == 4 {
				mid := segs[3]
				switch method {
				case http.MethodGet:
					if err := p.authorizeProject(ctx, req.Principal, proj, actionRead); err != nil {
						return mapProjectErr(err), nil
					}
					mem, err := p.store.GetMemory(ctx, pid, mid)
					if err != nil {
						return mapProjectErr(err), nil
					}
					return wireclient.JSONResponse(http.StatusOK, mem), nil
				case http.MethodPatch:
					if err := p.authorizeProject(ctx, req.Principal, proj, actionWrite); err != nil {
						return mapProjectErr(err), nil
					}
					var body struct {
						ExpiresAt *time.Time `json:"expires_at"`
					}
					if err := json.Unmarshal(req.Body, &body); err != nil {
						return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
					}
					updated, err := p.store.UpdateMemoryExpiry(ctx, pid, mid, body.ExpiresAt)
					if err != nil {
						return mapProjectErr(err), nil
					}
					return wireclient.JSONResponse(http.StatusOK, updated), nil
				}
			}
			if len(segs) == 5 {
				mid := segs[3]
				action := segs[4]
				switch {
				case action == "approve" && method == http.MethodPost:
					if err := p.authorizeProject(ctx, req.Principal, proj, actionApprove); err != nil {
						return mapProjectErr(err), nil
					}
					saved, err := p.store.ApproveMemory(ctx, pid, mid, req.Principal.UserID)
					if err != nil {
						return mapProjectErr(err), nil
					}
					return wireclient.JSONResponse(http.StatusOK, saved), nil

				case action == "reject" && method == http.MethodPost:
					if err := p.authorizeProject(ctx, req.Principal, proj, actionApprove); err != nil {
						return mapProjectErr(err), nil
					}
					saved, err := p.store.RejectMemory(ctx, pid, mid, req.Principal.UserID)
					if err != nil {
						return mapProjectErr(err), nil
					}
					return wireclient.JSONResponse(http.StatusOK, saved), nil

				case action == "archive" && method == http.MethodPost:
					if err := p.authorizeProject(ctx, req.Principal, proj, actionWrite); err != nil {
						return mapProjectErr(err), nil
					}
					saved, err := p.store.ArchiveMemory(ctx, pid, mid, req.Principal.UserID)
					if err != nil {
						return mapProjectErr(err), nil
					}
					return wireclient.JSONResponse(http.StatusOK, saved), nil

				case action == "expiry" && (method == http.MethodPatch || method == http.MethodPost || method == http.MethodPut):
					if err := p.authorizeProject(ctx, req.Principal, proj, actionWrite); err != nil {
						return mapProjectErr(err), nil
					}
					var body struct {
						ExpiresAt *time.Time `json:"expires_at"`
					}
					if err := json.Unmarshal(req.Body, &body); err != nil {
						return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
					}
					saved, err := p.store.UpdateMemoryExpiry(ctx, pid, mid, body.ExpiresAt)
					if err != nil {
						return mapProjectErr(err), nil
					}
					return wireclient.JSONResponse(http.StatusOK, saved), nil

				case action == "diff" && method == http.MethodGet:
					compareTo := suitekit.ParseQueryParam(req.Query, "compare_to")
					diff, err := p.DiffMemory(ctx, req.Principal, pid, mid, compareTo)
					if err != nil {
						return mapProjectErr(err), nil
					}
					return wireclient.JSONResponse(http.StatusOK, diff), nil
				}
			}
		}

		// /projects/{id}/context-pack (GET or POST) and /projects/{id}/context/pack (POST)
		if (len(segs) == 3 && segs[2] == "context-pack" && (method == http.MethodGet || method == http.MethodPost)) ||
			(len(segs) == 4 && segs[2] == "context" && segs[3] == "pack" && (method == http.MethodPost || method == http.MethodGet)) {
			in := AssembleContextPackInput{
				ProjectID: pid,
				Principal: req.Principal,
			}
			if method == http.MethodPost && len(req.Body) > 0 {
				if err := json.Unmarshal(req.Body, &in); err != nil {
					return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
				}
				in.ProjectID = pid
				in.Principal = req.Principal
			}
			if in.BudgetTokens <= 0 {
				in.BudgetTokens, _ = strconv.Atoi(suitekit.ParseQueryParam(req.Query, "budget_tokens"))
			}
			if in.Query == "" {
				in.Query = suitekit.ParseQueryParam(req.Query, "q")
				if in.Query == "" {
					in.Query = suitekit.ParseQueryParam(req.Query, "query")
				}
			}
			if in.WorkItemInterface == "" {
				in.WorkItemInterface = suitekit.ParseQueryParam(req.Query, "work_item_interface")
			}
			pack, err := p.AssembleContextPack(ctx, in)
			if err != nil {
				return mapProjectErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusOK, pack), nil
		}
	}

	return suitekit.HTTPError(http.StatusNotFound, "not_found", fmt.Sprintf("route %s %s not found", method, req.Path)), nil
}

func mapProjectErr(err error) wireclient.HTTPInvokeResult {
	switch {
	case errors.Is(err, ErrNotFound):
		return suitekit.HTTPError(http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, ErrInvalidInput):
		return suitekit.HTTPError(http.StatusBadRequest, "invalid_input", err.Error())
	case errors.Is(err, ErrForbidden):
		return suitekit.HTTPError(http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, ErrInvalidState), errors.Is(err, ErrConflict):
		return suitekit.HTTPError(http.StatusConflict, "invalid_state", err.Error())
	default:
		return suitekit.HTTPError(http.StatusInternalServerError, "internal_error", err.Error())
	}
}
