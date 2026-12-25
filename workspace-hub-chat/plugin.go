package hubchat

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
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
	DefaultSlug       = "workspace-hub-chat"
	DefaultHostAPIURL = "http://fdbase:8080"

	GuardPolicyDEC20Public = "dec20_public_channel_intersection"
	GuardPolicyPrivate     = "private_participant_scope"

	ToolListConversations  = "hub.list_conversations"
	ToolCreateConversation = "hub.create_conversation"
	ToolPostMessage        = "hub.post_message"
	ToolMarkRead           = "hub.mark_read"
	ToolListAgents         = "hub.list_agents"
	ToolUpsertAgentProfile = "hub.upsert_agent_profile"
	ToolTriggerAgentRun    = "hub.trigger_agent_run"
)

// VisibilityScope captures the DECISIONS #20 minimal public-channel visibility intersection.
type VisibilityScope struct {
	ConversationVisibility string   `json:"conversation_visibility"` // "space" | "private"
	GuardPolicy            string   `json:"guard_policy"`
	EffectivePrincipals    []string `json:"effective_principals"`
	StrippedPrivateACL     bool     `json:"stripped_private_acl"`
}

// BuildEffectiveVisibilityScope enforces DECISIONS #20 (zero-leak default in public #channels):
// when conv.Visibility == "space", effective principals are strictly narrowed to ["space:<key>"],
// stripping individual user/department/owner privileges so restricted files can never leak.
func BuildEffectiveVisibilityScope(conv *Conversation, principal extsdk.Principal) VisibilityScope {
	spaceKey := strings.TrimSpace(conv.SpaceID)
	if spaceKey == "" {
		spaceKey = strings.TrimSpace(conv.SpaceSlug)
	}
	if spaceKey == "" {
		spaceKey = "default"
	}
	if strings.EqualFold(conv.Visibility, "space") {
		return VisibilityScope{
			ConversationVisibility: "space",
			GuardPolicy:            GuardPolicyDEC20Public,
			EffectivePrincipals:    []string{"space:" + spaceKey},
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

// HeadlessRunRequest is dispatched to the core fdbased Headless Agent Run API.
type HeadlessRunRequest struct {
	ConversationID         string   `json:"conversation_id"`
	SpaceSlug              string   `json:"space_slug"`
	AgentSlug              string   `json:"agent_slug,omitempty"`
	Engine                 string   `json:"engine"`
	ModelAlias             string   `json:"model_alias,omitempty"`
	Prompt                 string   `json:"prompt"`
	TriggeredByUserID      string   `json:"triggered_by_user_id,omitempty"`
	ConversationVisibility string   `json:"conversation_visibility"`
	EffectivePrincipals    []string `json:"effective_principals"`
	GuardPolicy            string   `json:"guard_policy"`
}

// HeadlessRunResponse is returned by fdbased Headless Agent Run API.
type HeadlessRunResponse struct {
	RunID   string `json:"run_id"`
	Status  string `json:"status"`
	Summary string `json:"summary,omitempty"`
}

// HeadlessRunClient abstracts calls to core fdbased Headless Agent Run API
// so workspace-hub-chat remains 100% decoupled from core agent_runs tables.
type HeadlessRunClient interface {
	StartRun(ctx context.Context, req HeadlessRunRequest) (*HeadlessRunResponse, error)
}

// HTTPHeadlessRunClient calls POST <HostAPIURL>/api/v1/agent/runs over HTTP.
type HTTPHeadlessRunClient struct {
	BaseURL    string
	Token      string
	HTTPClient *http.Client
}

// StartRun submits a headless inference request to fdbased.
func (c *HTTPHeadlessRunClient) StartRun(ctx context.Context, req HeadlessRunRequest) (*HeadlessRunResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	httpClient := c.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	endpoint := strings.TrimRight(c.BaseURL, "/") + "/api/v1/agent/runs"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(c.Token) != "" {
		httpReq.Header.Set(wireclient.HeaderPluginToken, strings.TrimSpace(c.Token))
	}
	resp, err := httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("invoke headless agent run API: %w", err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("headless agent run API returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var out HeadlessRunResponse
	if err := json.Unmarshal(respBody, &out); err != nil {
		return nil, fmt.Errorf("decode headless run response: %w", err)
	}
	if strings.TrimSpace(out.RunID) == "" {
		out.RunID = suitekit.NewUUID()
	}
	if strings.TrimSpace(out.Status) == "" {
		out.Status = "queued"
	}
	return &out, nil
}

// Config configures the workspace-hub-chat sidecar plugin.
type Config struct {
	Slug              string
	Version           string
	Transport         string
	Endpoint          string
	SocketPath        string
	Token             string
	HeartbeatInterval time.Duration
	HostAPIURL        string
	HostAPIToken      string
	Store             Store
	HeadlessClient    HeadlessRunClient
	Dialer            func(ctx context.Context) (wireclient.Transport, error)
}

// Plugin implements the FDBase workspace-hub-chat out-of-process sidecar over ext/wire v2.
type Plugin struct {
	cfg            Config
	manifest       *extsdk.ManifestV2
	store          Store
	headlessClient HeadlessRunClient
	client         *wireclient.Client
}

// NewPlugin parses the embedded ManifestV2 and wires all ext/wire v2 handlers.
func NewPlugin(cfg Config) (*Plugin, error) {
	m, err := extsdk.ParseManifestV2(embeddedManifest)
	if err != nil {
		return nil, fmt.Errorf("parse workspace-hub-chat manifest: %w", err)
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
	hostAPI := strings.TrimSpace(cfg.HostAPIURL)
	if hostAPI == "" {
		hostAPI = DefaultHostAPIURL
	}
	if _, err := suitekit.ValidateHTTPServiceURL(hostAPI, "host_api_url"); err != nil {
		return nil, err
	}
	hc := cfg.HeadlessClient
	if hc == nil {
		tok := strings.TrimSpace(cfg.HostAPIToken)
		if tok == "" {
			tok = strings.TrimSpace(cfg.Token)
		}
		hc = &HTTPHeadlessRunClient{
			BaseURL: hostAPI,
			Token:   tok,
		}
	}

	suitekit.NormalizePluginTransport(&cfg.Transport, &cfg.Endpoint, &cfg.SocketPath, m.Runtime.Transport)
	mCopy := suitekit.ApplyRuntimeOverrides(m, cfg.Slug, cfg.Version, cfg.Transport, cfg.Endpoint)
	p := &Plugin{
		cfg:            cfg,
		manifest:       mCopy,
		store:          cfg.Store,
		headlessClient: hc,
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
			"cap.workspace.hub-chat/v1",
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

// Store returns the backing store.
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

// ConversationURI builds fdb://<space>/workspace-hub-chat/conversation/<id>.
func ConversationURI(spaceSlug, convID string) string {
	if strings.TrimSpace(spaceSlug) == "" {
		spaceSlug = "default"
	}
	return fmt.Sprintf("fdb://%s/%s/conversation/%s", spaceSlug, DefaultSlug, convID)
}

// AgentProfileURI builds fdb://<space>/workspace-hub-chat/agent/<slug>.
func AgentProfileURI(spaceSlug, agentSlug string) string {
	if strings.TrimSpace(spaceSlug) == "" {
		spaceSlug = "default"
	}
	return fmt.Sprintf("fdb://%s/%s/agent/%s", spaceSlug, DefaultSlug, agentSlug)
}

func (p *Plugin) authorizeConversation(ctx context.Context, principal extsdk.Principal, conv *Conversation) error {
	if strings.EqualFold(conv.Visibility, "space") {
		return nil
	}
	if principal.UserID == "" {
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

// TriggerAgentRunResult combines the DECISIONS #20 guard scope, Headless Run response, and placeholder message.
type TriggerAgentRunResult struct {
	Run      HeadlessRunResponse `json:"run"`
	Scope    VisibilityScope     `json:"visibility_scope"`
	Message  *Message            `json:"message"`
}

// TriggerAgentRun enforces DECISIONS #20 visibility guard and invokes fdbased Headless Agent Run API.
func (p *Plugin) TriggerAgentRun(ctx context.Context, principal extsdk.Principal, conversationID, agentSlug, prompt string) (*TriggerAgentRunResult, error) {
	prompt = strings.TrimSpace(prompt)
	if conversationID == "" || prompt == "" {
		return nil, fmt.Errorf("%w: conversation_id and prompt are required", ErrInvalidInput)
	}
	conv, err := p.store.GetConversation(ctx, conversationID)
	if err != nil {
		return nil, err
	}
	if err := p.authorizeConversation(ctx, principal, conv); err != nil {
		return nil, err
	}

	engine := "pi"
	modelAlias := "default"
	if strings.TrimSpace(agentSlug) != "" {
		if prof, err := p.store.GetAgentProfileBySlug(ctx, agentSlug); err == nil {
			engine = prof.Engine
			if prof.ModelAlias != "" {
				modelAlias = prof.ModelAlias
			}
		}
	}

	scope := BuildEffectiveVisibilityScope(conv, principal)
	runResp, err := p.headlessClient.StartRun(ctx, HeadlessRunRequest{
		ConversationID:         conv.ID,
		SpaceSlug:              conv.SpaceSlug,
		AgentSlug:              agentSlug,
		Engine:                 engine,
		ModelAlias:             modelAlias,
		Prompt:                 prompt,
		TriggeredByUserID:      principal.UserID,
		ConversationVisibility: scope.ConversationVisibility,
		EffectivePrincipals:    scope.EffectivePrincipals,
		GuardPolicy:            scope.GuardPolicy,
	})
	if err != nil {
		return nil, err
	}

	msgStatus := "streaming"
	if runResp.Status == "completed" {
		msgStatus = "complete"
	}
	msg, err := p.store.AppendMessage(ctx, Message{
		ConversationID: conv.ID,
		SenderType:     "agent",
		SenderID:       agentSlug,
		MessageKind:    "text",
		ContentMD:      runResp.Summary,
		RunID:          runResp.RunID,
		Status:         msgStatus,
	})
	if err != nil {
		return nil, err
	}

	return &TriggerAgentRunResult{
		Run:     *runResp,
		Scope:   scope,
		Message: msg,
	}, nil
}

// ToolSpecs returns unified Agent + MCP tools exposed by workspace-hub-chat.
func (p *Plugin) ToolSpecs() []extsdk.ToolSpec {
	return []extsdk.ToolSpec{
		{
			Name:           ToolListConversations,
			Title:          "List Conversations",
			Description:    "List channels and DMs visible to the caller in a workspace space.",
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
			Name:           ToolCreateConversation,
			Title:          "Create Conversation or Channel",
			Description:    "Create a channel, DM, or multi-agent room in a workspace space.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"title"},
				"properties": map[string]any{
					"space_slug": map[string]any{"type": "string"},
					"title":      map[string]any{"type": "string"},
					"kind":       map[string]any{"type": "string", "enum": []string{"dm", "group", "panel", "war_room", "channel"}},
					"visibility": map[string]any{"type": "string", "enum": []string{"private", "space"}},
				},
			},
		},
		{
			Name:           ToolPostMessage,
			Title:          "Post Conversation Message",
			Description:    "Append a message or thread reply to a conversation.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"conversation_id", "content_md"},
				"properties": map[string]any{
					"conversation_id":   map[string]any{"type": "string"},
					"content_md":        map[string]any{"type": "string"},
					"parent_message_id": map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:           ToolMarkRead,
			Title:          "Mark Conversation Read",
			Description:    "Advance per-user conversation or thread read cursor and return remaining unread count.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"conversation_id"},
				"properties": map[string]any{
					"conversation_id": map[string]any{"type": "string"},
					"last_read_seq":   map[string]any{"type": "integer"},
					"root_message_id": map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:           ToolListAgents,
			Title:          "List Agent Room Profiles",
			Description:    "List configured Agent profiles available in a workspace space.",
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
			Name:           ToolUpsertAgentProfile,
			Title:          "Upsert Agent Profile",
			Description:    "Create or update an agent profile for multi-agent rooms.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"slug", "name"},
				"properties": map[string]any{
					"slug":        map[string]any{"type": "string"},
					"name":        map[string]any{"type": "string"},
					"engine":      map[string]any{"type": "string"},
					"model_alias": map[string]any{"type": "string"},
					"persona_md":  map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolTriggerAgentRun,
			Title:          "Trigger Headless Agent Run",
			Description:    "Trigger AI inference via fdbased Headless Agent Run API with DECISIONS #20 public-channel visibility guard.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"conversation_id", "prompt"},
				"properties": map[string]any{
					"conversation_id": map[string]any{"type": "string"},
					"agent_slug":      map[string]any{"type": "string"},
					"prompt":          map[string]any{"type": "string"},
				},
			},
		},
	}
}

// ExecuteTool dispatches tool invocations.
func (p *Plugin) ExecuteTool(ctx context.Context, inv extsdk.ToolInvocation) (*extsdk.ToolResult, error) {
	switch inv.ToolName {
	case ToolListConversations:
		var in struct {
			SpaceSlug string `json:"space_slug"`
		}
		_ = json.Unmarshal(inv.Arguments, &in)
		if in.SpaceSlug == "" {
			in.SpaceSlug = inv.SpaceSlug
		}
		all, err := p.store.ListConversations(ctx, in.SpaceSlug)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		visible := make([]Conversation, 0, len(all))
		for i := range all {
			if err := p.authorizeConversation(ctx, inv.Principal, &all[i]); err == nil {
				visible = append(visible, all[i])
			}
		}
		return suitekit.ToolOK(fmt.Sprintf("found %d conversation(s)", len(visible)), map[string]any{"conversations": visible})

	case ToolCreateConversation:
		var in Conversation
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid conversation payload: " + err.Error()), nil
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
		created, err := p.store.CreateConversation(ctx, in, nil)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(fmt.Sprintf("created conversation %q (%s)", created.Title, created.ID), created)

	case ToolPostMessage:
		var in struct {
			ConversationID  string `json:"conversation_id"`
			ContentMD       string `json:"content_md"`
			ParentMessageID int64  `json:"parent_message_id"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid message payload: " + err.Error()), nil
		}
		conv, err := p.store.GetConversation(ctx, in.ConversationID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if err := p.authorizeConversation(ctx, inv.Principal, conv); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		msg, err := p.store.AppendMessage(ctx, Message{
			ConversationID:  conv.ID,
			SenderType:      "user",
			SenderID:        inv.Principal.UserID,
			ContentMD:       in.ContentMD,
			ParentMessageID: in.ParentMessageID,
		})
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(fmt.Sprintf("posted message seq=%d", msg.Seq), msg)

	case ToolMarkRead:
		var in struct {
			ConversationID string `json:"conversation_id"`
			LastReadSeq    int64  `json:"last_read_seq"`
			RootMessageID  int64  `json:"root_message_id"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.ConversationID) == "" {
			return suitekit.ToolErr("conversation_id is required"), nil
		}
		if strings.TrimSpace(inv.Principal.UserID) == "" {
			return suitekit.ToolErr(ErrForbidden.Error()), nil
		}
		conv, err := p.store.GetConversation(ctx, in.ConversationID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if err := p.authorizeConversation(ctx, inv.Principal, conv); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		unread, err := p.store.MarkRead(ctx, conv.ID, inv.Principal.UserID, in.LastReadSeq, in.RootMessageID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(fmt.Sprintf("marked read (unread=%d)", unread), map[string]any{"unread_count": unread})

	case ToolListAgents:
		var in struct {
			SpaceSlug string `json:"space_slug"`
		}
		_ = json.Unmarshal(inv.Arguments, &in)
		if in.SpaceSlug == "" {
			in.SpaceSlug = inv.SpaceSlug
		}
		agents, err := p.store.ListAgentProfiles(ctx, in.SpaceSlug)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(fmt.Sprintf("found %d agent profile(s)", len(agents)), map[string]any{"agents": agents})

	case ToolUpsertAgentProfile:
		var in AgentProfile
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid agent profile payload: " + err.Error()), nil
		}
		if in.SpaceSlug == "" {
			in.SpaceSlug = inv.SpaceSlug
		}
		if in.OrgID == "" {
			in.OrgID = inv.Principal.OrgID
		}
		if in.CreatedBy == "" {
			in.CreatedBy = inv.Principal.UserID
		}
		saved, err := p.store.UpsertAgentProfile(ctx, in)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("upserted agent profile "+saved.Slug, saved)

	case ToolTriggerAgentRun:
		var in struct {
			ConversationID string `json:"conversation_id"`
			AgentSlug      string `json:"agent_slug"`
			Prompt         string `json:"prompt"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid trigger payload: " + err.Error()), nil
		}
		res, err := p.TriggerAgentRun(ctx, inv.Principal, in.ConversationID, in.AgentSlug, in.Prompt)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(fmt.Sprintf("triggered headless run %s (%s)", res.Run.RunID, res.Scope.GuardPolicy), res)

	default:
		return suitekit.ToolErr(fmt.Sprintf("unknown tool %q", inv.ToolName)), nil
	}
}

// Search implements the SearchProvider handler over visible conversations.
func (p *Plugin) Search(ctx context.Context, principal extsdk.Principal, q extsdk.SearchQuery) (*extsdk.SearchResponse, error) {
	convs, err := p.store.SearchConversations(ctx, q.Query, q.SpaceSlugs, q.Limit)
	if err != nil {
		return nil, err
	}
	hits := make([]extsdk.SearchHit, 0, len(convs))
	for i := range convs {
		c := &convs[i]
		if err := p.authorizeConversation(ctx, principal, c); err != nil {
			continue
		}
		hits = append(hits, extsdk.SearchHit{
			URI:       ConversationURI(c.SpaceSlug, c.ID),
			Title:     c.Title,
			Snippet:   c.Topic,
			Kind:      "conversation",
			Provider:  DefaultSlug,
			SpaceSlug: c.SpaceSlug,
			Score:     1.0,
			UpdatedAt: c.UpdatedAt,
			Metadata: map[string]any{
				"kind":       c.Kind,
				"visibility": c.Visibility,
				"last_seq":   c.LastSeq,
			},
		})
	}
	return &extsdk.SearchResponse{Hits: hits, TotalHint: len(hits)}, nil
}

// ResolveResource resolves conversation and agent profile fdb:// URIs.
func (p *Plugin) ResolveResource(ctx context.Context, principal extsdk.Principal, rawURI string) (*extsdk.ResolvedResource, error) {
	parsed, err := extsdk.ParseURI(rawURI)
	if err != nil {
		return nil, err
	}
	if parsed.Provider != DefaultSlug {
		return nil, fmt.Errorf("unsupported workspace-hub-chat URI %q", rawURI)
	}
	switch parsed.Kind {
	case "conversation":
		c, err := p.store.GetConversation(ctx, parsed.ResourceID)
		if err != nil {
			return nil, err
		}
		if parsed.Space != "" && c.SpaceSlug != "" && parsed.Space != c.SpaceSlug {
			return nil, ErrNotFound
		}
		if err := p.authorizeConversation(ctx, principal, c); err != nil {
			return nil, err
		}
		scope := BuildEffectiveVisibilityScope(c, principal)
		return &extsdk.ResolvedResource{
			URI:       ConversationURI(c.SpaceSlug, c.ID),
			Title:     c.Title,
			Kind:      "conversation",
			Provider:  DefaultSlug,
			SpaceSlug: c.SpaceSlug,
			MimeType:  "application/json",
			Summary:   c.Topic,
			UpdatedAt: c.UpdatedAt,
			Metadata: map[string]any{
				"kind":         c.Kind,
				"visibility":   c.Visibility,
				"guard_policy": scope.GuardPolicy,
				"last_seq":     c.LastSeq,
			},
		}, nil
	case "agent":
		prof, err := p.store.GetAgentProfileBySlug(ctx, parsed.ResourceID)
		if err != nil {
			return nil, err
		}
		return &extsdk.ResolvedResource{
			URI:       AgentProfileURI(parsed.Space, prof.Slug),
			Title:     prof.Name,
			Kind:      "agent",
			Provider:  DefaultSlug,
			SpaceSlug: prof.SpaceSlug,
			MimeType:  "text/markdown",
			Summary:   prof.PersonaMD,
			UpdatedAt: prof.UpdatedAt,
			Metadata: map[string]any{
				"engine":       prof.Engine,
				"model_alias":  prof.ModelAlias,
				"billing_mode": prof.BillingMode,
			},
		}, nil
	default:
		return nil, fmt.Errorf("unsupported workspace-hub-chat resource kind %q", parsed.Kind)
	}
}

// HandleEvent reacts to space.deleted and agent.run.finished CloudEvents.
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
	case extsdk.EventAgentRunFinished:
		if len(evt.Data) > 0 {
			var payload struct {
				RunID     string `json:"run_id"`
				ContentMD string `json:"content_md"`
				Status    string `json:"status"`
				Error     string `json:"error"`
			}
			if err := json.Unmarshal(evt.Data, &payload); err == nil && strings.TrimSpace(payload.RunID) != "" {
				status := "complete"
				if payload.Status == "failed" || payload.Status == "aborted" || payload.Error != "" {
					status = "failed"
				}
				_, err := p.store.CompleteRunMessage(ctx, payload.RunID, payload.ContentMD, status, payload.Error)
				if errors.Is(err, ErrNotFound) {
					return nil
				}
				return err
			}
		}
	}
	return nil
}

// HandleHTTP serves ext/wire v2 http.invoke routes for workspace-hub-chat,
// including read-only embedded Tone UI v1.3 assets under /apps/<slug>/*.
func (p *Plugin) HandleHTTP(ctx context.Context, req wireclient.HTTPInvokeParams) (wireclient.HTTPInvokeResult, error) {
	if res, ok := suitekit.ServeStaticAsset(p.cfg.Slug, embeddedUIAssets, req); ok {
		return res, nil
	}
	segs := suitekit.PathSegments(req.Path)
	method := strings.ToUpper(strings.TrimSpace(req.Method))

	if len(segs) == 1 && segs[0] == "groups" {
		switch method {
		case http.MethodGet:
			gs, err := p.store.ListGroups(ctx, suitekit.ParseQueryParam(req.Query, "space_slug"))
			if err != nil {
				return suitekit.HTTPError(http.StatusInternalServerError, "store_error", err.Error()), nil
			}
			return wireclient.JSONResponse(http.StatusOK, map[string]any{"groups": gs}), nil
		case http.MethodPost:
			var g ConversationGroup
			if err := json.Unmarshal(req.Body, &g); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
			}
			created, err := p.store.CreateGroup(ctx, g)
			if err != nil {
				return mapHubErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusCreated, created), nil
		}
	}

	if len(segs) == 1 && segs[0] == "agents" {
		switch method {
		case http.MethodGet:
			agents, err := p.store.ListAgentProfiles(ctx, suitekit.ParseQueryParam(req.Query, "space_slug"))
			if err != nil {
				return suitekit.HTTPError(http.StatusInternalServerError, "store_error", err.Error()), nil
			}
			return wireclient.JSONResponse(http.StatusOK, map[string]any{"agents": agents}), nil
		case http.MethodPost, http.MethodPut:
			var prof AgentProfile
			if err := json.Unmarshal(req.Body, &prof); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
			}
			if prof.OrgID == "" {
				prof.OrgID = req.Principal.OrgID
			}
			if prof.CreatedBy == "" {
				prof.CreatedBy = req.Principal.UserID
			}
			saved, err := p.store.UpsertAgentProfile(ctx, prof)
			if err != nil {
				return mapHubErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusOK, saved), nil
		}
	}

	if len(segs) == 1 && segs[0] == "conversations" {
		switch method {
		case http.MethodGet:
			all, err := p.store.ListConversations(ctx, suitekit.ParseQueryParam(req.Query, "space_slug"))
			if err != nil {
				return suitekit.HTTPError(http.StatusInternalServerError, "store_error", err.Error()), nil
			}
			visible := make([]Conversation, 0, len(all))
			for i := range all {
				if err := p.authorizeConversation(ctx, req.Principal, &all[i]); err == nil {
					visible = append(visible, all[i])
				}
			}
			return wireclient.JSONResponse(http.StatusOK, map[string]any{"conversations": visible}), nil
		case http.MethodPost:
			var c Conversation
			if err := json.Unmarshal(req.Body, &c); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
			}
			if c.OrgID == "" {
				c.OrgID = req.Principal.OrgID
			}
			if c.OwnerID == "" {
				c.OwnerID = req.Principal.UserID
			}
			created, err := p.store.CreateConversation(ctx, c, nil)
			if err != nil {
				return mapHubErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusCreated, created), nil
		}
	}

	if len(segs) >= 2 && segs[0] == "conversations" {
		cid := segs[1]
		conv, err := p.store.GetConversation(ctx, cid)
		if err != nil {
			return mapHubErr(err), nil
		}
		if err := p.authorizeConversation(ctx, req.Principal, conv); err != nil {
			return mapHubErr(err), nil
		}
		if len(segs) == 2 && method == http.MethodGet {
			unread, _ := p.store.GetUnreadCount(ctx, cid, req.Principal.UserID)
			return wireclient.JSONResponse(http.StatusOK, map[string]any{
				"conversation":     conv,
				"unread_count":     unread,
				"visibility_scope": BuildEffectiveVisibilityScope(conv, req.Principal),
			}), nil
		}
		if len(segs) == 3 && segs[2] == "messages" {
			switch method {
			case http.MethodGet:
				msgs, err := p.store.ListMessages(ctx, cid, 100)
				if err != nil {
					return mapHubErr(err), nil
				}
				return wireclient.JSONResponse(http.StatusOK, map[string]any{"messages": msgs}), nil
			case http.MethodPost:
				var in Message
				if err := json.Unmarshal(req.Body, &in); err != nil {
					return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
				}
				in.ConversationID = cid
				if in.SenderID == "" {
					in.SenderID = req.Principal.UserID
				}
				msg, err := p.store.AppendMessage(ctx, in)
				if err != nil {
					return mapHubErr(err), nil
				}
				return wireclient.JSONResponse(http.StatusCreated, msg), nil
			}
		}
		if len(segs) == 3 && segs[2] == "read" && method == http.MethodPost {
			if strings.TrimSpace(req.Principal.UserID) == "" {
				return suitekit.HTTPError(http.StatusForbidden, "forbidden", "authenticated user_id is required to mark read"), nil
			}
			var in struct {
				LastReadSeq   int64 `json:"last_read_seq"`
				RootMessageID int64 `json:"root_message_id"`
			}
			_ = json.Unmarshal(req.Body, &in)
			unread, err := p.store.MarkRead(ctx, cid, req.Principal.UserID, in.LastReadSeq, in.RootMessageID)
			if err != nil {
				return mapHubErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusOK, map[string]any{"unread_count": unread}), nil
		}
		if len(segs) == 3 && segs[2] == "trigger-run" && method == http.MethodPost {
			var in struct {
				AgentSlug string `json:"agent_slug"`
				Prompt    string `json:"prompt"`
			}
			if err := json.Unmarshal(req.Body, &in); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
			}
			res, err := p.TriggerAgentRun(ctx, req.Principal, cid, in.AgentSlug, in.Prompt)
			if err != nil {
				return mapHubErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusAccepted, res), nil
		}
	}

	return suitekit.HTTPError(http.StatusNotFound, "not_found", fmt.Sprintf("route %s %s not found", method, req.Path)), nil
}

func mapHubErr(err error) wireclient.HTTPInvokeResult {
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
