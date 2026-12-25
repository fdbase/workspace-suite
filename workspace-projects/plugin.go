package projects

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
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

	ToolListProjects  = "projects.list"
	ToolCreateProject = "projects.create"
	ToolGetProject    = "projects.get"
	ToolAddMember     = "projects.add_member"
	ToolAddLink       = "projects.add_link"
	ToolProposeMemory = "projects.propose_memory"
	ToolApproveMemory = "projects.approve_memory"
	ToolContextPack   = "projects.context_pack"
)

// Config configures the workspace-projects sidecar plugin.
type Config struct {
	Slug              string
	Version           string
	Transport         string
	Endpoint          string
	SocketPath        string
	Token             string
	HeartbeatInterval time.Duration
	Store             Store
	Dialer            func(ctx context.Context) (wireclient.Transport, error)
}

// ContextPack is a deterministic, token-budgeted context payload assembled for AI runs.
type ContextPack struct {
	ProjectID     string               `json:"project_id"`
	ProjectURI    string               `json:"project_uri"`
	MemoryVersion int                  `json:"memory_version"`
	BudgetTokens  int                  `json:"budget_tokens"`
	UsedTokens    int                  `json:"used_tokens"`
	Items         []extsdk.ContextItem `json:"items"`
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
			suitekit.CapabilityHTTPAssets,
			suitekit.CapabilityUIAssets,
			wireclient.MethodPluginHealth,
		},
		SearchProvider:    DefaultSlug,
		ResourceProviders: []string{DefaultSlug},
		Reconnect:         true,
		Dialer:            suitekit.WrapTransparentDialer(cfg.Transport, cfg.Endpoint, cfg.SocketPath, cfg.Token, cfg.Dialer),
	})

	p.client.HandleHealth(p.Health).
		HandleTools(p.ToolSpecs(), p.ExecuteTool).
		HandleSearch(DefaultSlug, p.Search).
		HandleResource([]string{DefaultSlug}, p.ResolveResource).
		HandleEvent(p.HandleEvent).
		HandleHTTP(p.HandleHTTP)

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

// ProjectURI returns the canonical fdb://<space>/workspace-projects/project/<id> URI.
func ProjectURI(spaceSlug, projectID string) string {
	if strings.TrimSpace(spaceSlug) == "" {
		spaceSlug = "default"
	}
	return fmt.Sprintf("fdb://%s/%s/project/%s", spaceSlug, DefaultSlug, projectID)
}

func (p *Plugin) authorizeProject(ctx context.Context, principal extsdk.Principal, proj *Project) error {
	if proj.Visibility != "private" {
		return nil
	}
	if principal.UserID == "" {
		return ErrForbidden
	}
	ok, err := p.store.IsMember(ctx, proj.ID, principal.UserID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrForbidden
	}
	return nil
}

