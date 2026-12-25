package meetings

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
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
	DefaultSlug = "workspace-meetings"

	DefaultVFSBaseURL    = "http://fdbase:8080"
	DefaultTicketTTL     = 5 * time.Minute
	MaxTicketTTL         = 15 * time.Minute
	DefaultMaxAudioBytes = 512 << 20 // 512 MiB out-of-band audio cap

	AudioOpUpload   = "audio_upload"
	AudioOpDownload = "audio_download"

	ToolListMeetings      = "meetings.list"
	ToolCreateMeeting     = "meetings.create"
	ToolGetMeeting        = "meetings.get"
	ToolUpdateNotes       = "meetings.update_notes"
	ToolUpsertActionItems = "meetings.upsert_action_items"
	ToolIssueAudioTicket  = "meetings.issue_audio_ticket"
	ToolVerifyAudioTicket = "meetings.verify_audio_ticket"
)

var (
	ErrTicketInvalid = errors.New("workspace-meetings: invalid scoped audio ticket")
	ErrTicketExpired = errors.New("workspace-meetings: scoped audio ticket expired")
)

// Config configures the workspace-meetings sidecar plugin.
type Config struct {
	Slug              string
	Version           string
	Transport         string
	Endpoint          string
	SocketPath        string
	Token             string
	HeartbeatInterval time.Duration
	VFSBaseURL        string
	TicketSecret      string
	TicketTTL         time.Duration
	Store             Store
	Now               func() time.Time
	Dialer            func(ctx context.Context) (wireclient.Transport, error)
}

// ScopedTicketClaims defines the DECISIONS #26 scoped-ticket / vfs-stream audio transfer contract.
type ScopedTicketClaims struct {
	TicketID     string    `json:"ticket_id"`
	MeetingID    string    `json:"meeting_id"`
	SpaceSlug    string    `json:"space_slug"`
	ActorID      string    `json:"actor_id"`
	Operation    string    `json:"operation"` // "audio_upload" | "audio_download"
	VFSStreamURL string    `json:"vfs_stream_url"`
	MimeType     string    `json:"mime_type,omitempty"`
	MaxBytes     int64     `json:"max_bytes"`
	IssuedAt     time.Time `json:"issued_at"`
	ExpiresAt    time.Time `json:"expires_at"`
}

// IssuedAudioTicket wraps a signed scoped-ticket along with a zero-Base64 wire AttachmentRef.
type IssuedAudioTicket struct {
	Contract   string                   `json:"contract"`
	Ticket     string                   `json:"ticket"`
	Claims     ScopedTicketClaims       `json:"claims"`
	Attachment wireclient.AttachmentRef `json:"attachment"`
}

// Plugin implements the FDBase workspace-meetings out-of-process sidecar over ext/wire v2.
type Plugin struct {
	cfg          Config
	manifest     *extsdk.ManifestV2
	store        Store
	client       *wireclient.Client
	vfsBaseURL   string
	ticketSecret []byte
	ticketTTL    time.Duration
	now          func() time.Time
}

