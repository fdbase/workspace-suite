package hubchat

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
	DefaultSlug       = "workspace-hub-chat"
	DefaultHostAPIURL = "http://fdbase:8080"

	GuardPolicyDEC20Public = "dec20_public_channel_intersection"
	GuardPolicyPrivate     = "private_participant_scope"

	MaxMessageContentBytes = 64 * 1024

	ToolListConversations  = "hub.list_conversations"
	ToolCreateConversation = "hub.create_conversation"
	ToolPostMessage        = "hub.post_message"
	ToolMarkRead           = "hub.mark_read"
	ToolListAgents         = "hub.list_agents"
	ToolUpsertAgentProfile = "hub.upsert_agent_profile"
	ToolTriggerAgentRun    = "hub.trigger_agent_run"
	ToolRoomTurn           = "hub.room_turn"
	ToolStopRoom           = "hub.stop_room"
	ToolPromoteKB          = "hub.promote_kb"
)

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
	hub            *EventHub
	rooms          *roomTracker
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
	hasExplicitHostAPI := hostAPI != "" && hostAPI != DefaultHostAPIURL
	if hostAPI == "" {
		hostAPI = DefaultHostAPIURL
	}
	if _, err := suitekit.ValidateHTTPServiceURL(hostAPI, "host_api_url"); err != nil {
		return nil, err
	}
	var fallbackHC HeadlessRunClient
	if cfg.HeadlessClient != nil {
		fallbackHC = cfg.HeadlessClient
	} else if strings.TrimSpace(cfg.HostAPIToken) != "" || hasExplicitHostAPI {
		// Explicit legacy HTTP fallback only; NEVER reuse ext:manage:* cfg.Token as an HTTP Bearer credential.
		fallbackHC = &HTTPHeadlessRunClient{
			BaseURL: hostAPI,
			Token:   strings.TrimSpace(cfg.HostAPIToken),
		}
	}

	suitekit.NormalizePluginTransport(&cfg.Transport, &cfg.Endpoint, &cfg.SocketPath, m.Runtime.Transport)
	mCopy := suitekit.ApplyRuntimeOverrides(m, cfg.Slug, cfg.Version, cfg.Transport, cfg.Endpoint)
	p := &Plugin{
		cfg:            cfg,
		manifest:       mCopy,
		store:          cfg.Store,
		headlessClient: cfg.HeadlessClient,
		hub:            NewEventHub(),
		rooms:          newRoomTracker(),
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
		SearchProvider:    "ext:" + cfg.Slug,
		ResourceProviders: []string{"ext:" + cfg.Slug},
		Reconnect:         true,
		Dialer:            cfg.Dialer,
		OnDisconnect: func(err error) {
			if err != nil {
				slog.Warn("workspace-hub-chat ext/wire v2 disconnected; retrying", "slug", cfg.Slug, "error", suitekit.ScrubSecrets(err.Error(), cfg.Token))
			}
		},
	})

	p.client.HandleHealth(p.Health).
		HandleTools(p.ToolSpecs(), p.ExecuteTool).
		HandleSearch("ext:"+cfg.Slug, p.Search).
		HandleResource([]string{"ext:" + cfg.Slug}, p.ResolveResource).
		HandleEvent(p.HandleEvent).
		HandleHTTP(p.HandleHTTP)

	if p.headlessClient == nil {
		p.headlessClient = NewWireHeadlessRunClient(p.client, cfg.Token, fallbackHC)
	}

	return p, nil
}

// Manifest returns the validated ManifestV2.
func (p *Plugin) Manifest() *extsdk.ManifestV2 { return p.manifest }

// Store returns the backing store.
func (p *Plugin) Store() Store { return p.store }

// Client returns the wireclient.Client.
func (p *Plugin) Client() *wireclient.Client { return p.client }

// EventHub returns the in-process SSE hub.
func (p *Plugin) EventHub() *EventHub { return p.hub }

// StartPGListener runs PostgreSQL LISTEN/NOTIFY bridging into EventHub when backed by PGStore.
func (p *Plugin) StartPGListener(ctx context.Context) error {
	pg, ok := p.store.(*PGStore)
	if !ok || pg == nil {
		return nil
	}
	return pg.StartListener(ctx, func(notif PGNotifyPayload) {
		var payload any = notif
		if notif.MessageID > 0 {
			if msg, err := p.store.GetMessage(ctx, notif.ConversationID, notif.MessageID); err == nil && msg != nil {
				payload = msg
			}
		}
		p.hub.Publish(notif.ConversationID, notif.EventType, notif.Seq, payload)
	})
}

// Run connects to fdbased over ext/wire v2 and runs the optional PG LISTEN/NOTIFY bridge until ctx is canceled.
func (p *Plugin) Run(ctx context.Context) error {
	if _, ok := p.store.(*PGStore); ok {
		go func() {
			_ = p.StartPGListener(ctx)
		}()
	}
	return p.client.Run(ctx)
}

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