// BuildContextPack assembles a deterministic, token-budgeted ContextPack for a project.
func (p *Plugin) BuildContextPack(ctx context.Context, principal extsdk.Principal, projectID string, budgetTokens int) (*ContextPack, error) {
	proj, err := p.store.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if err := p.authorizeProject(ctx, principal, proj); err != nil {
		return nil, err
	}
	if budgetTokens <= 0 {
		budgetTokens = DefaultContextBudget
		if raw, ok := proj.ContextPolicy["budget_tokens"]; ok {
			switch v := raw.(type) {
			case float64:
				if v > 0 {
					budgetTokens = int(v)
				}
			case int:
				if v > 0 {
					budgetTokens = v
				}
			}
		}
	}

	pack := &ContextPack{
		ProjectID:     proj.ID,
		ProjectURI:    ProjectURI(proj.SpaceSlug, proj.ID),
		MemoryVersion: proj.MemoryVersion,
		BudgetTokens:  budgetTokens,
		Items:         make([]extsdk.ContextItem, 0),
	}

	appendItem := func(item extsdk.ContextItem) {
		tokens := estimateTokens(item.Content)
		if tokens == 0 {
			return
		}
		if pack.UsedTokens+tokens > budgetTokens {
			return
		}
		item.TokenCount = tokens
		pack.UsedTokens += tokens
		pack.Items = append(pack.Items, item)
	}

	if strings.TrimSpace(proj.BriefMD) != "" {
		appendItem(extsdk.ContextItem{
			URI:      pack.ProjectURI + "#brief",
			Title:    proj.Name + " — Project Brief",
			Content:  proj.BriefMD,
			Priority: 100,
			Metadata: map[string]any{"section": "brief"},
		})
	}

	memories, err := p.store.ListMemories(ctx, proj.ID, "active")
	if err != nil {
		return nil, err
	}
	for _, mem := range memories {
		appendItem(extsdk.ContextItem{
			URI:      fmt.Sprintf("%s#memory-%s", pack.ProjectURI, mem.ID),
			Title:    fmt.Sprintf("[%s] %s", mem.Kind, mem.Title),
			Content:  mem.ContentMD,
			Priority: 80,
			Metadata: map[string]any{
				"section":   "memory",
				"kind":      mem.Kind,
				"authority": mem.Authority,
				"stale":     mem.Stale,
			},
		})
	}

	links, err := p.store.ListLinks(ctx, proj.ID)
	if err != nil {
		return nil, err
	}
	for _, l := range links {
		priority := 50
		if l.Pinned {
			priority = 90
		}
		content := fmt.Sprintf("Relation: %s | URI: %s", l.Relation, l.TargetURI)
		if l.Note != "" {
			content += " | Note: " + l.Note
		}
		appendItem(extsdk.ContextItem{
			URI:      l.TargetURI,
			Title:    fmt.Sprintf("Linked %s", l.Relation),
			Content:  content,
			Priority: priority,
			Metadata: map[string]any{
				"section": "links",
				"pinned":  l.Pinned,
				"weight":  l.Weight,
			},
		})
	}

	return pack, nil
}

func estimateTokens(text string) int {
	n := len([]rune(strings.TrimSpace(text)))
	if n == 0 {
		return 0
	}
	return (n + 3) / 4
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
					"space_slug": map[string]any{"type": "string"},
					"name":       map[string]any{"type": "string"},
					"brief_md":   map[string]any{"type": "string"},
					"visibility": map[string]any{"type": "string", "enum": []string{"space", "private"}},
				},
			},
		},
		{
			Name:           ToolGetProject,
			Title:          "Get Project",
			Description:    "Fetch a project along with its members, links, and active memory count.",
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
			Name:           ToolAddMember,
			Title:          "Add Project Member",
			Description:    "Add or update a member role on a project.",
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
					"relation":   map[string]any{"type": "string"},
					"pinned":     map[string]any{"type": "boolean"},
					"note":       map[string]any{"type": "string"},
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
					"kind":          map[string]any{"type": "string"},
					"title":         map[string]any{"type": "string"},
					"content_md":    map[string]any{"type": "string"},
					"source_links":  map[string]any{"type": "array"},
					"supersedes_id": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolApproveMemory,
			Title:          "Approve Project Memory",
			Description:    "Approve a proposed memory item, promoting it to active and superseding any prior item.",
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
			Name:           ToolContextPack,
			Title:          "Build Project Context Pack",
			Description:    "Assemble a deterministic token-budgeted context pack from project brief, active memory, and pinned links.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL0,
			ReadOnly:       true,
			RequiredScopes: []string{"space:read"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"project_id"},
				"properties": map[string]any{
					"project_id":    map[string]any{"type": "string"},
					"budget_tokens": map[string]any{"type": "integer"},
				},
			},
		},
	}
}