// NewPlugin parses the embedded ManifestV2 and wires all ext/wire v2 handlers.
func NewPlugin(cfg Config) (*Plugin, error) {
	m, err := extsdk.ParseManifestV2(embeddedManifest)
	if err != nil {
		return nil, fmt.Errorf("parse workspace-meetings manifest: %w", err)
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
	vfsBase := strings.TrimSpace(cfg.VFSBaseURL)
	if vfsBase == "" {
		vfsBase = DefaultVFSBaseURL
	}
	if _, err := suitekit.ValidateHTTPServiceURL(vfsBase, "vfs_base_url"); err != nil {
		return nil, err
	}
	vfsBase = strings.TrimRight(vfsBase, "/")

	ttl := cfg.TicketTTL
	if ttl <= 0 {
		ttl = DefaultTicketTTL
	}
	if ttl > MaxTicketTTL {
		ttl = MaxTicketTTL
	}
	secret := strings.TrimSpace(cfg.TicketSecret)
	if secret == "" {
		// Ephemeral per-process fallback key for local dry-runs/tests when no Vault secret is provided.
		secret = "ephemeral-" + suitekit.NewUUID() + "-" + suitekit.NewUUID()
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	suitekit.NormalizePluginTransport(&cfg.Transport, &cfg.Endpoint, &cfg.SocketPath, m.Runtime.Transport)
	mCopy := suitekit.ApplyRuntimeOverrides(m, cfg.Slug, cfg.Version, cfg.Transport, cfg.Endpoint)
	p := &Plugin{
		cfg:          cfg,
		manifest:     mCopy,
		store:        cfg.Store,
		vfsBaseURL:   vfsBase,
		ticketSecret: []byte(secret),
		ticketTTL:    ttl,
		now:          nowFn,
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
			"cap.workspace.meetings/v1",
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

// MeetingURI builds the canonical fdb://<space>/workspace-meetings/meeting/<id> URI.
func MeetingURI(spaceSlug, meetingID string) string {
	if strings.TrimSpace(spaceSlug) == "" {
		spaceSlug = "default"
	}
	return fmt.Sprintf("fdb://%s/%s/meeting/%s", spaceSlug, DefaultSlug, meetingID)
}

// IssueAudioTicket mints a DECISIONS #26-style signed scoped-ticket for out-of-band vfs-stream audio I/O.
func (p *Plugin) IssueAudioTicket(ctx context.Context, principal extsdk.Principal, meetingID, op, mimeType string) (*IssuedAudioTicket, error) {
	op = strings.TrimSpace(op)
	if op != AudioOpUpload && op != AudioOpDownload {
		return nil, fmt.Errorf("%w: operation must be %q or %q", ErrInvalidInput, AudioOpUpload, AudioOpDownload)
	}
	mt, err := p.store.GetMeeting(ctx, meetingID)
	if err != nil {
		return nil, err
	}
	spaceSlug := mt.SpaceSlug
	if spaceSlug == "" {
		spaceSlug = "default"
	}
	now := p.now().UTC()
	exp := now.Add(p.ticketTTL)
	streamURL := fmt.Sprintf("%s/api/v1/spaces/%s/vfs/stream/meetings/%s?op=%s",
		p.vfsBaseURL, url.PathEscape(spaceSlug), url.PathEscape(mt.ID), url.QueryEscape(op))

	if strings.TrimSpace(mimeType) == "" {
		if mt.AudioMimeType != "" {
			mimeType = mt.AudioMimeType
		} else {
			mimeType = "audio/mpeg"
		}
	}

	claims := ScopedTicketClaims{
		TicketID:     suitekit.NewUUID(),
		MeetingID:    mt.ID,
		SpaceSlug:    spaceSlug,
		ActorID:      principal.UserID,
		Operation:    op,
		VFSStreamURL: streamURL,
		MimeType:     mimeType,
		MaxBytes:     DefaultMaxAudioBytes,
		IssuedAt:     now,
		ExpiresAt:    exp,
	}
	rawPayload, err := json.Marshal(claims)
	if err != nil {
		return nil, err
	}
	encPayload := base64.RawURLEncoding.EncodeToString(rawPayload)
	sig := p.signPayload(encPayload)
	ticket := encPayload + "." + sig

	return &IssuedAudioTicket{
		Contract: "scoped-ticket/vfs-stream/v1",
		Ticket:   ticket,
		Claims:   claims,
		Attachment: wireclient.AttachmentRef{
			URI:       MeetingURI(spaceSlug, mt.ID),
			StreamURL: streamURL + "&ticket=" + url.QueryEscape(ticket),
			MimeType:  mimeType,
			SizeBytes: mt.AudioSizeBytes,
			ExpiresAt: exp,
		},
	}, nil
}

// VerifyAudioTicket verifies HMAC signature, expiration, and strict scope binding of a scoped-ticket.
func (p *Plugin) VerifyAudioTicket(ticket, expectedMeetingID, expectedSpaceSlug, expectedOp string) (*ScopedTicketClaims, error) {
	parts := strings.Split(strings.TrimSpace(ticket), ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return nil, ErrTicketInvalid
	}
	expectedSig := p.signPayload(parts[0])
	if !hmac.Equal([]byte(parts[1]), []byte(expectedSig)) {
		return nil, ErrTicketInvalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, ErrTicketInvalid
	}
	var claims ScopedTicketClaims
	if err := json.Unmarshal(raw, &claims); err != nil {
		return nil, ErrTicketInvalid
	}
	if p.now().UTC().After(claims.ExpiresAt) {
		return nil, ErrTicketExpired
	}
	if expectedMeetingID != "" && claims.MeetingID != expectedMeetingID {
		return nil, fmt.Errorf("%w: meeting_id mismatch", ErrTicketInvalid)
	}
	if expectedSpaceSlug != "" && claims.SpaceSlug != expectedSpaceSlug {
		return nil, fmt.Errorf("%w: space_slug mismatch", ErrTicketInvalid)
	}
	if expectedOp != "" && claims.Operation != expectedOp {
		return nil, fmt.Errorf("%w: operation mismatch", ErrTicketInvalid)
	}
	return &claims, nil
}

func (p *Plugin) signPayload(encPayload string) string {
	mac := hmac.New(sha256.New, p.ticketSecret)
	_, _ = mac.Write([]byte(encPayload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// ToolSpecs returns all unified Agent + MCP tools exposed by workspace-meetings.
func (p *Plugin) ToolSpecs() []extsdk.ToolSpec {
	return []extsdk.ToolSpec{
		{
			Name:           ToolListMeetings,
			Title:          "List Meetings",
			Description:    "List meetings in a workspace space.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL0,
			ReadOnly:       true,
			RequiredScopes: []string{"space:read"},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"space_slug": map[string]any{"type": "string"},
					"limit":      map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:           ToolCreateMeeting,
			Title:          "Create Meeting",
			Description:    "Create a new meeting record with optional initial notes and action items.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"title"},
				"properties": map[string]any{
					"space_slug":    map[string]any{"type": "string"},
					"title":         map[string]any{"type": "string"},
					"source":        map[string]any{"type": "string"},
					"user_notes_md": map[string]any{"type": "string"},
					"transcript_md": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolGetMeeting,
			Title:          "Get Meeting",
			Description:    "Retrieve full meeting notes, transcript, and action items by meeting ID.",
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
			Name:           ToolUpdateNotes,
			Title:          "Update Meeting Notes",
			Description:    "Update transcript, user notes, or AI-enhanced summary markdown for a meeting.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id":            map[string]any{"type": "string"},
					"transcript_md": map[string]any{"type": "string"},
					"user_notes_md": map[string]any{"type": "string"},
					"enhanced_md":   map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolUpsertActionItems,
			Title:          "Upsert Meeting Action Items",
			Description:    "Replace or update structured action items on a meeting.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id", "action_items"},
				"properties": map[string]any{
					"id":           map[string]any{"type": "string"},
					"action_items": map[string]any{"type": "array"},
				},
			},
		},
		{
			Name:           ToolIssueAudioTicket,
			Title:          "Issue Scoped Audio Stream Ticket",
			Description:    "Issue a short-lived signed scoped-ticket and vfs-stream URL for out-of-band meeting audio upload/download.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"meeting_id", "operation"},
				"properties": map[string]any{
					"meeting_id": map[string]any{"type": "string"},
					"operation":  map[string]any{"type": "string", "enum": []string{AudioOpUpload, AudioOpDownload}},
					"mime_type":  map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolVerifyAudioTicket,
			Title:          "Verify Scoped Audio Stream Ticket",
			Description:    "Validate a signed scoped-ticket against meeting, space, and operation scope.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL0,
			ReadOnly:       true,
			RequiredScopes: []string{"space:read"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"ticket"},
				"properties": map[string]any{
					"ticket":     map[string]any{"type": "string"},
					"meeting_id": map[string]any{"type": "string"},
					"space_slug": map[string]any{"type": "string"},
					"operation":  map[string]any{"type": "string"},
				},
			},
		},
	}
}

// ExecuteTool dispatches tool calls from fdbased.
func (p *Plugin) ExecuteTool(ctx context.Context, inv extsdk.ToolInvocation) (*extsdk.ToolResult, error) {
	switch inv.ToolName {
	case ToolListMeetings:
		var in struct {
			SpaceSlug string `json:"space_slug"`
			Limit     int    `json:"limit"`
		}
		_ = json.Unmarshal(inv.Arguments, &in)
		if in.SpaceSlug == "" {
			in.SpaceSlug = inv.SpaceSlug
		}
		mts, err := p.store.ListMeetings(ctx, in.SpaceSlug, in.Limit)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(fmt.Sprintf("found %d meeting(s)", len(mts)), map[string]any{"meetings": mts})

	case ToolCreateMeeting:
		var in Meeting
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid create payload: " + err.Error()), nil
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
		mt, err := p.store.CreateMeeting(ctx, in)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(fmt.Sprintf("created meeting %q (%s)", mt.Title, mt.ID), mt)

	case ToolGetMeeting:
		var in struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.ID) == "" {
			return suitekit.ToolErr("meeting id is required"), nil
		}
		mt, err := p.store.GetMeeting(ctx, in.ID)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(mt.Title, mt)

	case ToolUpdateNotes:
		var in struct {
			ID           string `json:"id"`
			TranscriptMD string `json:"transcript_md"`
			UserNotesMD  string `json:"user_notes_md"`
			EnhancedMD   string `json:"enhanced_md"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.ID) == "" {
			return suitekit.ToolErr("meeting id is required"), nil
		}
		mt, err := p.store.UpdateNotes(ctx, in.ID, in.TranscriptMD, in.UserNotesMD, in.EnhancedMD)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("updated notes for "+mt.ID, mt)

	case ToolUpsertActionItems:
		var in struct {
			ID          string       `json:"id"`
			ActionItems []ActionItem `json:"action_items"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.ID) == "" {
			return suitekit.ToolErr("meeting id is required"), nil
		}
		mt, err := p.store.UpsertActionItems(ctx, in.ID, in.ActionItems)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(fmt.Sprintf("updated %d action item(s)", len(mt.ActionItems)), mt)

	case ToolIssueAudioTicket:
		var in struct {
			MeetingID string `json:"meeting_id"`
			Operation string `json:"operation"`
			MimeType  string `json:"mime_type"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.MeetingID) == "" {
			return suitekit.ToolErr("meeting_id and operation are required"), nil
		}
		issued, err := p.IssueAudioTicket(ctx, inv.Principal, in.MeetingID, in.Operation, in.MimeType)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("issued scoped-ticket for "+in.MeetingID, issued)

	case ToolVerifyAudioTicket:
		var in struct {
			Ticket    string `json:"ticket"`
			MeetingID string `json:"meeting_id"`
			SpaceSlug string `json:"space_slug"`
			Operation string `json:"operation"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid verify payload"), nil
		}
		claims, err := p.VerifyAudioTicket(in.Ticket, in.MeetingID, in.SpaceSlug, in.Operation)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("ticket valid", claims)

	default:
		return suitekit.ToolErr(fmt.Sprintf("unknown tool %q", inv.ToolName)), nil
	}
}

// Search implements the SearchProvider handler for meetings.
func (p *Plugin) Search(ctx context.Context, _ extsdk.Principal, q extsdk.SearchQuery) (*extsdk.SearchResponse, error) {
	mts, err := p.store.SearchMeetings(ctx, q.Query, q.SpaceSlugs, q.Limit)
	if err != nil {
		return nil, err
	}
	hits := make([]extsdk.SearchHit, 0, len(mts))
	for _, mt := range mts {
		snippet := mt.EnhancedMD
		if snippet == "" {
			snippet = mt.UserNotesMD
		}
		if snippet == "" {
			snippet = mt.TranscriptMD
		}
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		hits = append(hits, extsdk.SearchHit{
			URI:       MeetingURI(mt.SpaceSlug, mt.ID),
			Title:     mt.Title,
			Snippet:   snippet,
			Kind:      "meeting",
			Provider:  DefaultSlug,
			SpaceSlug: mt.SpaceSlug,
			Score:     1.0,
			UpdatedAt: mt.UpdatedAt,
			Metadata: map[string]any{
				"status":       mt.Status,
				"action_count": len(mt.ActionItems),
			},
		})
	}
	return &extsdk.SearchResponse{Hits: hits, TotalHint: len(hits)}, nil
}

// ResolveResource resolves fdb://<space>/workspace-meetings/meeting/<id> URIs.
func (p *Plugin) ResolveResource(ctx context.Context, _ extsdk.Principal, rawURI string) (*extsdk.ResolvedResource, error) {
	parsed, err := extsdk.ParseURI(rawURI)
	if err != nil {
		return nil, err
	}
	if parsed.Provider != DefaultSlug || parsed.Kind != "meeting" {
		return nil, fmt.Errorf("unsupported workspace-meetings URI %q", rawURI)
	}
	mt, err := p.store.GetMeeting(ctx, parsed.ResourceID)
	if err != nil {
		return nil, err
	}
	if parsed.Space != "" && mt.SpaceSlug != "" && parsed.Space != mt.SpaceSlug {
		return nil, ErrNotFound
	}
	summary := mt.EnhancedMD
	if summary == "" {
		summary = mt.UserNotesMD
	}
	return &extsdk.ResolvedResource{
		URI:       MeetingURI(mt.SpaceSlug, mt.ID),
		Title:     mt.Title,
		Kind:      "meeting",
		Provider:  DefaultSlug,
		SpaceSlug: mt.SpaceSlug,
		MimeType:  "text/markdown",
		Summary:   summary,
		UpdatedAt: mt.UpdatedAt,
		Metadata: map[string]any{
			"status":       mt.Status,
			"source":       mt.Source,
			"action_count": len(mt.ActionItems),
			"duration_sec": mt.DurationSec,
		},
	}, nil
}

// HandleEvent reacts to space.deleted CloudEvents for asynchronous cleanup.
func (p *Plugin) HandleEvent(ctx context.Context, evt *extsdk.DomainEvent) error {
	if evt == nil {
		return nil
	}
	if evt.Type == extsdk.EventSpaceDeleted {
		spaceID, spaceSlug := suitekit.ExtractSpaceKeysFromEvent(evt)
		if spaceID != "" || spaceSlug != "" {
			_, err := p.store.DeleteBySpace(ctx, spaceID, spaceSlug)
			return err
		}
	}
	return nil
}

// HandleHTTP serves ext/wire v2 http.invoke routes for workspace-meetings,
// including read-only embedded Tone UI v1.3 assets under /apps/<slug>/*.
func (p *Plugin) HandleHTTP(ctx context.Context, req wireclient.HTTPInvokeParams) (wireclient.HTTPInvokeResult, error) {
	if res, ok := suitekit.ServeStaticAsset(p.cfg.Slug, embeddedUIAssets, req); ok {
		return res, nil
	}
	segs := suitekit.PathSegments(req.Path)
	method := strings.ToUpper(strings.TrimSpace(req.Method))

	if len(segs) == 1 && segs[0] == "meetings" {
		switch method {
		case http.MethodGet:
			mts, err := p.store.ListMeetings(ctx, suitekit.ParseQueryParam(req.Query, "space_slug"), 100)
			if err != nil {
				return suitekit.HTTPError(http.StatusInternalServerError, "store_error", err.Error()), nil
			}
			return wireclient.JSONResponse(http.StatusOK, map[string]any{"meetings": mts}), nil
		case http.MethodPost:
			var mt Meeting
			if err := json.Unmarshal(req.Body, &mt); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
			}
			if mt.OrgID == "" {
				mt.OrgID = req.Principal.OrgID
			}
			if mt.CreatedBy == "" {
				mt.CreatedBy = req.Principal.UserID
			}
			created, err := p.store.CreateMeeting(ctx, mt)
			if err != nil {
				return mapMeetingErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusCreated, created), nil
		}
	}

	if len(segs) == 2 && segs[0] == "meetings" && method == http.MethodGet {
		mt, err := p.store.GetMeeting(ctx, segs[1])
		if err != nil {
			return mapMeetingErr(err), nil
		}
		return wireclient.JSONResponse(http.StatusOK, mt), nil
	}

	if len(segs) == 3 && segs[0] == "meetings" && segs[2] == "notes" && (method == http.MethodPatch || method == http.MethodPut) {
		var in struct {
			TranscriptMD string `json:"transcript_md"`
			UserNotesMD  string `json:"user_notes_md"`
			EnhancedMD   string `json:"enhanced_md"`
		}
		if err := json.Unmarshal(req.Body, &in); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
		}
		mt, err := p.store.UpdateNotes(ctx, segs[1], in.TranscriptMD, in.UserNotesMD, in.EnhancedMD)
		if err != nil {
			return mapMeetingErr(err), nil
		}
		return wireclient.JSONResponse(http.StatusOK, mt), nil
	}

	if len(segs) == 3 && segs[0] == "meetings" && segs[2] == "action-items" && (method == http.MethodPut || method == http.MethodPost) {
		var in struct {
			ActionItems []ActionItem `json:"action_items"`
		}
		if err := json.Unmarshal(req.Body, &in); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
		}
		mt, err := p.store.UpsertActionItems(ctx, segs[1], in.ActionItems)
		if err != nil {
			return mapMeetingErr(err), nil
		}
		return wireclient.JSONResponse(http.StatusOK, mt), nil
	}

	if len(segs) == 4 && segs[0] == "meetings" && segs[2] == "audio" && segs[3] == "ticket" && method == http.MethodPost {
		var in struct {
			Operation string `json:"operation"`
			MimeType  string `json:"mime_type"`
		}
		if err := json.Unmarshal(req.Body, &in); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
		}
		issued, err := p.IssueAudioTicket(ctx, req.Principal, segs[1], in.Operation, in.MimeType)
		if err != nil {
			return mapMeetingErr(err), nil
		}
		return wireclient.JSONResponse(http.StatusOK, issued), nil
	}

	if len(segs) == 3 && segs[0] == "meetings" && segs[2] == "attachments" {
		switch method {
		case http.MethodGet:
			atts, err := p.store.ListAttachments(ctx, segs[1])
			if err != nil {
				return mapMeetingErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusOK, map[string]any{"attachments": atts}), nil
		case http.MethodPost:
			var att MeetingAttachment
			if err := json.Unmarshal(req.Body, &att); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
			}
			att.MeetingID = segs[1]
			if att.CreatedBy == "" {
				att.CreatedBy = req.Principal.UserID
			}
			created, err := p.store.AddAttachment(ctx, att)
			if err != nil {
				return mapMeetingErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusCreated, created), nil
		}
	}

	if len(segs) == 1 && segs[0] == "rules" {
		switch method {
		case http.MethodGet:
			rules, err := p.store.ListRules(ctx, suitekit.ParseQueryParam(req.Query, "space_slug"))
			if err != nil {
				return suitekit.HTTPError(http.StatusInternalServerError, "store_error", err.Error()), nil
			}
			return wireclient.JSONResponse(http.StatusOK, map[string]any{"rules": rules}), nil
		case http.MethodPost:
			var rule MeetingRule
			if err := json.Unmarshal(req.Body, &rule); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
			}
			created, err := p.store.CreateRule(ctx, rule)
			if err != nil {
				return mapMeetingErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusCreated, created), nil
		}
	}

	return suitekit.HTTPError(http.StatusNotFound, "not_found", fmt.Sprintf("route %s %s not found", method, req.Path)), nil
}

func mapMeetingErr(err error) wireclient.HTTPInvokeResult {
	switch {
	case errors.Is(err, ErrNotFound):
		return suitekit.HTTPError(http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, ErrInvalidInput):
		return suitekit.HTTPError(http.StatusBadRequest, "invalid_input", err.Error())
	case errors.Is(err, ErrTicketInvalid), errors.Is(err, ErrTicketExpired):
		return suitekit.HTTPError(http.StatusUnauthorized, "invalid_ticket", err.Error())
	default:
		return suitekit.HTTPError(http.StatusInternalServerError, "internal_error", err.Error())
	}
}