func (p *Plugin) publishEvent(convID, eventType string, seq int64, payload any) {
	if p.hub != nil {
		p.hub.Publish(convID, eventType, seq, payload)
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

// TriggerAgentRunResult combines the DECISIONS #20 guard scope, Headless Run response, and placeholder message.
type TriggerAgentRunResult struct {
	Run     HeadlessRunResponse `json:"run"`
	Scope   VisibilityScope     `json:"visibility_scope"`
	Message *Message            `json:"message"`
}

// TriggerAgentRun enforces DECISIONS #20 visibility guard, posting policy, and invokes fdbased Headless Agent Run API.
func (p *Plugin) TriggerAgentRun(ctx context.Context, principal extsdk.Principal, conversationID, agentSlug, prompt string) (*TriggerAgentRunResult, error) {
	prompt = strings.TrimSpace(prompt)
	if conversationID == "" || prompt == "" {
		return nil, fmt.Errorf("%w: conversation_id and prompt are required", ErrInvalidInput)
	}
	conv, err := p.store.GetConversation(ctx, conversationID)
	if err != nil {
		return nil, err
	}
	if err := p.authorizeConversationPost(ctx, principal, conv); err != nil {
		return nil, err
	}

	engine := "pi"
	modelAlias := "default"
	billingMode := "byok_api"
	agentProfileID := ""
	agentSlug = strings.TrimSpace(agentSlug)
	if agentSlug != "" {
		orgID := defaultNonEmpty(conv.OrgID, principal.OrgID)
		if prof, err := p.store.GetAgentProfileBySlug(ctx, orgID, agentSlug); err == nil {
			if err := authorizeAgentProfile(principal, prof, false); err != nil {
				return nil, err
			}
			agentProfileID = prof.ID
			engine = defaultNonEmpty(prof.Engine, engine)
			if prof.ModelAlias != "" {
				modelAlias = prof.ModelAlias
			}
			if prof.BillingMode != "" {
				billingMode = prof.BillingMode
			}
		}
	}

	scope := BuildEffectiveVisibilityScope(conv, principal)
	ontPrincipal := principal
	if scope.ConversationVisibility == "space" {
		ontPrincipal = extsdk.DerivePublicChannelPrincipal(principal, conv.SpaceSlug, nil)
	}
	runResp, err := p.headlessClient.StartRun(ctx, HeadlessRunRequest{
		SpaceID:                conv.SpaceID,
		SpaceSlug:              conv.SpaceSlug,
		ConversationID:         conv.ID,
		Prompt:                 prompt,
		Engine:                 engine,
		ModelAlias:             modelAlias,
		Mode:                   "execute",
		BillingMode:            billingMode,
		AgentProfileID:         agentProfileID,
		AgentSlug:              agentSlug,
		TriggeredByUserID:      principal.UserID,
		ConversationVisibility: scope.ConversationVisibility,
		EffectivePrincipals:    scope.EffectivePrincipals,
		GuardPolicy:            scope.GuardPolicy,
		OntologyQuery:          extractOntologyQueryFromPrompt(prompt, conv.SpaceID, conv.SpaceSlug, ontPrincipal),
	})
	if err != nil {
		return nil, err
	}

	msgStatus := "streaming"
	if runResp.Status == "completed" || runResp.Status == "complete" {
		msgStatus = "complete"
	} else if runResp.Status == "failed" || runResp.Status == "aborted" {
		msgStatus = "failed"
	}
	content := defaultNonEmpty(runResp.Output, runResp.Summary)
	msg, err := p.store.AppendMessage(ctx, Message{
		ConversationID: conv.ID,
		SenderType:     "agent",
		SenderID:       defaultNonEmpty(agentSlug, "agent"),
		MessageKind:    "text",
		ContentMD:      content,
		RunID:          runResp.RunID,
		Status:         msgStatus,
		Error:          runResp.Error,
	})
	if err != nil {
		return nil, err
	}

	p.publishEvent(conv.ID, "agent.run.started", msg.Seq, map[string]any{
		"run_id":     runResp.RunID,
		"agent_slug": agentSlug,
		"status":     runResp.Status,
		"message":    msg,
	})
	p.publishEvent(conv.ID, "message.created", msg.Seq, msg)

	return &TriggerAgentRunResult{
		Run:     *runResp,
		Scope:   scope,
		Message: msg,
	}, nil
}

// QueryHostOntology invokes host `host.ontology.query` over Wire v2 with strict principal
// and space read authorization (never trusting client-supplied principal fields).
func (p *Plugin) QueryHostOntology(ctx context.Context, principal extsdk.Principal, req extsdk.OntologyQueryRequest) (*extsdk.OntologyQueryResponse, error) {
	if err := requireAuthenticated(principal); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.SpaceSlug) == "" && strings.TrimSpace(req.SpaceID) == "" {
		req.SpaceSlug = strings.TrimSpace(principal.SpaceSlug)
	}
	if err := authorizeSpace(principal, req.SpaceID, req.SpaceSlug, false); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.ResourceType) == "" {
		req.ResourceType = req.ObjectType
	}
	req.Principal = principal
	if err := req.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if p.client == nil {
		return nil, wireclient.ErrNotConnected
	}
	return p.client.HostOntologyQuery(ctx, req)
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
					"space_slug":     map[string]any{"type": "string"},
					"title":          map[string]any{"type": "string"},
					"kind":           map[string]any{"type": "string", "enum": []string{"dm", "group", "panel", "war_room", "channel"}},
					"mode":           map[string]any{"type": "string", "enum": []string{"direct", "mention", "round_robin", "moderator", "parallel_synthesis", "debate", "relay"}},
					"visibility":     map[string]any{"type": "string", "enum": []string{"private", "space"}},
					"posting_policy": map[string]any{"type": "string", "enum": []string{"everyone", "moderators_only"}},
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
		{
			Name:           ToolRoomTurn,
			Title:          "Execute Multi-Agent Room Turn",
			Description:    "Orchestrate a 6-mode multi-agent room turn (mention, round_robin, moderator, parallel_synthesis, debate, relay).",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"conversation_id", "content"},
				"properties": map[string]any{
					"conversation_id": map[string]any{"type": "string"},
					"content":         map[string]any{"type": "string"},
					"mode":            map[string]any{"type": "string", "enum": []string{"mention", "round_robin", "moderator", "parallel_synthesis", "debate", "relay"}},
					"rounds":          map[string]any{"type": "integer"},
					"moderator_id":    map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolStopRoom,
			Title:          "Emergency Stop Room",
			Description:    "Immediately stop all active multi-agent room turns and cancel in-flight runs for a conversation.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"conversation_id"},
				"properties": map[string]any{
					"conversation_id": map[string]any{"type": "string"},
					"reason":          map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolPromoteKB,
			Title:          "Promote Conversation Messages to KB",
			Description:    "Promote selected or pinned messages from a conversation into a structured Knowledge Base document.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"conversation_id"},
				"properties": map[string]any{
					"conversation_id": map[string]any{"type": "string"},
					"seq":             map[string]any{"type": "integer"},
					"title":           map[string]any{"type": "string"},
				},
			},
		},
	}
}