// ExecuteTool dispatches tool invocations.
func (p *Plugin) ExecuteTool(ctx context.Context, inv extsdk.ToolInvocation) (*extsdk.ToolResult, error) {
	switch inv.ToolName {
	case ToolListProjects:
		var in struct {
			SpaceSlug string `json:"space_slug"`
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
			if err := p.authorizeProject(ctx, inv.Principal, &all[i]); err == nil {
				visible = append(visible, all[i])
			}
		}
		return suitekit.ToolOK(fmt.Sprintf("found %d project(s)", len(visible)), map[string]any{"projects": visible})

	case ToolCreateProject:
		var in Project
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid create payload: " + err.Error()), nil
		}
		if in.SpaceSlug == "" {
			in.SpaceSlug = inv.SpaceSlug
		}
		if in.OrgID == "" {
			in.OrgID = inv.Principal.OrgID
		}
		if in.OwnerID == "" {
			in.OwnerID = inv.Principal.UserID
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
		if err := p.authorizeProject(ctx, inv.Principal, proj); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(proj.Name, proj)

	case ToolAddMember:
		var in ProjectMember
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid member payload: " + err.Error()), nil
		}
		proj, err := p.store.GetProject(ctx, in.ProjectID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if err := p.authorizeProject(ctx, inv.Principal, proj); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if in.AddedBy == "" {
			in.AddedBy = inv.Principal.UserID
		}
		mem, err := p.store.UpsertMember(ctx, in)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("member upserted", mem)

	case ToolAddLink:
		var in ProjectLink
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid link payload: " + err.Error()), nil
		}
		proj, err := p.store.GetProject(ctx, in.ProjectID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if err := p.authorizeProject(ctx, inv.Principal, proj); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if in.AddedBy == "" {
			in.AddedBy = inv.Principal.UserID
		}
		link, err := p.store.AddLink(ctx, in)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("link added", link)

	case ToolProposeMemory:
		var in ProjectMemory
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid memory payload: " + err.Error()), nil
		}
		proj, err := p.store.GetProject(ctx, in.ProjectID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if err := p.authorizeProject(ctx, inv.Principal, proj); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if in.ProposedBy == "" {
			in.ProposedBy = inv.Principal.UserID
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
		if err := p.authorizeProject(ctx, inv.Principal, proj); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		mem, err := p.store.ApproveMemory(ctx, in.ProjectID, in.MemoryID, inv.Principal.UserID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("memory approved: "+mem.ID, mem)

	case ToolContextPack:
		var in struct {
			ProjectID    string `json:"project_id"`
			BudgetTokens int    `json:"budget_tokens"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.ProjectID) == "" {
			return suitekit.ToolErr("project_id is required"), nil
		}
		pack, err := p.BuildContextPack(ctx, inv.Principal, in.ProjectID, in.BudgetTokens)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(fmt.Sprintf("assembled %d context item(s) (%d/%d tokens)", len(pack.Items), pack.UsedTokens, pack.BudgetTokens), pack)

	default:
		return suitekit.ToolErr(fmt.Sprintf("unknown tool %q", inv.ToolName)), nil
	}
}

// Search implements the SearchProvider handler over visible projects.
func (p *Plugin) Search(ctx context.Context, principal extsdk.Principal, q extsdk.SearchQuery) (*extsdk.SearchResponse, error) {
	projs, err := p.store.SearchProjects(ctx, q.Query, q.SpaceSlugs, q.Limit)
	if err != nil {
		return nil, err
	}
	hits := make([]extsdk.SearchHit, 0, len(projs))
	for i := range projs {
		proj := &projs[i]
		if err := p.authorizeProject(ctx, principal, proj); err != nil {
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

// ResolveResource resolves fdb://<space>/workspace-projects/project/<id> URIs.
func (p *Plugin) ResolveResource(ctx context.Context, principal extsdk.Principal, rawURI string) (*extsdk.ResolvedResource, error) {
	parsed, err := extsdk.ParseURI(rawURI)
	if err != nil {
		return nil, err
	}
	if parsed.Provider != DefaultSlug || parsed.Kind != "project" {
		return nil, fmt.Errorf("unsupported workspace-projects URI %q", rawURI)
	}
	proj, err := p.store.GetProject(ctx, parsed.ResourceID)
	if err != nil {
		return nil, err
	}
	if parsed.Space != "" && proj.SpaceSlug != "" && parsed.Space != proj.SpaceSlug {
		return nil, ErrNotFound
	}
	if err := p.authorizeProject(ctx, principal, proj); err != nil {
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
}

// HandleEvent reacts to space.deleted and resource.upserted/resource.deleted CloudEvents.
func (p *Plugin) HandleEvent(ctx context.Context, evt *extsdk.DomainEvent) error {
	if evt == nil {
		return nil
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
	segs := suitekit.PathSegments(req.Path)
	method := strings.ToUpper(strings.TrimSpace(req.Method))

	if len(segs) == 1 && segs[0] == "projects" {
		switch method {
		case http.MethodGet:
			all, err := p.store.ListProjects(ctx, suitekit.ParseQueryParam(req.Query, "space_slug"))
			if err != nil {
				return suitekit.HTTPError(http.StatusInternalServerError, "store_error", err.Error()), nil
			}
			visible := make([]Project, 0, len(all))
			for i := range all {
				if err := p.authorizeProject(ctx, req.Principal, &all[i]); err == nil {
					visible = append(visible, all[i])
				}
			}
			return wireclient.JSONResponse(http.StatusOK, map[string]any{"projects": visible}), nil
		case http.MethodPost:
			var proj Project
			if err := json.Unmarshal(req.Body, &proj); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
			}
			if proj.OrgID == "" {
				proj.OrgID = req.Principal.OrgID
			}
			if proj.OwnerID == "" {
				proj.OwnerID = req.Principal.UserID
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
		if err := p.authorizeProject(ctx, req.Principal, proj); err != nil {
			return mapProjectErr(err), nil
		}
		if len(segs) == 2 && method == http.MethodGet {
			return wireclient.JSONResponse(http.StatusOK, proj), nil
		}
		if len(segs) == 3 && segs[2] == "members" {
			switch method {
			case http.MethodGet:
				mems, err := p.store.ListMembers(ctx, pid)
				if err != nil {
					return mapProjectErr(err), nil
				}
				return wireclient.JSONResponse(http.StatusOK, map[string]any{"members": mems}), nil
			case http.MethodPost:
				var mem ProjectMember
				if err := json.Unmarshal(req.Body, &mem); err != nil {
					return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
				}
				mem.ProjectID = pid
				if mem.AddedBy == "" {
					mem.AddedBy = req.Principal.UserID
				}
				saved, err := p.store.UpsertMember(ctx, mem)
				if err != nil {
					return mapProjectErr(err), nil
				}
				return wireclient.JSONResponse(http.StatusCreated, saved), nil
			}
		}
		if len(segs) == 3 && segs[2] == "links" {
			switch method {
			case http.MethodGet:
				links, err := p.store.ListLinks(ctx, pid)
				if err != nil {
					return mapProjectErr(err), nil
				}
				return wireclient.JSONResponse(http.StatusOK, map[string]any{"links": links}), nil
			case http.MethodPost:
				var link ProjectLink
				if err := json.Unmarshal(req.Body, &link); err != nil {
					return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
				}
				link.ProjectID = pid
				if link.AddedBy == "" {
					link.AddedBy = req.Principal.UserID
				}
				saved, err := p.store.AddLink(ctx, link)
				if err != nil {
					return mapProjectErr(err), nil
				}
				return wireclient.JSONResponse(http.StatusCreated, saved), nil
			}
		}
		if len(segs) == 3 && segs[2] == "memory" {
			switch method {
			case http.MethodGet:
				mems, err := p.store.ListMemories(ctx, pid, suitekit.ParseQueryParam(req.Query, "status"))
				if err != nil {
					return mapProjectErr(err), nil
				}
				return wireclient.JSONResponse(http.StatusOK, map[string]any{"memories": mems}), nil
			case http.MethodPost:
				var mem ProjectMemory
				if err := json.Unmarshal(req.Body, &mem); err != nil {
					return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
				}
				mem.ProjectID = pid
				if mem.ProposedBy == "" {
					mem.ProposedBy = req.Principal.UserID
				}
				saved, err := p.store.ProposeMemory(ctx, mem)
				if err != nil {
					return mapProjectErr(err), nil
				}
				return wireclient.JSONResponse(http.StatusCreated, saved), nil
			}
		}
		if len(segs) == 5 && segs[2] == "memory" && segs[4] == "approve" && method == http.MethodPost {
			saved, err := p.store.ApproveMemory(ctx, pid, segs[3], req.Principal.UserID)
			if err != nil {
				return mapProjectErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusOK, saved), nil
		}
		if len(segs) == 3 && segs[2] == "context-pack" && method == http.MethodGet {
			budget, _ := strconv.Atoi(suitekit.ParseQueryParam(req.Query, "budget_tokens"))
			pack, err := p.BuildContextPack(ctx, req.Principal, pid, budget)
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
	default:
		return suitekit.HTTPError(http.StatusInternalServerError, "internal_error", err.Error())
	}
}