// ExecuteTool dispatches tool invocations with strict Principal/OrgID/SpaceACL enforcement.
func (p *Plugin) ExecuteTool(ctx context.Context, inv extsdk.ToolInvocation) (*extsdk.ToolResult, error) {
	if err := requireAuthenticated(inv.Principal); err != nil {
		return suitekit.ToolErr(err.Error()), nil
	}
	if strings.TrimSpace(inv.Principal.OrgID) != "" {
		ctx = suitekit.WithTenantContext(ctx, inv.Principal.OrgID, "")
	}

	switch inv.ToolName {
	case ToolListConversations:
		var in struct {
			SpaceSlug string `json:"space_slug"`
		}
		_ = json.Unmarshal(inv.Arguments, &in)
		if in.SpaceSlug == "" {
			in.SpaceSlug = inv.SpaceSlug
		}
		if in.SpaceSlug != "" {
			if err := authorizeSpace(inv.Principal, "", in.SpaceSlug, false); err != nil {
				return suitekit.ToolErr(err.Error()), nil
			}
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
		if strings.TrimSpace(inv.Principal.OrgID) == "" {
			return suitekit.ToolErr(ErrForbidden.Error()), nil
		}
		if in.SpaceSlug == "" {
			in.SpaceSlug = inv.SpaceSlug
		}
		if err := authorizeSpace(inv.Principal, in.SpaceID, in.SpaceSlug, true); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		// Never trust client-supplied id, org_id, owner_id, or server-managed state
		in.ID = ""
		in.OrgID = strings.TrimSpace(inv.Principal.OrgID)
		in.OwnerID = inv.Principal.UserID
		in.LastSeq = 0
		in.MemoryVersion = 0
		in.PinnedMessageIDs = nil
		if strings.TrimSpace(in.GroupID) != "" {
			grp, gErr := p.store.GetGroup(ctx, in.GroupID)
			if gErr != nil {
				return suitekit.ToolErr(gErr.Error()), nil
			}
			if err := authorizeGroup(inv.Principal, grp, false); err != nil {
				return suitekit.ToolErr(err.Error()), nil
			}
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
		content := strings.TrimSpace(in.ContentMD)
		if content == "" || len(content) > MaxMessageContentBytes {
			return suitekit.ToolErr("content_md is required and must be <= 64KiB"), nil
		}
		conv, err := p.store.GetConversation(ctx, in.ConversationID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if err := p.authorizeConversationPost(ctx, inv.Principal, conv); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		msg, err := p.store.AppendMessage(ctx, Message{
			ConversationID:  conv.ID,
			SenderType:      "user",
			SenderID:        inv.Principal.UserID,
			MessageKind:     "text",
			ContentMD:       content,
			Status:          "complete",
			ParentMessageID: in.ParentMessageID,
		})
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		p.publishEvent(conv.ID, "message.created", msg.Seq, msg)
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
		if in.SpaceSlug != "" {
			if err := authorizeSpace(inv.Principal, "", in.SpaceSlug, false); err != nil {
				return suitekit.ToolErr(err.Error()), nil
			}
		}
		agents, err := p.store.ListAgentProfiles(ctx, inv.Principal.OrgID, in.SpaceSlug)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		visible := make([]AgentProfile, 0, len(agents))
		for i := range agents {
			if err := authorizeAgentProfile(inv.Principal, &agents[i], false); err == nil {
				visible = append(visible, agents[i])
			}
		}
		return suitekit.ToolOK(fmt.Sprintf("found %d agent profile(s)", len(visible)), map[string]any{"agents": visible})

	case ToolUpsertAgentProfile:
		var in AgentProfile
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid agent profile payload: " + err.Error()), nil
		}
		if strings.TrimSpace(inv.Principal.OrgID) == "" {
			return suitekit.ToolErr(ErrForbidden.Error()), nil
		}
		if in.SpaceSlug == "" {
			in.SpaceSlug = inv.SpaceSlug
		}
		if err := authorizeSpace(inv.Principal, in.SpaceID, in.SpaceSlug, true); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		in.ID = ""
		in.OrgID = strings.TrimSpace(inv.Principal.OrgID)
		in.CreatedBy = inv.Principal.UserID
		if existing, err := p.store.GetAgentProfileBySlug(ctx, in.OrgID, in.Slug); err == nil && existing != nil {
			if err := authorizeAgentProfile(inv.Principal, existing, true); err != nil {
				return suitekit.ToolErr(err.Error()), nil
			}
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

	case ToolRoomTurn:
		var in struct {
			ConversationID string `json:"conversation_id"`
			RoomTurnRequest
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid room turn payload: " + err.Error()), nil
		}
		in.TriggerSenderType = "user"
		res, err := p.RunRoomTurn(ctx, inv.Principal, in.ConversationID, in.RoomTurnRequest)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(fmt.Sprintf("room turn %s completed (%d outputs)", res.Mode, len(res.Outputs)), res)

	case ToolStopRoom:
		var in struct {
			ConversationID string `json:"conversation_id"`
			Reason         string `json:"reason"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.ConversationID) == "" {
			return suitekit.ToolErr("conversation_id is required"), nil
		}
		conv, err := p.store.GetConversation(ctx, in.ConversationID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if err := p.authorizeConversationManage(ctx, inv.Principal, conv); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		res := p.StopRoom(ctx, conv.ID, in.Reason)
		return suitekit.ToolOK(fmt.Sprintf("stopped %d active room turns", res.CancelledCount), res)

	case ToolPromoteKB:
		var in struct {
			ConversationID string `json:"conversation_id"`
			PromoteKBRequest
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.ConversationID) == "" {
			return suitekit.ToolErr("conversation_id is required"), nil
		}
		res, err := p.PromoteConversationKB(ctx, inv.Principal, in.ConversationID, in.PromoteKBRequest)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(fmt.Sprintf("promoted %d messages to KB", res.Count), res)

	default:
		return suitekit.ToolErr(fmt.Sprintf("unknown tool %q", inv.ToolName)), nil
	}
}

// Search implements the SearchProvider handler with SQL-level authorization BEFORE LIMIT and search_tokens support.
func (p *Plugin) Search(ctx context.Context, principal extsdk.Principal, q extsdk.SearchQuery) (*extsdk.SearchResponse, error) {
	if err := requireAuthenticated(principal); err != nil {
		return nil, err
	}
	if strings.TrimSpace(principal.OrgID) != "" {
		ctx = suitekit.WithTenantContext(ctx, principal.OrgID, "")
	}
	restrictSpaces, allowedKeys := allowedSpaceKeysForPrincipal(principal)
	convs, err := p.store.SearchConversationsAuthorized(ctx, ConversationSearchFilter{
		Query:            q.Query,
		OrgID:            principal.OrgID,
		UserID:           principal.UserID,
		SpaceSlugs:       q.SpaceSlugs,
		AllowedSpaceKeys: allowedKeys,
		RestrictSpaces:   restrictSpaces,
		IsOrgAdmin:       isOrgAdmin(principal),
		Limit:            q.Limit,
	})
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

// ResolveResource resolves conversation and agent profile fdb:// URIs with strict Principal/OrgID/SpaceACL checks.
func (p *Plugin) ResolveResource(ctx context.Context, principal extsdk.Principal, rawURI string) (*extsdk.ResolvedResource, error) {
	if err := requireAuthenticated(principal); err != nil {
		return nil, err
	}
	if strings.TrimSpace(principal.OrgID) != "" {
		ctx = suitekit.WithTenantContext(ctx, principal.OrgID, "")
	}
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
		if strings.TrimSpace(principal.OrgID) == "" {
			return nil, ErrForbidden
		}
		prof, err := p.store.GetAgentProfileBySlug(ctx, principal.OrgID, parsed.ResourceID)
		if err != nil {
			return nil, err
		}
		if parsed.Space != "" && prof.SpaceSlug != "" && parsed.Space != prof.SpaceSlug {
			return nil, ErrNotFound
		}
		if err := authorizeAgentProfile(principal, prof, false); err != nil {
			return nil, err
		}
		if parsed.Space != "" {
			if err := authorizeSpace(principal, prof.SpaceID, parsed.Space, false); err != nil {
				return nil, err
			}
		}
		return &extsdk.ResolvedResource{
			URI:       AgentProfileURI(defaultNonEmpty(prof.SpaceSlug, parsed.Space), prof.Slug),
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
	case extsdk.EventAgentRunFinished:
		if len(evt.Data) > 0 {
			var payload struct {
				RunID     string `json:"run_id"`
				ContentMD string `json:"content_md"`
				Output    string `json:"output"`
				Status    string `json:"status"`
				Error     string `json:"error"`
			}
			if err := json.Unmarshal(evt.Data, &payload); err == nil && strings.TrimSpace(payload.RunID) != "" {
				status := "complete"
				eventName := "agent.run.completed"
				if payload.Status == "failed" || payload.Status == "aborted" || payload.Error != "" {
					status = "failed"
					eventName = "agent.run.failed"
				}
				content := defaultNonEmpty(payload.ContentMD, payload.Output)
				msg, err := p.store.CompleteRunMessage(ctx, payload.RunID, content, status, payload.Error)
				if errors.Is(err, ErrNotFound) {
					return nil
				}
				if err != nil {
					return err
				}
				if msg != nil {
					p.publishEvent(msg.ConversationID, eventName, msg.Seq, msg)
				}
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

	// Every API endpoint requires an authenticated Principal.
	if err := requireAuthenticated(req.Principal); err != nil {
		return mapHubErr(err), nil
	}
	if strings.TrimSpace(req.Principal.OrgID) != "" {
		ctx = suitekit.WithTenantContext(ctx, req.Principal.OrgID, "")
	}

	// GET /mobile/summary (L1 Tone IR mobile fallback summary)
	if suitekit.IsMobileRoute(p.cfg.Slug, req.Path, "summary") {
		if method != http.MethodGet {
			return suitekit.HTTPError(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed"), nil
		}
		return p.handleHTTPMobileSummary(ctx, req), nil
	}

	// --- Search ---
	if len(segs) == 1 && segs[0] == "search" && method == http.MethodGet {
		q := suitekit.ParseQueryParam(req.Query, "q")
		if q == "" {
			q = suitekit.ParseQueryParam(req.Query, "query")
		}
		var spaces []string
		if sp := suitekit.ParseQueryParam(req.Query, "space_slug"); sp != "" {
			spaces = []string{sp}
		}
		limit, _ := strconv.Atoi(suitekit.ParseQueryParam(req.Query, "limit"))
		res, err := p.Search(ctx, req.Principal, extsdk.SearchQuery{
			Query:      q,
			SpaceSlugs: spaces,
			Limit:      limit,
		})
		if err != nil {
			return mapHubErr(err), nil
		}
		return wireclient.JSONResponse(http.StatusOK, res), nil
	}

	// --- Host Ontology Query over Wire v2 (`host.ontology.query`) ---
	if len(segs) == 2 && segs[0] == "ontology" && segs[1] == "query" && method == http.MethodPost {
		var in extsdk.OntologyQueryRequest
		if err := json.Unmarshal(req.Body, &in); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
		}
		res, err := p.QueryHostOntology(ctx, req.Principal, in)
		if err != nil {
			if errors.Is(err, wireclient.ErrNotConnected) {
				return suitekit.HTTPError(http.StatusServiceUnavailable, "wire_not_connected", err.Error()), nil
			}
			return mapHubErr(err), nil
		}
		return wireclient.JSONResponse(http.StatusOK, res), nil
	}

	// --- DSAR ---
	if len(segs) == 2 && segs[0] == "dsar" {
		switch {
		case segs[1] == "export" && method == http.MethodGet:
			targetUser := strings.TrimSpace(suitekit.ParseQueryParam(req.Query, "user_id"))
			if targetUser == "" {
				targetUser = req.Principal.UserID
			} else if targetUser != req.Principal.UserID && !isOrgAdmin(req.Principal) {
				return mapHubErr(ErrForbidden), nil
			}
			data, err := p.store.ExportUserDSAR(ctx, req.Principal.OrgID, targetUser)
			if err != nil {
				return mapHubErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusOK, data), nil

		case segs[1] == "erase" && method == http.MethodPost:
			var in struct {
				UserID string `json:"user_id"`
			}
			_ = json.Unmarshal(req.Body, &in)
			targetUser := strings.TrimSpace(in.UserID)
			if targetUser == "" {
				targetUser = req.Principal.UserID
			} else if targetUser != req.Principal.UserID && !isOrgAdmin(req.Principal) {
				return mapHubErr(ErrForbidden), nil
			}
			res, err := p.store.EraseUserDSAR(ctx, req.Principal.OrgID, targetUser)
			if err != nil {
				return mapHubErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusOK, res), nil
		}
	}

	// --- Space-scoped aliases: /spaces/{slug}/channel-groups and /spaces/{slug}/conversations/import ---
	if len(segs) >= 3 && segs[0] == "spaces" {
		spaceSlug := segs[1]
		if segs[2] == "channel-groups" {
			if len(segs) == 3 {
				return p.handleGroupsCollection(ctx, req, method, spaceSlug), nil
			}
			if len(segs) == 4 {
				return p.handleGroupItem(ctx, req, method, segs[3]), nil
			}
		}
		if len(segs) == 4 && segs[2] == "conversations" && segs[3] == "import" && method == http.MethodPost {
			var in ImportHistoryRequest
			if err := json.Unmarshal(req.Body, &in); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
			}
			in.SpaceSlug = spaceSlug
			res, err := p.ImportHistory(ctx, req.Principal, in)
			if err != nil {
				return mapHubErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusCreated, res), nil
		}
	}

	// --- Groups ---
	if len(segs) == 1 && segs[0] == "groups" {
		return p.handleGroupsCollection(ctx, req, method, suitekit.ParseQueryParam(req.Query, "space_slug")), nil
	}
	if len(segs) == 2 && segs[0] == "groups" {
		return p.handleGroupItem(ctx, req, method, segs[1]), nil
	}

	// --- Agents / Agent Profiles ---
	if len(segs) == 1 && (segs[0] == "agents" || segs[0] == "agent-profiles") {
		return p.handleAgentsCollection(ctx, req, method), nil
	}
	if len(segs) == 2 && (segs[0] == "agents" || segs[0] == "agent-profiles") {
		return p.handleAgentItem(ctx, req, method, segs[1]), nil
	}

	// --- Conversations Collection & Global Actions ---
	if len(segs) == 1 && segs[0] == "conversations" {
		switch method {
		case http.MethodGet:
			spaceSlug := suitekit.ParseQueryParam(req.Query, "space_slug")
			if spaceSlug != "" {
				if err := authorizeSpace(req.Principal, "", spaceSlug, false); err != nil {
					return mapHubErr(err), nil
				}
			}
			all, err := p.store.ListConversations(ctx, spaceSlug)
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
			if strings.TrimSpace(req.Principal.OrgID) == "" {
				return mapHubErr(ErrForbidden), nil
			}
			if c.SpaceSlug == "" {
				c.SpaceSlug = req.Principal.SpaceSlug
			}
			if err := authorizeSpace(req.Principal, c.SpaceID, c.SpaceSlug, true); err != nil {
				return mapHubErr(err), nil
			}
			// Enforce tenant, creator, and server-owned fields strictly from authenticated Principal
			c.ID = ""
			c.OrgID = strings.TrimSpace(req.Principal.OrgID)
			c.OwnerID = req.Principal.UserID
			c.LastSeq = 0
			c.MemoryVersion = 0
			c.PinnedMessageIDs = nil
			if strings.TrimSpace(c.GroupID) != "" {
				grp, gErr := p.store.GetGroup(ctx, c.GroupID)
				if gErr != nil {
					return mapHubErr(gErr), nil
				}
				if err := authorizeGroup(req.Principal, grp, false); err != nil {
					return mapHubErr(err), nil
				}
			}
			created, err := p.store.CreateConversation(ctx, c, nil)
			if err != nil {
				return mapHubErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusCreated, created), nil
		}
	}

	if len(segs) == 2 && segs[0] == "conversations" {
		switch {
		case segs[1] == "unread-summary" && method == http.MethodGet:
			spaceSlug := suitekit.ParseQueryParam(req.Query, "space_slug")
			if spaceSlug != "" {
				if err := authorizeSpace(req.Principal, "", spaceSlug, false); err != nil {
					return mapHubErr(err), nil
				}
			}
			summary, err := p.store.UnreadSummary(ctx, req.Principal.OrgID, req.Principal.UserID, spaceSlug)
			if err != nil {
				return mapHubErr(err), nil
			}
			// Filter by SpaceACL
			filtered := make([]UnreadSummaryItem, 0, len(summary.Conversations))
			var total int64
			for _, it := range summary.Conversations {
				if err := authorizeSpace(req.Principal, "", it.SpaceSlug, false); err == nil {
					filtered = append(filtered, it)
					total += it.UnreadCount
				}
			}
			summary.Conversations = filtered
			summary.TotalUnread = total
			return wireclient.JSONResponse(http.StatusOK, summary), nil

		case segs[1] == "kill-switch" && method == http.MethodPost:
			orgID := strings.TrimSpace(req.Principal.OrgID)
			if !isOrgAdmin(req.Principal) || orgID == "" {
				return mapHubErr(ErrForbidden), nil
			}
			var in struct {
				Reason string `json:"reason"`
			}
			_ = json.Unmarshal(req.Body, &in)
			res := p.KillSwitchAll(ctx, orgID, in.Reason)
			return wireclient.JSONResponse(http.StatusOK, res), nil

		case segs[1] == "import" && method == http.MethodPost:
			var in ImportHistoryRequest
			if err := json.Unmarshal(req.Body, &in); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
			}
			res, err := p.ImportHistory(ctx, req.Principal, in)
			if err != nil {
				return mapHubErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusCreated, res), nil
		}
	}

	// --- Conversation-Scoped Routes ---
	if len(segs) >= 2 && segs[0] == "conversations" {
		return p.handleConversationRoutes(ctx, req, method, segs), nil
	}

	return suitekit.HTTPError(http.StatusNotFound, "not_found", fmt.Sprintf("route %s %s not found", method, req.Path)), nil
}

func (p *Plugin) handleGroupsCollection(ctx context.Context, req wireclient.HTTPInvokeParams, method, spaceSlug string) wireclient.HTTPInvokeResult {
	switch method {
	case http.MethodGet:
		if spaceSlug != "" {
			if err := authorizeSpace(req.Principal, "", spaceSlug, false); err != nil {
				return mapHubErr(err)
			}
		}
		gs, err := p.store.ListGroups(ctx, spaceSlug)
		if err != nil {
			return suitekit.HTTPError(http.StatusInternalServerError, "store_error", err.Error())
		}
		visible := make([]ConversationGroup, 0, len(gs))
		for i := range gs {
			if err := authorizeGroup(req.Principal, &gs[i], false); err == nil {
				visible = append(visible, gs[i])
			}
		}
		return wireclient.JSONResponse(http.StatusOK, map[string]any{"groups": visible})

	case http.MethodPost:
		var g ConversationGroup
		if err := json.Unmarshal(req.Body, &g); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error())
		}
		if strings.TrimSpace(req.Principal.OrgID) == "" {
			return mapHubErr(ErrForbidden)
		}
		if g.SpaceSlug == "" {
			g.SpaceSlug = defaultNonEmpty(spaceSlug, req.Principal.SpaceSlug)
		}
		if err := authorizeSpace(req.Principal, g.SpaceID, g.SpaceSlug, true); err != nil {
			return mapHubErr(err)
		}
		g.ID = ""
		g.OrgID = strings.TrimSpace(req.Principal.OrgID)
		created, err := p.store.CreateGroup(ctx, g)
		if err != nil {
			return mapHubErr(err)
		}
		return wireclient.JSONResponse(http.StatusCreated, created)
	}
	return suitekit.HTTPError(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
}

func (p *Plugin) handleGroupItem(ctx context.Context, req wireclient.HTTPInvokeParams, method, groupID string) wireclient.HTTPInvokeResult {
	g, err := p.store.GetGroup(ctx, groupID)
	if err != nil {
		return mapHubErr(err)
	}
	switch method {
	case http.MethodGet:
		if err := authorizeGroup(req.Principal, g, false); err != nil {
			return mapHubErr(err)
		}
		return wireclient.JSONResponse(http.StatusOK, g)
	case http.MethodPatch:
		if err := authorizeGroup(req.Principal, g, true); err != nil {
			return mapHubErr(err)
		}
		var in UpdateGroupInput
		if err := json.Unmarshal(req.Body, &in); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error())
		}
		updated, err := p.store.UpdateGroup(ctx, g.ID, in)
		if err != nil {
			return mapHubErr(err)
		}
		return wireclient.JSONResponse(http.StatusOK, updated)
	case http.MethodDelete:
		if err := authorizeGroup(req.Principal, g, true); err != nil {
			return mapHubErr(err)
		}
		if err := p.store.DeleteGroup(ctx, g.ID); err != nil {
			return mapHubErr(err)
		}
		return wireclient.JSONResponse(http.StatusOK, map[string]any{"deleted": true, "id": g.ID})
	}
	return suitekit.HTTPError(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
}

func (p *Plugin) handleAgentsCollection(ctx context.Context, req wireclient.HTTPInvokeParams, method string) wireclient.HTTPInvokeResult {
	switch method {
	case http.MethodGet:
		spaceSlug := suitekit.ParseQueryParam(req.Query, "space_slug")
		if spaceSlug != "" {
			if err := authorizeSpace(req.Principal, "", spaceSlug, false); err != nil {
				return mapHubErr(err)
			}
		}
		agents, err := p.store.ListAgentProfiles(ctx, req.Principal.OrgID, spaceSlug)
		if err != nil {
			return suitekit.HTTPError(http.StatusInternalServerError, "store_error", err.Error())
		}
		visible := make([]AgentProfile, 0, len(agents))
		for i := range agents {
			if err := authorizeAgentProfile(req.Principal, &agents[i], false); err == nil {
				visible = append(visible, agents[i])
			}
		}
		return wireclient.JSONResponse(http.StatusOK, map[string]any{"agents": visible, "items": visible})

	case http.MethodPost, http.MethodPut:
		var prof AgentProfile
		if err := json.Unmarshal(req.Body, &prof); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error())
		}
		if strings.TrimSpace(req.Principal.OrgID) == "" {
			return mapHubErr(ErrForbidden)
		}
		if prof.SpaceSlug == "" {
			prof.SpaceSlug = req.Principal.SpaceSlug
		}
		if err := authorizeSpace(req.Principal, prof.SpaceID, prof.SpaceSlug, true); err != nil {
			return mapHubErr(err)
		}
		// Strictly bind OrgID and CreatedBy from authenticated Principal and clear caller ID
		prof.ID = ""
		prof.OrgID = strings.TrimSpace(req.Principal.OrgID)
		prof.CreatedBy = req.Principal.UserID
		if existing, err := p.store.GetAgentProfileBySlug(ctx, prof.OrgID, prof.Slug); err == nil && existing != nil {
			if err := authorizeAgentProfile(req.Principal, existing, true); err != nil {
				return mapHubErr(err)
			}
		}
		saved, err := p.store.UpsertAgentProfile(ctx, prof)
		if err != nil {
			return mapHubErr(err)
		}
		return wireclient.JSONResponse(http.StatusOK, saved)
	}
	return suitekit.HTTPError(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
}

func (p *Plugin) handleAgentItem(ctx context.Context, req wireclient.HTTPInvokeParams, method, idOrSlug string) wireclient.HTTPInvokeResult {
	prof, err := p.store.GetAgentProfileByID(ctx, req.Principal.OrgID, idOrSlug)
	if errors.Is(err, ErrNotFound) {
		prof, err = p.store.GetAgentProfileBySlug(ctx, req.Principal.OrgID, idOrSlug)
	}
	if err != nil {
		return mapHubErr(err)
	}
	switch method {
	case http.MethodGet:
		if err := authorizeAgentProfile(req.Principal, prof, false); err != nil {
			return mapHubErr(err)
		}
		return wireclient.JSONResponse(http.StatusOK, prof)
	case http.MethodPatch:
		if err := authorizeAgentProfile(req.Principal, prof, true); err != nil {
			return mapHubErr(err)
		}
		var patch struct {
			Name          *string        `json:"name"`
			Kind          *string        `json:"kind"`
			Engine        *string        `json:"engine"`
			ModelAlias    *string        `json:"model_alias"`
			BillingMode   *string        `json:"billing_mode"`
			PersonaMD     *string        `json:"persona_md"`
			Status        *string        `json:"status"`
			ToolScope     map[string]any `json:"tool_scope"`
			DefaultPolicy map[string]any `json:"default_policy"`
		}
		if err := json.Unmarshal(req.Body, &patch); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error())
		}
		if patch.Name != nil {
			prof.Name = strings.TrimSpace(*patch.Name)
		}
		if patch.Kind != nil {
			prof.Kind = strings.TrimSpace(*patch.Kind)
		}
		if patch.Engine != nil {
			prof.Engine = strings.TrimSpace(*patch.Engine)
		}
		if patch.ModelAlias != nil {
			prof.ModelAlias = strings.TrimSpace(*patch.ModelAlias)
		}
		if patch.BillingMode != nil {
			prof.BillingMode = strings.TrimSpace(*patch.BillingMode)
		}
		if patch.PersonaMD != nil {
			prof.PersonaMD = *patch.PersonaMD
		}
		if patch.Status != nil {
			prof.Status = strings.TrimSpace(*patch.Status)
		}
		if patch.ToolScope != nil {
			prof.ToolScope = patch.ToolScope
		}
		if patch.DefaultPolicy != nil {
			prof.DefaultPolicy = patch.DefaultPolicy
		}
		saved, err := p.store.UpsertAgentProfile(ctx, *prof)
		if err != nil {
			return mapHubErr(err)
		}
		return wireclient.JSONResponse(http.StatusOK, saved)
	case http.MethodDelete:
		if err := authorizeAgentProfile(req.Principal, prof, true); err != nil {
			return mapHubErr(err)
		}
		if err := p.store.DeleteAgentProfile(ctx, prof.OrgID, prof.ID); err != nil {
			return mapHubErr(err)
		}
		return wireclient.JSONResponse(http.StatusOK, map[string]any{"deleted": true, "id": prof.ID})
	}
	return suitekit.HTTPError(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
}

func (p *Plugin) handleConversationRoutes(ctx context.Context, req wireclient.HTTPInvokeParams, method string, segs []string) wireclient.HTTPInvokeResult {
	cid := segs[1]
	conv, err := p.store.GetConversation(ctx, cid)
	if err != nil {
		return mapHubErr(err)
	}

	// Self-join on public space channel must verify OrgID + write SpaceACL, NEVER allow joining private conversations,
	// NEVER allow muted users to self-unmute, and NEVER overwrite an existing active participant's role!
	if len(segs) == 3 && segs[2] == "join" && method == http.MethodPost {
		if !strings.EqualFold(conv.Visibility, "space") {
			return mapHubErr(ErrForbidden)
		}
		if err := authorizeOrg(req.Principal, conv.OrgID); err != nil {
			return mapHubErr(err)
		}
		if err := authorizeSpace(req.Principal, conv.SpaceID, conv.SpaceSlug, true); err != nil {
			return mapHubErr(err)
		}
		existing, gErr := p.store.GetParticipant(ctx, conv.ID, "user", req.Principal.UserID)
		if gErr != nil && !errors.Is(gErr, ErrNotFound) {
			return mapHubErr(gErr)
		}
		role := "member"
		if existing != nil {
			if strings.EqualFold(existing.Status, "muted") {
				return mapHubErr(ErrForbidden)
			}
			if strings.EqualFold(existing.Status, "active") {
				return wireclient.JSONResponse(http.StatusOK, existing)
			}
			if strings.TrimSpace(existing.Role) != "" {
				role = existing.Role
			}
		}
		part, err := p.store.UpsertParticipant(ctx, Participant{
			ConversationID: conv.ID,
			SubjectType:    "user",
			SubjectID:      req.Principal.UserID,
			Role:           role,
			Status:         "active",
		})
		if err != nil {
			return mapHubErr(err)
		}
		p.publishEvent(conv.ID, "participant.updated", conv.LastSeq, part)
		return wireclient.JSONResponse(http.StatusOK, part)
	}

	if err := p.authorizeConversation(ctx, req.Principal, conv); err != nil {
		return mapHubErr(err)
	}

	// /conversations/{id}
	if len(segs) == 2 {
		switch method {
		case http.MethodGet:
			unread, _ := p.store.GetUnreadCount(ctx, cid, req.Principal.UserID)
			parts, _ := p.store.ListParticipants(ctx, cid)
			return wireclient.JSONResponse(http.StatusOK, map[string]any{
				"conversation":     conv,
				"unread_count":     unread,
				"participants":     parts,
				"visibility_scope": BuildEffectiveVisibilityScope(conv, req.Principal),
			})
		case http.MethodPatch:
			if err := p.authorizeConversationManage(ctx, req.Principal, conv); err != nil {
				return mapHubErr(err)
			}
			var in UpdateConversationInput
			if err := json.Unmarshal(req.Body, &in); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error())
			}
			if in.GroupID != nil && strings.TrimSpace(*in.GroupID) != "" {
				grp, gErr := p.store.GetGroup(ctx, *in.GroupID)
				if gErr != nil {
					return mapHubErr(gErr)
				}
				if err := authorizeGroup(req.Principal, grp, false); err != nil {
					return mapHubErr(err)
				}
			}
			updated, err := p.store.UpdateConversation(ctx, cid, in)
			if err != nil {
				return mapHubErr(err)
			}
			p.publishEvent(cid, "conversation.updated", updated.LastSeq, updated)
			return wireclient.JSONResponse(http.StatusOK, updated)
		case http.MethodDelete:
			if err := p.authorizeConversationManage(ctx, req.Principal, conv); err != nil {
				return mapHubErr(err)
			}
			if err := p.store.DeleteConversation(ctx, cid); err != nil {
				return mapHubErr(err)
			}
			return wireclient.JSONResponse(http.StatusOK, map[string]any{"deleted": true, "id": cid})
		}
	}

	// /conversations/{id}/<action>
	if len(segs) == 3 {
		switch segs[2] {
		case "memory":
			if method == http.MethodPatch {
				if err := p.authorizeConversationManage(ctx, req.Principal, conv); err != nil {
					return mapHubErr(err)
				}
				var in struct {
					MemoryMD string `json:"memory_md"`
				}
				if err := json.Unmarshal(req.Body, &in); err != nil {
					return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error())
				}
				updated, err := p.store.UpdateConversationMemory(ctx, cid, in.MemoryMD)
				if err != nil {
					return mapHubErr(err)
				}
				return wireclient.JSONResponse(http.StatusOK, updated)
			}

		case "compact":
			if method == http.MethodPost {
				var in struct {
					KeepRecent int `json:"keep_recent"`
				}
				_ = json.Unmarshal(req.Body, &in)
				res, err := p.CompactConversation(ctx, req.Principal, cid, in.KeepRecent)
				if err != nil {
					return mapHubErr(err)
				}
				return wireclient.JSONResponse(http.StatusOK, res)
			}

		case "runs":
			if method == http.MethodGet {
				if ctrl, ok := p.headlessClient.(HeadlessRunController); ok {
					if items, err := ctrl.ListRuns(ctx, conv.SpaceID, conv.SpaceSlug, conv.ID); err == nil {
						return wireclient.JSONResponse(http.StatusOK, map[string]any{"runs": items, "items": items})
					}
				}
				msgs, _ := p.store.ListMessages(ctx, cid, 200)
				items := make([]HeadlessRunSummary, 0)
				for _, m := range msgs {
					if m.RunID != "" {
						items = append(items, HeadlessRunSummary{
							RunID:          m.RunID,
							ConversationID: m.ConversationID,
							Status:         m.Status,
							Output:         m.ContentMD,
							Error:          m.Error,
							CreatedAt:      m.SentAt.Format(time.RFC3339),
						})
					}
				}
				return wireclient.JSONResponse(http.StatusOK, map[string]any{"runs": items, "items": items})
			}

		case "events", "stream":
			if method == http.MethodGet {
				lastEventID := parseLastEventID(req.Headers, req.Query)
				afterSeq, _ := strconv.ParseInt(suitekit.ParseQueryParam(req.Query, "after_seq"), 10, 64)
				waitMs, _ := strconv.Atoi(suitekit.ParseQueryParam(req.Query, "wait_ms"))
				format := strings.ToLower(suitekit.ParseQueryParam(req.Query, "format"))
				events, latestID := p.CollectEventsSnapshot(ctx, cid, lastEventID, afterSeq, time.Duration(waitMs)*time.Millisecond)
				if format == "json" {
					return wireclient.JSONResponse(http.StatusOK, map[string]any{
						"conversation_id": cid,
						"last_event_id":   latestID,
						"events":          events,
					})
				}
				hdrs := map[string]string{
					"Cache-Control":  "no-cache",
					"X-Last-Event-ID": strconv.FormatInt(latestID, 10),
				}
				return suitekit.TextResponse(http.StatusOK, "text/event-stream; charset=utf-8", hdrs, FormatSSEBatch(events))
			}

		case "messages":
			switch method {
			case http.MethodGet:
				limit, _ := strconv.Atoi(suitekit.ParseQueryParam(req.Query, "limit"))
				afterSeq, _ := strconv.ParseInt(suitekit.ParseQueryParam(req.Query, "after_seq"), 10, 64)
				beforeSeq, _ := strconv.ParseInt(suitekit.ParseQueryParam(req.Query, "before_seq"), 10, 64)
				parentID, _ := strconv.ParseInt(suitekit.ParseQueryParam(req.Query, "parent_message_id"), 10, 64)
				topLevelOnly := suitekit.ParseQueryParam(req.Query, "top_level_only") == "true"
				pinnedOnly := suitekit.ParseQueryParam(req.Query, "pinned_only") == "true"
				msgs, err := p.store.ListMessagesPage(ctx, cid, MessageListFilter{
					AfterSeq:        afterSeq,
					BeforeSeq:       beforeSeq,
					ParentMessageID: parentID,
					TopLevelOnly:    topLevelOnly,
					PinnedOnly:      pinnedOnly,
					Limit:           limit,
				})
				if err != nil {
					return mapHubErr(err)
				}
				return wireclient.JSONResponse(http.StatusOK, map[string]any{"messages": msgs})

			case http.MethodPost:
				if err := p.authorizeConversationPost(ctx, req.Principal, conv); err != nil {
					return mapHubErr(err)
				}
				// Strict anti-impersonation DTO: NEVER accept sender_type, sender_id, run_id, status, or error from client!
				var in struct {
					ContentMD          string   `json:"content_md"`
					MessageKind        string   `json:"message_kind"`
					ParentMessageID    int64    `json:"parent_message_id"`
					BroadcastToChannel bool     `json:"broadcast_to_channel"`
					Mentions           []string `json:"mentions"`
					Refs               []any    `json:"refs"`
				}
				if err := json.Unmarshal(req.Body, &in); err != nil {
					return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error())
				}
				content := strings.TrimSpace(in.ContentMD)
				if content == "" {
					return suitekit.HTTPError(http.StatusBadRequest, "invalid_input", "content_md is required")
				}
				if len(content) > MaxMessageContentBytes {
					return suitekit.HTTPError(http.StatusRequestEntityTooLarge, "payload_too_large", "content_md exceeds 64KiB")
				}
				msgKind := "text"
				if strings.EqualFold(strings.TrimSpace(in.MessageKind), "media") {
					msgKind = "media"
				}
				msg, err := p.store.AppendMessage(ctx, Message{
					ConversationID:     cid,
					Direction:          "internal",
					SenderType:         "user",
					SenderID:           req.Principal.UserID,
					MessageKind:        msgKind,
					ContentMD:          content,
					Mentions:           in.Mentions,
					Refs:               in.Refs,
					RunID:              "",
					Status:             "complete",
					Error:              "",
					ParentMessageID:    in.ParentMessageID,
					BroadcastToChannel: in.BroadcastToChannel,
				})
				if err != nil {
					return mapHubErr(err)
				}
				p.publishEvent(cid, "message.created", msg.Seq, msg)
				return wireclient.JSONResponse(http.StatusCreated, msg)
			}

		case "participants":
			switch method {
			case http.MethodGet:
				parts, err := p.store.ListParticipants(ctx, cid)
				if err != nil {
					return mapHubErr(err)
				}
				return wireclient.JSONResponse(http.StatusOK, map[string]any{"participants": parts})
			case http.MethodPost:
				if err := p.authorizeConversationManage(ctx, req.Principal, conv); err != nil {
					return mapHubErr(err)
				}
				var part Participant
				if err := json.Unmarshal(req.Body, &part); err != nil {
					return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error())
				}
				part.ConversationID = cid
				if err := normalizeParticipantFields(&part); err != nil {
					return mapHubErr(err)
				}
				if strings.EqualFold(part.Role, "owner") && !isOwnerOrOrgAdmin(req.Principal, conv) {
					return mapHubErr(ErrForbidden)
				}
				// Prevent non-owner moderators from mutating/demoting an existing owner or conv.OwnerID
				if !isOwnerOrOrgAdmin(req.Principal, conv) {
					if part.SubjectType == "user" && part.SubjectID == conv.OwnerID {
						return mapHubErr(ErrForbidden)
					}
					if existing, eErr := p.store.GetParticipant(ctx, cid, part.SubjectType, part.SubjectID); eErr == nil && existing != nil && strings.EqualFold(existing.Role, "owner") {
						return mapHubErr(ErrForbidden)
					}
				}
				saved, err := p.store.UpsertParticipant(ctx, part)
				if err != nil {
					return mapHubErr(err)
				}
				p.publishEvent(cid, "participant.updated", conv.LastSeq, saved)
				return wireclient.JSONResponse(http.StatusCreated, saved)
			}

		case "leave":
			if method == http.MethodPost {
				existing, gErr := p.store.GetParticipant(ctx, cid, "user", req.Principal.UserID)
				if gErr != nil && !errors.Is(gErr, ErrNotFound) {
					return mapHubErr(gErr)
				}
				if existing != nil && strings.EqualFold(existing.Status, "muted") && !isOwnerOrOrgAdmin(req.Principal, conv) {
					return mapHubErr(ErrForbidden)
				}
				if err := p.store.RemoveParticipant(ctx, cid, req.Principal.UserID); err != nil && !errors.Is(err, ErrNotFound) {
					return mapHubErr(err)
				}
				return wireclient.JSONResponse(http.StatusOK, map[string]any{"left": true, "conversation_id": cid})
			}

		case "read":
			if method == http.MethodPost {
				var in struct {
					LastReadSeq   int64 `json:"last_read_seq"`
					RootMessageID int64 `json:"root_message_id"`
				}
				_ = json.Unmarshal(req.Body, &in)
				unread, err := p.store.MarkRead(ctx, cid, req.Principal.UserID, in.LastReadSeq, in.RootMessageID)
				if err != nil {
					return mapHubErr(err)
				}
				p.publishEvent(cid, "read.updated", in.LastReadSeq, map[string]any{
					"user_id":      req.Principal.UserID,
					"unread_count": unread,
				})
				return wireclient.JSONResponse(http.StatusOK, map[string]any{"unread_count": unread})
			}

		case "trigger-run":
			if method == http.MethodPost {
				var in struct {
					AgentSlug string `json:"agent_slug"`
					Prompt    string `json:"prompt"`
				}
				if err := json.Unmarshal(req.Body, &in); err != nil {
					return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error())
				}
				res, err := p.TriggerAgentRun(ctx, req.Principal, cid, in.AgentSlug, in.Prompt)
				if err != nil {
					return mapHubErr(err)
				}
				return wireclient.JSONResponse(http.StatusAccepted, res)
			}

		case "room-turn":
			if method == http.MethodPost {
				var in RoomTurnRequest
				if err := json.Unmarshal(req.Body, &in); err != nil {
					return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error())
				}
				in.TriggerSenderType = "user"
				res, err := p.RunRoomTurn(ctx, req.Principal, cid, in)
				if err != nil {
					return mapHubErr(err)
				}
				return wireclient.JSONResponse(http.StatusOK, res)
			}

		case "room-stop", "stop", "abort":
			if method == http.MethodPost {
				if err := p.authorizeConversationManage(ctx, req.Principal, conv); err != nil {
					return mapHubErr(err)
				}
				var in struct {
					Reason string `json:"reason"`
				}
				_ = json.Unmarshal(req.Body, &in)
				res := p.StopRoom(ctx, cid, in.Reason)
				return wireclient.JSONResponse(http.StatusOK, res)
			}

		case "promote-kb":
			if method == http.MethodPost {
				var in PromoteKBRequest
				if err := json.Unmarshal(req.Body, &in); err != nil && len(req.Body) > 0 {
					return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error())
				}
				res, err := p.PromoteConversationKB(ctx, req.Principal, cid, in)
				if err != nil {
					return mapHubErr(err)
				}
				return wireclient.JSONResponse(http.StatusOK, res)
			}
		}
	}

	// /conversations/{id}/participants/{pid}
	if len(segs) == 4 && segs[2] == "participants" {
		pid := segs[3]
		targetPart, targetErr := p.findParticipantByIDOrSubject(ctx, cid, pid)
		isTargetOwner := (conv.OwnerID != "" && pid == conv.OwnerID) ||
			(targetErr == nil && targetPart != nil && (strings.EqualFold(targetPart.Role, "owner") || (targetPart.SubjectType == "user" && targetPart.SubjectID == conv.OwnerID)))
		switch method {
		case http.MethodPatch:
			var in UpdateParticipantInput
			if err := json.Unmarshal(req.Body, &in); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error())
			}
			// Self can update only notification_level; role/status changes require manage permission
			if in.Role != nil || in.Status != nil || pid != req.Principal.UserID {
				if err := p.authorizeConversationManage(ctx, req.Principal, conv); err != nil {
					return mapHubErr(err)
				}
			}
			if in.Role != nil && strings.EqualFold(strings.TrimSpace(*in.Role), "owner") && !isOwnerOrOrgAdmin(req.Principal, conv) {
				return mapHubErr(ErrForbidden)
			}
			if isTargetOwner && (in.Role != nil || in.Status != nil) && !isOwnerOrOrgAdmin(req.Principal, conv) {
				return mapHubErr(ErrForbidden)
			}
			updated, err := p.store.UpdateParticipant(ctx, cid, pid, in)
			if err != nil {
				return mapHubErr(err)
			}
			p.publishEvent(cid, "participant.updated", conv.LastSeq, updated)
			return wireclient.JSONResponse(http.StatusOK, updated)

		case http.MethodDelete:
			isSelf := pid == req.Principal.UserID ||
				(targetErr == nil && targetPart != nil && targetPart.SubjectType == "user" && targetPart.SubjectID == req.Principal.UserID)
			if isSelf {
				existing, gErr := p.store.GetParticipant(ctx, cid, "user", req.Principal.UserID)
				if gErr != nil && !errors.Is(gErr, ErrNotFound) {
					return mapHubErr(gErr)
				}
				if existing != nil && strings.EqualFold(existing.Status, "muted") && !isOwnerOrOrgAdmin(req.Principal, conv) {
					return mapHubErr(ErrForbidden)
				}
			} else {
				if err := p.authorizeConversationManage(ctx, req.Principal, conv); err != nil {
					return mapHubErr(err)
				}
				if isTargetOwner && !isOwnerOrOrgAdmin(req.Principal, conv) {
					return mapHubErr(ErrForbidden)
				}
			}
			if err := p.store.RemoveParticipant(ctx, cid, pid); err != nil {
				return mapHubErr(err)
			}
			return wireclient.JSONResponse(http.StatusOK, map[string]any{"removed": true, "participant_id": pid})
		}
	}

	// /conversations/{id}/messages/{msg_id}[/reactions|/pin|/retract]
	if len(segs) >= 4 && segs[2] == "messages" {
		msgID, parseErr := strconv.ParseInt(segs[3], 10, 64)
		if parseErr != nil || msgID <= 0 {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_input", "invalid message id")
		}
		if len(segs) == 4 {
			switch method {
			case http.MethodGet:
				msg, err := p.store.GetMessage(ctx, cid, msgID)
				if err != nil {
					return mapHubErr(err)
				}
				return wireclient.JSONResponse(http.StatusOK, msg)
			case http.MethodPatch:
				msg, err := p.store.GetMessage(ctx, cid, msgID)
				if err != nil {
					return mapHubErr(err)
				}
				if err := p.authorizeMessageMutate(ctx, req.Principal, conv, msg); err != nil {
					return mapHubErr(err)
				}
				var in struct {
					ContentMD string `json:"content_md"`
				}
				if err := json.Unmarshal(req.Body, &in); err != nil {
					return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error())
				}
				content := strings.TrimSpace(in.ContentMD)
				if content == "" {
					return suitekit.HTTPError(http.StatusBadRequest, "invalid_input", "content_md is required")
				}
				if len(content) > MaxMessageContentBytes {
					return suitekit.HTTPError(http.StatusRequestEntityTooLarge, "payload_too_large", "content_md exceeds 64KiB")
				}
				updated, err := p.store.EditMessage(ctx, cid, msgID, content)
				if err != nil {
					return mapHubErr(err)
				}
				p.publishEvent(cid, "message.updated", updated.Seq, updated)
				return wireclient.JSONResponse(http.StatusOK, updated)
			case http.MethodDelete:
				msg, err := p.store.GetMessage(ctx, cid, msgID)
				if err != nil {
					return mapHubErr(err)
				}
				if err := p.authorizeMessageMutate(ctx, req.Principal, conv, msg); err != nil {
					return mapHubErr(err)
				}
				retracted, err := p.store.RetractMessage(ctx, cid, msgID)
				if err != nil {
					return mapHubErr(err)
				}
				p.publishEvent(cid, "message.retracted", retracted.Seq, retracted)
				return wireclient.JSONResponse(http.StatusOK, retracted)
			}
		}
		if len(segs) == 5 && method == http.MethodPost {
			switch segs[4] {
			case "retract":
				msg, err := p.store.GetMessage(ctx, cid, msgID)
				if err != nil {
					return mapHubErr(err)
				}
				if err := p.authorizeMessageMutate(ctx, req.Principal, conv, msg); err != nil {
					return mapHubErr(err)
				}
				retracted, err := p.store.RetractMessage(ctx, cid, msgID)
				if err != nil {
					return mapHubErr(err)
				}
				p.publishEvent(cid, "message.retracted", retracted.Seq, retracted)
				return wireclient.JSONResponse(http.StatusOK, retracted)

			case "reactions":
				if err := p.authorizeConversationPost(ctx, req.Principal, conv); err != nil {
					return mapHubErr(err)
				}
				var in struct {
					Emoji string `json:"emoji"`
				}
				if err := json.Unmarshal(req.Body, &in); err != nil {
					return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error())
				}
				if len(strings.TrimSpace(in.Emoji)) > 32 {
					return suitekit.HTTPError(http.StatusBadRequest, "invalid_input", "emoji too long")
				}
				updated, err := p.store.ToggleReaction(ctx, cid, msgID, in.Emoji, req.Principal.UserID)
				if err != nil {
					return mapHubErr(err)
				}
				p.publishEvent(cid, "message.reaction", updated.Seq, updated)
				return wireclient.JSONResponse(http.StatusOK, updated)

			case "pin":
				if err := p.authorizeConversationManage(ctx, req.Principal, conv); err != nil {
					return mapHubErr(err)
				}
				var in struct {
					Pinned *bool `json:"pinned"`
				}
				_ = json.Unmarshal(req.Body, &in)
				pinVal := true
				if in.Pinned != nil {
					pinVal = *in.Pinned
				}
				updated, err := p.store.SetMessagePinned(ctx, cid, msgID, pinVal)
				if err != nil {
					return mapHubErr(err)
				}
				p.publishEvent(cid, "message.pinned", updated.Seq, updated)
				return wireclient.JSONResponse(http.StatusOK, updated)
			}
		}
	}

	// /conversations/{id}/threads/{root_id}
	if len(segs) == 4 && segs[2] == "threads" {
		rootID, parseErr := strconv.ParseInt(segs[3], 10, 64)
		if parseErr != nil || rootID <= 0 {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_input", "invalid thread root_id")
		}
		switch method {
		case http.MethodGet:
			rootMsg, err := p.store.GetMessage(ctx, cid, rootID)
			if err != nil {
				return mapHubErr(err)
			}
			replies, err := p.store.ListMessagesPage(ctx, cid, MessageListFilter{
				ParentMessageID: rootID,
				Limit:           200,
			})
			if err != nil {
				return mapHubErr(err)
			}
			return wireclient.JSONResponse(http.StatusOK, map[string]any{
				"root":    rootMsg,
				"replies": replies,
			})
		case http.MethodPatch:
			if err := p.authorizeConversationManage(ctx, req.Principal, conv); err != nil {
				return mapHubErr(err)
			}
			var in ThreadMetaUpdate
			if err := json.Unmarshal(req.Body, &in); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error())
			}
			updated, err := p.store.UpdateThreadMeta(ctx, cid, rootID, in)
			if err != nil {
				return mapHubErr(err)
			}
			return wireclient.JSONResponse(http.StatusOK, updated)
		}
	}

	return suitekit.HTTPError(http.StatusNotFound, "not_found", fmt.Sprintf("route %s %s not found", method, req.Path))
}

func (p *Plugin) findParticipantByIDOrSubject(ctx context.Context, convID, pid string) (*Participant, error) {
	parts, err := p.store.ListParticipants(ctx, convID)
	if err != nil {
		return nil, err
	}
	for i := range parts {
		if parts[i].ID == pid || parts[i].SubjectID == pid {
			cp := parts[i]
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func mapHubErr(err error) wireclient.HTTPInvokeResult {
	switch {
	case errors.Is(err, ErrNotFound):
		return suitekit.HTTPError(http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, ErrInvalidInput):
		return suitekit.HTTPError(http.StatusBadRequest, "invalid_input", err.Error())
	case errors.Is(err, ErrForbidden):
		return suitekit.HTTPError(http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, ErrConflict):
		return suitekit.HTTPError(http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, ErrLoopCircuitTripped):
		return suitekit.HTTPError(http.StatusTooManyRequests, "loop_circuit_tripped", err.Error())
	case errors.Is(err, ErrPayloadTooLarge):
		return suitekit.HTTPError(http.StatusRequestEntityTooLarge, "payload_too_large", err.Error())
	default:
		return suitekit.HTTPError(http.StatusInternalServerError, "internal_error", err.Error())
	}
}
