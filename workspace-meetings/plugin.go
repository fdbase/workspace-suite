package meetings

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path"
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

//go:embed migrations/0002_meeting_evidence_links.sql
var embeddedMigrationV2SQL string

func combinedMigrationSQL() string {
	return embeddedMigrationSQL + "\n" + embeddedMigrationV2SQL
}

//go:embed ui/*
var embeddedUIAssets embed.FS

const (
	ToolListMeetings      = "meetings.list"
	ToolCreateMeeting     = "meetings.create"
	ToolGetMeeting        = "meetings.get"
	ToolUpdateMeeting     = "meetings.update"
	ToolDeleteMeeting     = "meetings.delete"
	ToolUpdateNotes       = "meetings.update_notes"
	ToolEnhanceMeeting    = "meetings.enhance"
	ToolUpsertActionItems = "meetings.upsert_action_items"
	ToolRenameSpeaker     = "meetings.rename_speaker"
	ToolUpdateSegment     = "meetings.update_segment"
	ToolExportMeeting     = "meetings.export"
	ToolRunRecipe         = "meetings.run_recipe"
	ToolIssueAudioTicket  = "meetings.issue_audio_ticket"
	ToolTranscribeMeeting = "meetings.transcribe"
	ToolPurgeExpiredRaw   = "meetings.purge_expired_raw"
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
	CASBaseURL        string
	HostAPIToken      string
	TicketTTL         time.Duration
	ASRBaseURL        string
	ASRAPIKey         string
	ASRModel          string
	ASRLanguage       string
	LLMBaseURL        string
	LLMAPIKey         string
	LLMModel          string
	Store             Store
	TicketClient      HostScopedTicketClient
	CASClient         *wireclient.CASClient
	PushClient        HostPushClient
	ApprovalClient    HostApprovalClient
	ASRClient         ASRClient
	ASRPluginClient   ASRPluginClient
	Enhancer          Enhancer
	Now               func() time.Time
	Dialer            func(ctx context.Context) (wireclient.Transport, error)
}

// Plugin implements the FDBase workspace-meetings out-of-process sidecar over ext/wire v2.
type Plugin struct {
	cfg            Config
	manifest       *extsdk.ManifestV2
	store          Store
	client         *wireclient.Client
	vfsBaseURL     string
	ticketTTL      time.Duration
	ticketClient   HostScopedTicketClient
	casClient      *wireclient.CASClient
	casExplicit    bool
	pushClient     HostPushClient
	approvalClient HostApprovalClient
	asrClient      ASRClient
	asrPlugin      ASRPluginClient
	asrModel       string
	asrEndpoint    string
	enhancer       Enhancer
	now            func() time.Time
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
	if ttl < MinTicketTTL {
		ttl = MinTicketTTL
	}
	if ttl > MaxTicketTTL {
		ttl = MaxTicketTTL
	}

	hostToken := strings.TrimSpace(cfg.HostAPIToken)
	if hostToken == "" {
		hostToken = strings.TrimSpace(cfg.Token)
	}
	ticketClient := cfg.TicketClient
	if ticketClient == nil {
		ticketClient = &HTTPScopedTicketClient{
			BaseURL: vfsBase,
			Token:   hostToken,
		}
	}
	pushClient := cfg.PushClient
	if pushClient == nil {
		pushClient = &HTTPHostPushClient{
			BaseURL: vfsBase,
			Token:   hostToken,
		}
	}

	asrClient := cfg.ASRClient
	asrModel := strings.TrimSpace(cfg.ASRModel)
	asrEndpoint := ""
	if asrClient == nil && strings.TrimSpace(cfg.ASRBaseURL) != "" {
		asrKey := cfg.ASRAPIKey
		c, err := NewOpenAICompatibleASRClient(ASRConfig{
			BaseURL:  cfg.ASRBaseURL,
			APIKey:   asrKey,
			Model:    cfg.ASRModel,
			Language: cfg.ASRLanguage,
		})
		if err != nil {
			return nil, err
		}
		asrClient = c
		asrModel = c.Model()
		asrEndpoint = c.Endpoint()
	} else if c, ok := asrClient.(*OpenAICompatibleASRClient); ok && c != nil {
		asrModel = c.Model()
		asrEndpoint = c.Endpoint()
	}
	if asrModel == "" && asrClient != nil {
		asrModel = DefaultASRModel
	}

	var (
		casClient   *wireclient.CASClient
		casExplicit bool
	)
	if cfg.CASClient != nil {
		casClient = cfg.CASClient
		casExplicit = true
	} else {
		casBase := strings.TrimSpace(cfg.CASBaseURL)
		if casBase != "" {
			if _, err := suitekit.ValidateHTTPServiceURL(casBase, "cas_base_url"); err != nil {
				return nil, err
			}
			casExplicit = true
		} else {
			casBase = vfsBase
		}
		if c, cErr := wireclient.NewCASClient(wireclient.CASClientConfig{
			BaseURL:  casBase,
			Token:    strings.TrimSpace(cfg.Token),
			MaxBytes: DefaultMaxAudioBytes,
		}); cErr == nil {
			casClient = c
		}
	}

	enhancer := cfg.Enhancer
	var fallbackEnhancer Enhancer
	if enhancer == nil && strings.TrimSpace(cfg.LLMBaseURL) != "" {
		llmKey := cfg.LLMAPIKey
		le, err := NewOpenAICompatibleLLMEnhancer(LLMConfig{
			BaseURL: cfg.LLMBaseURL,
			APIKey:  llmKey,
			Model:   cfg.LLMModel,
		})
		if err != nil {
			return nil, err
		}
		fallbackEnhancer = le
	}

	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	suitekit.NormalizePluginTransport(&cfg.Transport, &cfg.Endpoint, &cfg.SocketPath, m.Runtime.Transport)
	mCopy := suitekit.ApplyRuntimeOverrides(m, cfg.Slug, cfg.Version, cfg.Transport, cfg.Endpoint)
	p := &Plugin{
		cfg:            cfg,
		manifest:       mCopy,
		store:          cfg.Store,
		vfsBaseURL:     vfsBase,
		ticketTTL:      ttl,
		ticketClient:   ticketClient,
		casClient:      casClient,
		casExplicit:    casExplicit,
		pushClient:     pushClient,
		approvalClient: cfg.ApprovalClient,
		asrClient:      asrClient,
		asrPlugin:      cfg.ASRPluginClient,
		asrModel:       asrModel,
		asrEndpoint:    asrEndpoint,
		enhancer:       enhancer,
		now:            nowFn,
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
		SearchProvider:    "ext:" + cfg.Slug,
		ResourceProviders: []string{"ext:" + cfg.Slug},
		Reconnect:         true,
		Dialer:            cfg.Dialer,
		OnDisconnect: func(err error) {
			if err != nil {
				slog.Warn("workspace-meetings ext/wire v2 disconnected; retrying", "slug", cfg.Slug, "error", suitekit.ScrubSecrets(err.Error(), cfg.Token))
			}
		},
	})

	p.client.HandleHealth(p.Health).
		HandleTools(p.ToolSpecs(), p.ExecuteTool).
		HandleSearch("ext:"+cfg.Slug, p.Search).
		HandleResource([]string{"ext:" + cfg.Slug}, p.ResolveResource).
		HandleEvent(p.HandleEvent).
		HandleHTTP(p.HandleHTTP)

	if p.enhancer == nil {
		p.enhancer = NewWireLLMEnhancer(p.client, cfg.Token, cfg.LLMModel, fallbackEnhancer)
	}

	return p, nil
}

// Manifest returns the validated ManifestV2.
func (p *Plugin) Manifest() *extsdk.ManifestV2 { return p.manifest }

// Store returns the backing store.
func (p *Plugin) Store() Store { return p.store }

// Client returns the wireclient.Client.
func (p *Plugin) Client() *wireclient.Client { return p.client }

// CASClient returns the origin-pinned L2-CAS-01 client.
func (p *Plugin) CASClient() *wireclient.CASClient { return p.casClient }

func (p *Plugin) isWireHostAttached() bool {
	if p == nil || p.client == nil {
		return false
	}
	select {
	case <-p.client.Ready():
		return true
	default:
		return false
	}
}

func (p *Plugin) casActive() bool {
	return p != nil && p.casClient != nil && (p.casExplicit || p.isWireHostAttached())
}

// CASMediaRef describes a meeting media blob stored in L2-CAS-01 via wireclient.CASClient.
type CASMediaRef struct {
	MeetingID    string `json:"meeting_id"`
	OrgID        string `json:"org_id"`
	SHA256       string `json:"sha256"`
	SizeBytes    int64  `json:"size_bytes"`
	MimeType     string `json:"mime_type"`
	Filename     string `json:"filename"`
	Deduplicated bool   `json:"deduplicated"`
	CASURI       string `json:"cas_uri"`
}

func (p *Plugin) putCASObject(ctx context.Context, orgID, mimeType string, data []byte) (sumHex string, dedup bool, err error) {
	if p.casClient == nil {
		return "", false, fmt.Errorf("%w: CAS client is not configured", ErrHostTicketUnavailable)
	}
	sum := sha256.Sum256(data)
	sumHex = hex.EncodeToString(sum[:])
	if st, hErr := p.casClient.Head(ctx, orgID, sumHex); hErr == nil && st.Exists {
		return sumHex, true, nil
	}
	if _, err := p.casClient.Put(ctx, orgID, sumHex, mimeType, bytes.NewReader(data)); err != nil {
		return "", false, fmt.Errorf("%w: CAS upload failed: %v", ErrHostTicketUnavailable, err)
	}
	return sumHex, false, nil
}

func (p *Plugin) getCASObject(ctx context.Context, orgID, sha256Hex string, maxBytes int64) ([]byte, string, error) {
	if p.casClient == nil {
		return nil, "", fmt.Errorf("%w: CAS client is not configured", ErrHostTicketUnavailable)
	}
	cleanHash, err := normalizeSHA256Hex(sha256Hex)
	if err != nil {
		return nil, "", err
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxAudioBytes
	}
	rc, ct, err := p.casClient.Get(ctx, orgID, cleanHash)
	if err != nil {
		return nil, "", fmt.Errorf("%w: CAS download failed: %v", ErrHostTicketUnavailable, err)
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, maxBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("read CAS stream: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, "", fmt.Errorf("%w: CAS payload exceeds maximum size %d bytes", ErrInvalidInput, maxBytes)
	}
	return data, strings.TrimSpace(ct), nil
}

// UploadMeetingMediaCAS streams meeting media bytes into host L2-CAS-01 via wireclient.CASClient,
// deduplicating by SHA-256 and attaching `cas:<sha256>` to the meeting record.
func (p *Plugin) UploadMeetingMediaCAS(ctx context.Context, principal extsdk.Principal, meetingID, filename, mimeType string, data []byte) (*CASMediaRef, error) {
	mt, err := p.loadAuthorizedMeeting(ctx, principal, meetingID, accessWrite)
	if err != nil {
		return nil, err
	}
	if mt.RawPurgedAt != nil {
		return nil, ErrRawPurged
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("%w: media payload is empty", ErrInvalidInput)
	}
	if int64(len(data)) > DefaultMaxAudioBytes {
		return nil, fmt.Errorf("%w: media payload exceeds limit %d bytes", ErrInvalidInput, DefaultMaxAudioBytes)
	}
	cleanName := sanitizeAudioFilename(firstNonEmpty(filename, mt.AudioFilename, "audio.wav"))
	effMime := firstNonEmpty(strings.TrimSpace(mimeType), mt.AudioMimeType, "audio/wav")
	orgID := firstNonEmpty(mt.OrgID, principal.OrgID)

	sumHex, dedup, err := p.putCASObject(ctx, orgID, effMime, data)
	if err != nil {
		return nil, err
	}
	durSec := mt.DurationSec
	if wavDur := ProbeWAVDurationMS(data); wavDur > 0 {
		durSec = int((wavDur + 500) / 1000)
	}
	if _, err := p.store.AttachAudio(ctx, mt.ID, "cas:"+sumHex, cleanName, effMime, int64(len(data)), durSec, StatusUploaded, "Audio stored in CAS"); err != nil {
		return nil, err
	}
	return &CASMediaRef{
		MeetingID:    mt.ID,
		OrgID:        orgID,
		SHA256:       sumHex,
		SizeBytes:    int64(len(data)),
		MimeType:     effMime,
		Filename:     cleanName,
		Deduplicated: dedup,
		CASURI:       "cas://" + orgID + "/" + sumHex,
	}, nil
}

func (p *Plugin) meetingOwnsCASDigest(ctx context.Context, mt *Meeting, cleanHash string) (bool, error) {
	if mt == nil || cleanHash == "" {
		return false, nil
	}
	wantID := "cas:" + cleanHash
	if strings.EqualFold(strings.TrimSpace(mt.AudioFileID), wantID) {
		return true, nil
	}
	for _, att := range mt.Attachments {
		if strings.EqualFold(strings.TrimSpace(att.FileID), wantID) {
			return true, nil
		}
	}
	atts, err := p.store.ListAttachments(ctx, mt.ID)
	if err != nil {
		return false, err
	}
	for _, att := range atts {
		if strings.EqualFold(strings.TrimSpace(att.FileID), wantID) {
			return true, nil
		}
	}
	return false, nil
}

func (p *Plugin) verifyMeetingCASDigest(ctx context.Context, mt *Meeting, rawSHA256 string) (string, error) {
	cleanHash, err := normalizeSHA256Hex(rawSHA256)
	if err != nil {
		return "", err
	}
	owned, err := p.meetingOwnsCASDigest(ctx, mt, cleanHash)
	if err != nil {
		return "", err
	}
	if !owned {
		return "", fmt.Errorf("%w: CAS digest is not bound to meeting %s", ErrForbidden, mt.ID)
	}
	return cleanHash, nil
}

// ReadMeetingMediaCAS streams a meeting's media bytes back from host L2-CAS-01 via wireclient.CASClient.
func (p *Plugin) ReadMeetingMediaCAS(ctx context.Context, principal extsdk.Principal, meetingID, sha256Hex string, maxBytes int64) ([]byte, string, error) {
	mt, err := p.loadAuthorizedMeeting(ctx, principal, meetingID, accessRead)
	if err != nil {
		return nil, "", err
	}
	if mt.RawPurgedAt != nil {
		return nil, "", ErrRawPurged
	}
	targetHash := strings.TrimSpace(sha256Hex)
	if targetHash == "" && strings.HasPrefix(mt.AudioFileID, "cas:") {
		targetHash = strings.TrimPrefix(mt.AudioFileID, "cas:")
	}
	if targetHash == "" {
		return nil, "", fmt.Errorf("%w: meeting has no CAS media digest", ErrNotFound)
	}
	cleanHash, err := p.verifyMeetingCASDigest(ctx, mt, targetHash)
	if err != nil {
		return nil, "", err
	}
	return p.getCASObject(ctx, firstNonEmpty(mt.OrgID, principal.OrgID), cleanHash, maxBytes)
}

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
		Details: map[string]string{
			"schema":         SchemaName,
			"version":        p.cfg.Version,
			"asr_configured": strconv.FormatBool(p.asrClient != nil),
			"llm_configured": strconv.FormatBool(p.enhancer != nil),
		},
	}
}

// MeetingURI builds the canonical fdb://<space>/workspace-meetings/meeting/<id> URI.
func MeetingURI(spaceSlug, meetingID string) string {
	if strings.TrimSpace(spaceSlug) == "" {
		spaceSlug = "default"
	}
	return fmt.Sprintf("fdb://%s/%s/meeting/%s", spaceSlug, DefaultSlug, meetingID)
}

// MeetingURIWithAnchor builds a canonical meeting URI with optional millisecond or HH:MM:SS anchor.
func MeetingURIWithAnchor(spaceSlug, meetingID string, startMS int64, timestamp string) string {
	base := MeetingURI(spaceSlug, meetingID)
	if startMS > 0 {
		return fmt.Sprintf("%s#t=%d", base, startMS)
	}
	if ts := strings.TrimSpace(timestamp); ts != "" {
		return base + "#t=" + ts
	}
	return base
}

// ASRStatusInfo returns safe ASR backend readiness information without exposing secrets.
func (p *Plugin) ASRStatusInfo() ASRStatus {
	if p.asrClient == nil {
		return ASRStatus{
			Configured: false,
			Hint:       "Configure MEETINGS_ASR_BASE_URL (OpenAI Whisper-compatible /v1/audio/transcriptions) to enable speech-to-text.",
		}
	}
	return ASRStatus{
		Configured: true,
		Model:      p.asrModel,
		Endpoint:   p.asrEndpoint,
	}
}

// IssueAudioTicket delegates strictly to host DECISIONS #26 POST /api/v1/spaces/{slug}/files/scoped-ticket
// and returns canonical /api/v1/ext/vfs-stream/{ticket} references without local HMAC minting.
func (p *Plugin) IssueAudioTicket(ctx context.Context, principal extsdk.Principal, meetingID, op, relPath, mimeType string, authHeaders map[string]string) (*IssuedAudioTicket, error) {
	op = strings.ToLower(strings.TrimSpace(op))
	var mode string
	var requiredAccess accessLevel
	switch op {
	case AudioOpUpload, "write":
		op = AudioOpUpload
		mode = "write"
		requiredAccess = accessWrite
	case AudioOpDownload, "read":
		op = AudioOpDownload
		mode = "read"
		requiredAccess = accessRead
	default:
		return nil, fmt.Errorf("%w: operation must be %q or %q", ErrInvalidInput, AudioOpUpload, AudioOpDownload)
	}

	mt, err := p.loadAuthorizedMeeting(ctx, principal, meetingID, requiredAccess)
	if err != nil {
		return nil, err
	}
	if op == AudioOpDownload && mt.RawPurgedAt != nil {
		return nil, ErrRawPurged
	}

	spaceSlug := strings.TrimSpace(mt.SpaceSlug)
	if spaceSlug == "" {
		spaceSlug = strings.TrimSpace(principal.SpaceSlug)
	}
	if spaceSlug == "" {
		return nil, fmt.Errorf("%w: meeting space_slug is required for host scoped-ticket", ErrInvalidInput)
	}

	resolvedRelPath := strings.TrimSpace(relPath)
	if resolvedRelPath == "" {
		filename := sanitizeAudioFilename(mt.AudioFilename)
		resolvedRelPath = fmt.Sprintf("meetings/%s/%s", mt.ID, filename)
	}
	resolvedRelPath, err = sanitizeRelPath(resolvedRelPath)
	if err != nil {
		return nil, err
	}

	hostResp, err := p.ticketClient.IssueScopedTicket(ctx, ScopedTicketRequest{
		SpaceSlug:   spaceSlug,
		RelPath:     resolvedRelPath,
		PluginID:    p.cfg.Slug,
		Mode:        mode,
		TTLSeconds:  int(p.ticketTTL.Seconds()),
		AuthHeaders: authHeaders,
	})
	if err != nil {
		return nil, err
	}

	effMime := strings.TrimSpace(hostResp.MimeType)
	if effMime == "" {
		effMime = firstNonEmpty(mimeType, mt.AudioMimeType, "audio/mpeg")
	}
	effSize := hostResp.SizeBytes
	if effSize <= 0 {
		effSize = mt.AudioSizeBytes
	}

	return &IssuedAudioTicket{
		Contract:         ScopedTicketContract,
		MeetingID:        mt.ID,
		Operation:        op,
		Ticket:           hostResp.Ticket,
		Mode:             hostResp.Mode,
		SpaceSlug:        firstNonEmpty(hostResp.SpaceSlug, spaceSlug),
		RelPath:          firstNonEmpty(hostResp.RelPath, resolvedRelPath),
		PluginID:         firstNonEmpty(hostResp.PluginID, p.cfg.Slug),
		SHA256:           hostResp.SHA256,
		SizeBytes:        effSize,
		MimeType:         effMime,
		StreamURL:        hostResp.StreamURL,
		PreviewStreamURL: hostResp.PreviewStreamURL,
		PreviewUploadURL: hostResp.PreviewUploadURL,
		ExpiresAt:        hostResp.ExpiresAt,
		Attachment: wireclient.AttachmentRef{
			URI:       MeetingURI(spaceSlug, mt.ID),
			StreamURL: hostResp.StreamURL,
			MimeType:  effMime,
			SizeBytes: effSize,
			SHA256:    hostResp.SHA256,
			ExpiresAt: hostResp.ExpiresAt,
		},
	}, nil
}

func sanitizeAudioFilename(name string) string {
	base := strings.TrimSpace(path.Base(strings.ReplaceAll(name, "\\", "/")))
	if base == "" || base == "." || base == "/" || strings.Contains(base, "..") {
		return "audio.webm"
	}
	return base
}

func headerGetFold(headers map[string]string, key string) string {
	for k, v := range headers {
		if strings.EqualFold(strings.TrimSpace(k), key) {
			return v
		}
	}
	return ""
}

func (p *Plugin) loadAuthorizedMeeting(ctx context.Context, principal extsdk.Principal, meetingID string, level accessLevel) (*Meeting, error) {
	if err := requireAuthenticated(principal); err != nil {
		return nil, err
	}
	mt, err := p.store.GetMeeting(ctx, strings.TrimSpace(meetingID))
	if err != nil {
		return nil, err
	}
	if err := authorizeAccess(principal, mt.OrgID, mt.SpaceID, mt.SpaceSlug, level); err != nil {
		return nil, err
	}
	return mt, nil
}

func (p *Plugin) loadAuthorizedRule(ctx context.Context, principal extsdk.Principal, ruleID string, level accessLevel) (*MeetingRule, error) {
	if err := requireAuthenticated(principal); err != nil {
		return nil, err
	}
	r, err := p.store.GetRule(ctx, strings.TrimSpace(ruleID))
	if err != nil {
		return nil, err
	}
	if err := authorizeAccess(principal, r.OrgID, r.SpaceID, r.SpaceSlug, level); err != nil {
		return nil, err
	}
	return r, nil
}

// EnhanceMeeting runs LLM (when configured) + deterministic dual-ink enhancement on a meeting,
// never overwriting user_notes_md and preserving action item done statuses and push targets.
func (p *Plugin) EnhanceMeeting(ctx context.Context, principal extsdk.Principal, meetingID string, opts EnhanceOptions) (*Meeting, error) {
	mt, err := p.loadAuthorizedMeeting(ctx, principal, meetingID, accessWrite)
	if err != nil {
		return nil, err
	}

	ruleID := strings.TrimSpace(firstNonEmpty(opts.RuleID, opts.TemplateID))
	templateKey := strings.ToLower(strings.TrimSpace(opts.TemplateKey))
	if ruleID != "" && templateKey == "" && IsValidTemplateKey(ruleID) {
		templateKey = strings.ToLower(ruleID)
		ruleID = ""
	}
	if templateKey == "" {
		templateKey = strings.ToLower(strings.TrimSpace(mt.TemplateKey))
	}
	if templateKey == "" {
		templateKey = TemplateGeneral
	}
	builtinTpl, ok := LookupBuiltinTemplate(templateKey)
	if !ok {
		return nil, fmt.Errorf("%w: unsupported template_key %q", ErrInvalidInput, templateKey)
	}

	var tpl *MeetingRule
	if ruleID != "" {
		r, err := p.loadAuthorizedRule(ctx, principal, ruleID, accessRead)
		if err != nil {
			return nil, err
		}
		if r.Kind != RuleKindTemplate {
			return nil, fmt.Errorf("%w: rule %q has kind %q, expected %q", ErrInvalidInput, ruleID, r.Kind, RuleKindTemplate)
		}
		tpl = r
	}

	includeAtts := true
	if opts.IncludeAttachments != nil {
		includeAtts = *opts.IncludeAttachments
	}
	var atts []MeetingAttachment
	if includeAtts {
		atts = mt.Attachments
	}

	req := EnhanceRequest{
		Meeting:            *mt,
		Template:           tpl,
		BuiltinTemplate:    builtinTpl,
		TemplateKey:        templateKey,
		Attachments:        atts,
		IncludeAttachments: includeAtts,
	}
	baseline := deterministicEnhanceReq(req)
	var out *EnhanceOutput
	if p.enhancer != nil {
		if llmOut, llmErr := p.enhancer.Enhance(ctx, req); llmErr == nil && llmOut != nil && strings.TrimSpace(llmOut.EnhancedMD) != "" {
			out = mergeEnhanceWithBaseline(*mt, tpl, builtinTpl, llmOut, baseline)
		}
	}
	if out == nil {
		out = baseline
	}

	// Preserve existing completed statuses & pushed_targets on matching action items.
	if len(mt.ActionItems) > 0 && len(out.ActionItems) > 0 {
		prevByID := make(map[string]ActionItem, len(mt.ActionItems))
		prevByTitle := make(map[string]ActionItem, len(mt.ActionItems))
		for _, prev := range mt.ActionItems {
			if prev.ID != "" {
				prevByID[prev.ID] = prev
			}
			prevByTitle[strings.ToLower(strings.TrimSpace(prev.Title))] = prev
		}
		for i := range out.ActionItems {
			prev, found := prevByID[out.ActionItems[i].ID]
			if !found {
				prev, found = prevByTitle[strings.ToLower(strings.TrimSpace(out.ActionItems[i].Title))]
			}
			if found {
				if prev.Done || strings.EqualFold(prev.Status, "done") {
					out.ActionItems[i].Status = "done"
					out.ActionItems[i].Done = true
				}
				if len(prev.PushedTargets) > 0 && len(out.ActionItems[i].PushedTargets) == 0 {
					out.ActionItems[i].PushedTargets = prev.PushedTargets
				}
			}
		}
	}
	out.Summary = normalizeSummaryData(out.Summary)
	out.Summary.TemplateKey = templateKey
	out.TemplateKey = templateKey

	return p.store.ApplyEnhancement(ctx, mt.ID, out)
}

// RenameSpeaker renames a speaker across all or specified segments within a single meeting.
func (p *Plugin) RenameSpeaker(ctx context.Context, principal extsdk.Principal, meetingID string, in RenameSpeakerInput) (*Meeting, error) {
	from := strings.TrimSpace(in.From)
	to := strings.TrimSpace(in.To)
	if from == "" || to == "" {
		return nil, fmt.Errorf("%w: both 'from' and 'to' speaker names are required", ErrInvalidInput)
	}
	mt, err := p.loadAuthorizedMeeting(ctx, principal, meetingID, accessWrite)
	if err != nil {
		return nil, err
	}

	segFilter := make(map[string]struct{}, len(in.SegmentIDs))
	for _, sid := range in.SegmentIDs {
		if t := strings.TrimSpace(sid); t != "" {
			segFilter[t] = struct{}{}
		}
	}

	segs := effectiveSegments(*mt)
	matched := 0
	for i := range segs {
		if len(segFilter) > 0 {
			if _, ok := segFilter[segs[i].ID]; !ok {
				continue
			}
		}
		curName := strings.TrimSpace(firstNonEmpty(segs[i].SpeakerName, segs[i].Speaker))
		if strings.EqualFold(curName, from) || strings.EqualFold(segs[i].SpeakerID, from) {
			segs[i].SpeakerName = to
			segs[i].Speaker = to
			matched++
		}
	}
	if matched == 0 {
		return nil, fmt.Errorf("%w: speaker %q not found in meeting", ErrNotFound, from)
	}

	actions := append([]ActionItem(nil), mt.ActionItems...)
	if len(segFilter) == 0 {
		for i := range actions {
			if strings.EqualFold(strings.TrimSpace(actions[i].Owner), from) {
				actions[i].Owner = to
			}
		}
	}

	segs = normalizeSegments(segs)
	md := renderSegmentsMarkdown(segs)
	summary := mt.SummaryJSON
	summary.Speakers = collectSpeakers(segs)
	keywords := extractKeywordsFromSegments(segs, 12)
	return p.store.UpdateSegmentsAndActions(ctx, mt.ID, md, segs, summary, keywords, actions)
}

// UpdateSegment refines a single transcript segment's text, speaker, or bookmark metadata.
func (p *Plugin) UpdateSegment(ctx context.Context, principal extsdk.Principal, meetingID, segID string, in UpdateSegmentInput) (*Meeting, error) {
	segID = strings.TrimSpace(segID)
	if segID == "" {
		return nil, fmt.Errorf("%w: segment id is required", ErrInvalidInput)
	}
	mt, err := p.loadAuthorizedMeeting(ctx, principal, meetingID, accessWrite)
	if err != nil {
		return nil, err
	}

	segs := effectiveSegments(*mt)
	found := -1
	for i := range segs {
		if segs[i].ID == segID {
			found = i
			break
		}
	}
	if found < 0 {
		return nil, fmt.Errorf("%w: segment %q", ErrNotFound, segID)
	}

	if in.Text != nil {
		txt := strings.TrimSpace(*in.Text)
		if txt == "" {
			return nil, fmt.Errorf("%w: segment text cannot be empty", ErrInvalidInput)
		}
		segs[found].Text = txt
		segs[found].Edited = true
	}
	if in.SpeakerName != nil {
		spk := strings.TrimSpace(*in.SpeakerName)
		segs[found].SpeakerName = spk
		segs[found].Speaker = spk
		segs[found].Edited = true
	}
	if in.Bookmarked != nil {
		segs[found].Bookmarked = *in.Bookmarked
	}
	if in.BookmarkNote != nil {
		segs[found].BookmarkNote = strings.TrimSpace(*in.BookmarkNote)
		if segs[found].BookmarkNote != "" {
			segs[found].Bookmarked = true
		}
	}

	segs = normalizeSegments(segs)
	md := renderSegmentsMarkdown(segs)
	summary := mt.SummaryJSON
	summary.Speakers = collectSpeakers(segs)
	keywords := extractKeywordsFromSegments(segs, 12)
	return p.store.UpdateSegmentsAndActions(ctx, mt.ID, md, segs, summary, keywords, mt.ActionItems)
}

// TranscribeMeetingInput drives the ASR transcription state machine on an existing meeting.
type TranscribeMeetingInput struct {
	StreamURL   string   `json:"stream_url,omitempty"`
	RelPath     string   `json:"rel_path,omitempty"`
	CASSHA256   string   `json:"cas_sha256,omitempty"`
	Filename    string   `json:"filename,omitempty"`
	MimeType    string   `json:"mime_type,omitempty"`
	AudioBase64 string   `json:"audio_base64,omitempty"`
	Language    string   `json:"language,omitempty"`
	Prompt      string   `json:"prompt,omitempty"`
	Hotwords    []string `json:"hotwords,omitempty"`
	TemplateKey string   `json:"template_key,omitempty"`
	AutoEnhance bool     `json:"auto_enhance,omitempty"`
	ConsentAck  bool     `json:"consent_ack,omitempty"`
}

// TranscribeMeeting runs the full ASR state machine (uploaded -> transcribing -> analyzing -> ready | audio_only | failed)
// sourcing audio out-of-band from DECISIONS #26 host vfs-stream (or direct audio bytes for small clips).
func (p *Plugin) TranscribeMeeting(ctx context.Context, principal extsdk.Principal, meetingID string, in TranscribeMeetingInput, authHeaders map[string]string) (*Meeting, error) {
	mt, err := p.loadAuthorizedMeeting(ctx, principal, meetingID, accessWrite)
	if err != nil {
		return nil, err
	}
	if mt.RawPurgedAt != nil {
		return nil, ErrRawPurged
	}
	if mt.ConsentAckAt == nil && !in.ConsentAck && mt.ConsentMode != ConsentNone {
		return nil, ErrConsentRequired
	}

	var audioBytes []byte
	mimeType := firstNonEmpty(in.MimeType, mt.AudioMimeType, "audio/wav")
	filename := firstNonEmpty(in.Filename, mt.AudioFilename, "audio.wav")

	// Prefer connected fdbase.asr/v1 plugin (e.g. ext-local-asr) over wire v2 when stream URL / rel_path is supplied.
	if p.asrPlugin != nil {
		if pluginSlug, ok := p.asrPlugin.Available(ctx); ok {
			ticketStreamURL := strings.TrimSpace(in.StreamURL)
			if ticketStreamURL == "" && strings.TrimSpace(in.RelPath) != "" {
				if issued, tErr := p.IssueAudioTicket(ctx, principal, mt.ID, AudioOpDownload, in.RelPath, mimeType, authHeaders); tErr == nil && issued != nil {
					ticketStreamURL = issued.StreamURL
					if filename == "audio.wav" {
						filename = path.Base(in.RelPath)
					}
				}
			}
			if ticketStreamURL != "" {
				if _, err := p.store.UpdateTranscriptionState(ctx, mt.ID, StatusTranscribing, 45, "Transcribing via "+pluginSlug, ""); err != nil {
					return nil, err
				}
				asrCtx, _ := p.BuildASRContextForMeeting(ctx, principal, mt.OrgID, mt.SpaceID, mt.SpaceSlug, in.Hotwords, true)
				plugReq := ASRPluginTranscribeRequest{
					AudioTicketURL: ticketStreamURL,
					Filename:       filename,
					MimeType:       mimeType,
					Language:       in.Language,
					ChannelLayout:  DefaultChannelLayout,
				}
				if mt.Source == SourceDesktopDualTrack {
					plugReq.ChannelLayout = ChannelLayoutDualTrack
				}
				if asrCtx != nil {
					plugReq.Hotwords = asrCtx.Hotwords
					plugReq.Voiceprints = asrCtx.Voiceprints
					plugReq.VoiceprintCandidates = asrCtx.Voiceprints
					plugReq.Corrections = asrCtx.Corrections
					plugReq.CorrectionRules = asrCtx.Corrections
					plugReq.ChineseEntities = asrCtx.ChineseEntities
				}
				plugRes, pErr := p.asrPlugin.Transcribe(ctx, plugReq)
				if pErr == nil && plugRes != nil && len(plugRes.Segments) > 0 {
					if _, err := p.store.UpdateTranscriptionState(ctx, mt.ID, StatusAnalyzing, 80, "Building chapters and keywords", ""); err != nil {
						return nil, err
					}
					segs := pluginSegmentsToTranscriptSegments(plugRes.Segments)
					parsed := buildParsedTranscript(FormatJSON, segs)
					finalDur := int(plugRes.DurationSec + 0.5)
					if finalDur <= 0 {
						finalDur = parsed.DurationSec
					}
					tk := strings.ToLower(strings.TrimSpace(in.TemplateKey))
					if tk == "" {
						tk = mt.TemplateKey
					}
					if !IsValidTemplateKey(tk) {
						tk = TemplateGeneral
					}
					chapters := buildDeterministicChapters(parsed.Segments, mt.Title, isChineseText(mt.Title+" "+parsed.Markdown))
					keywords := extractKeywordsFromSegments(parsed.Segments, 12)
					summary := mt.SummaryJSON
					summary.Speakers = parsed.Speakers
					summary.TemplateKey = tk
					summary = normalizeSummaryData(summary)
					rawSegs := plugRes.RawSegments
					if len(rawSegs) == 0 {
						rawSegs = plugRes.Segments
					}
					updated, err := p.store.ApplyPluginTranscription(ctx, mt.ID, parsed.Markdown, parsed.Segments, rawSegs, plugRes.SpeakerCentroids, plugRes.SpeakerMatches, chapters, keywords, summary, finalDur, pluginSlug, tk, "Transcription complete")
					if err != nil {
						return nil, err
					}
					if in.AutoEnhance {
						if enhanced, eErr := p.EnhanceMeeting(ctx, principal, updated.ID, EnhanceOptions{TemplateKey: tk}); eErr == nil && enhanced != nil {
							return enhanced, nil
						}
					}
					return updated, nil
				}
			}
		}
	}

	audioFileID := mt.AudioFileID
	switch {
	case strings.TrimSpace(in.CASSHA256) != "":
		cleanHash, vErr := p.verifyMeetingCASDigest(ctx, mt, in.CASSHA256)
		if vErr != nil {
			return nil, vErr
		}
		raw, ct, cErr := p.getCASObject(ctx, mt.OrgID, cleanHash, DefaultMaxAudioBytes)
		if cErr != nil {
			_, _ = p.store.UpdateTranscriptionState(ctx, mt.ID, StatusFailed, 0, "failed to download audio from CAS", cErr.Error())
			return nil, cErr
		}
		audioBytes = raw
		if ct != "" {
			mimeType = ct
		}
		audioFileID = "cas:" + cleanHash
	case strings.TrimSpace(in.StreamURL) != "":
		raw, ct, dErr := p.ticketClient.DownloadVFSStream(ctx, in.StreamURL, DefaultMaxAudioBytes)
		if dErr != nil {
			_, _ = p.store.UpdateTranscriptionState(ctx, mt.ID, StatusFailed, 0, "failed to download audio stream", dErr.Error())
			return nil, dErr
		}
		audioBytes = raw
		if ct != "" {
			mimeType = ct
		}
	case strings.TrimSpace(in.RelPath) != "":
		issued, tErr := p.IssueAudioTicket(ctx, principal, mt.ID, AudioOpDownload, in.RelPath, mimeType, authHeaders)
		if tErr != nil {
			return nil, tErr
		}
		raw, ct, dErr := p.ticketClient.DownloadVFSStream(ctx, issued.StreamURL, DefaultMaxAudioBytes)
		if dErr != nil {
			_, _ = p.store.UpdateTranscriptionState(ctx, mt.ID, StatusFailed, 0, "failed to download audio stream", dErr.Error())
			return nil, dErr
		}
		audioBytes = raw
		if ct != "" {
			mimeType = ct
		}
		if filename == "audio.wav" {
			filename = path.Base(in.RelPath)
		}
	case strings.TrimSpace(in.AudioBase64) != "":
		raw, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(in.AudioBase64))
		if decErr != nil {
			return nil, fmt.Errorf("%w: invalid audio_base64: %v", ErrInvalidInput, decErr)
		}
		audioBytes = raw
		if p.casActive() && len(audioBytes) > 0 {
			if sumHex, _, cErr := p.putCASObject(ctx, mt.OrgID, mimeType, audioBytes); cErr == nil {
				audioFileID = "cas:" + sumHex
			}
		}
	case strings.HasPrefix(mt.AudioFileID, "cas:") && p.casClient != nil:
		raw, ct, cErr := p.getCASObject(ctx, mt.OrgID, strings.TrimPrefix(mt.AudioFileID, "cas:"), DefaultMaxAudioBytes)
		if cErr != nil {
			_, _ = p.store.UpdateTranscriptionState(ctx, mt.ID, StatusFailed, 0, "failed to download audio from CAS", cErr.Error())
			return nil, cErr
		}
		audioBytes = raw
		if ct != "" {
			mimeType = ct
		}
	default:
		return nil, fmt.Errorf("%w: cas_sha256, stream_url, rel_path, or audio_base64 is required", ErrInvalidInput)
	}

	if len(audioBytes) == 0 {
		return nil, fmt.Errorf("%w: audio payload is empty", ErrInvalidInput)
	}

	durSec := mt.DurationSec
	if wavDur := ProbeWAVDurationMS(audioBytes); wavDur > 0 {
		durSec = int((wavDur + 500) / 1000)
	}
	if _, err := p.store.AttachAudio(ctx, mt.ID, audioFileID, filename, mimeType, int64(len(audioBytes)), durSec, StatusUploaded, "Audio received"); err != nil {
		return nil, err
	}

	if p.asrClient == nil {
		return p.store.UpdateTranscriptionState(ctx, mt.ID, StatusAudioOnly, 100, "ASR unconfigured; audio saved only", "")
	}

	if _, err := p.store.UpdateTranscriptionState(ctx, mt.ID, StatusTranscribing, 45, "Transcribing audio", ""); err != nil {
		return nil, err
	}

	asrRes, err := p.asrClient.Transcribe(ctx, TranscribeRequest{
		Filename: filename,
		MimeType: mimeType,
		Audio:    audioBytes,
		Language: in.Language,
		Prompt:   in.Prompt,
		Hotwords: in.Hotwords,
	})
	if err != nil {
		_, _ = p.store.UpdateTranscriptionState(ctx, mt.ID, StatusFailed, 0, "ASR transcription failed", err.Error())
		return nil, err
	}
	if asrRes == nil || len(asrRes.Segments) == 0 {
		_, _ = p.store.UpdateTranscriptionState(ctx, mt.ID, StatusFailed, 0, "ASR returned empty transcript", ErrASRFailed.Error())
		return nil, fmt.Errorf("%w: empty transcription result", ErrASRFailed)
	}

	if _, err := p.store.UpdateTranscriptionState(ctx, mt.ID, StatusAnalyzing, 80, "Building chapters and keywords", ""); err != nil {
		return nil, err
	}

	parsed := buildParsedTranscript(FormatJSON, asrRes.Segments)
	finalDur := asrRes.DurationSec
	if finalDur <= 0 {
		finalDur = parsed.DurationSec
	}
	if finalDur <= 0 {
		finalDur = durSec
	}
	tk := strings.ToLower(strings.TrimSpace(in.TemplateKey))
	if tk == "" {
		tk = mt.TemplateKey
	}
	if !IsValidTemplateKey(tk) {
		tk = TemplateGeneral
	}
	chapters := buildDeterministicChapters(parsed.Segments, mt.Title, isChineseText(mt.Title+" "+parsed.Markdown))
	keywords := extractKeywordsFromSegments(parsed.Segments, 12)
	summary := mt.SummaryJSON
	summary.Speakers = parsed.Speakers
	summary.TemplateKey = tk
	summary = normalizeSummaryData(summary)

	updated, err := p.store.ApplyTranscription(ctx, mt.ID, parsed.Markdown, parsed.Segments, chapters, keywords, summary, finalDur, asrRes.Model, tk, "Transcription complete")
	if err != nil {
		return nil, err
	}

	if in.AutoEnhance {
		if enhanced, eErr := p.EnhanceMeeting(ctx, principal, updated.ID, EnhanceOptions{TemplateKey: tk}); eErr == nil && enhanced != nil {
			return enhanced, nil
		}
	}
	return updated, nil
}

// RunRecipe executes a cross-meeting extraction recipe over multiple authorized meetings.
func (p *Plugin) RunRecipe(ctx context.Context, principal extsdk.Principal, recipeID string, meetingIDs []string) (*RecipeRunResult, error) {
	if err := requireAuthenticated(principal); err != nil {
		return nil, err
	}
	if len(meetingIDs) == 0 {
		return nil, fmt.Errorf("%w: at least one meeting_id is required", ErrInvalidInput)
	}

	var recipe *MeetingRule
	recipeName := "Cross-Meeting Action Items"
	targetTableID := ""
	if rid := strings.TrimSpace(recipeID); rid != "" {
		r, err := p.loadAuthorizedRule(ctx, principal, rid, accessRead)
		if err != nil {
			return nil, err
		}
		if r.Kind != RuleKindRecipe {
			return nil, fmt.Errorf("%w: rule %q has kind %q, expected %q", ErrInvalidInput, rid, r.Kind, RuleKindRecipe)
		}
		if !r.Enabled {
			return nil, fmt.Errorf("%w: recipe %q is disabled", ErrInvalidInput, rid)
		}
		recipe = r
		recipeName = r.Name
		targetTableID = r.TargetTableID
	}

	uniqueIDs := make([]string, 0, len(meetingIDs))
	seenMID := make(map[string]struct{}, len(meetingIDs))
	for _, rawID := range meetingIDs {
		mid := strings.TrimSpace(rawID)
		if mid == "" {
			continue
		}
		if _, ok := seenMID[mid]; !ok {
			seenMID[mid] = struct{}{}
			uniqueIDs = append(uniqueIDs, mid)
		}
	}
	if len(uniqueIDs) == 0 {
		return nil, fmt.Errorf("%w: no valid meeting_ids provided", ErrInvalidInput)
	}

	allItems := make([]ActionItem, 0)
	proposedRows := make([]RecipeDiffRow, 0)
	seenItemKey := make(map[string]struct{})
	var summarySB strings.Builder
	fmt.Fprintf(&summarySB, "# Recipe: %s\n\n", recipeName)

	for _, mid := range uniqueIDs {
		mt, err := p.loadAuthorizedMeeting(ctx, principal, mid, accessRead)
		if err != nil {
			return nil, err
		}
		items := mt.ActionItems
		if len(items) == 0 {
			out := DeterministicEnhance(*mt, nil)
			items = out.ActionItems
		}
		fmt.Fprintf(&summarySB, "## %s (%d action items)\n", mt.Title, len(items))
		for _, item := range items {
			if item.MeetingID == "" {
				item.MeetingID = mt.ID
			}
			if item.MeetingTitle == "" {
				item.MeetingTitle = mt.Title
			}
			if item.SourceURI == "" {
				item.SourceURI = MeetingURIWithAnchor(mt.SpaceSlug, mt.ID, item.StartMS, item.Timestamp)
			}
			if item.Status == "" {
				if item.Done {
					item.Status = "done"
				} else {
					item.Status = "open"
				}
			}
			if item.Priority == "" {
				item.Priority = "medium"
			}
			if item.Confidence == 0 {
				item.Confidence = 0.88
			}
			if recipe != nil && !matchesRecipeFilter(recipe.PromptTemplate, item) {
				continue
			}
			dedupeKey := mt.ID + "|" + strings.ToLower(strings.TrimSpace(item.Title))
			if _, dup := seenItemKey[dedupeKey]; dup {
				continue
			}
			seenItemKey[dedupeKey] = struct{}{}
			allItems = append(allItems, item)

			anchor := ""
			if item.StartMS > 0 {
				anchor = fmt.Sprintf("t=%d", item.StartMS)
			} else if item.Timestamp != "" {
				anchor = "t=" + item.Timestamp
			}
			prov := CellProvenance{
				URI:        item.SourceURI,
				Anchor:     anchor,
				Confidence: item.Confidence,
			}
			rowData := map[string]any{
				"title":         item.Title,
				"owner":         item.Owner,
				"due_date":      item.DueDate,
				"priority":      item.Priority,
				"status":        item.Status,
				"meeting_id":    mt.ID,
				"meeting_title": mt.Title,
				"timestamp":     item.Timestamp,
				"source_uri":    item.SourceURI,
			}
			proposedRows = append(proposedRows, RecipeDiffRow{
				MeetingID:    mt.ID,
				MeetingTitle: mt.Title,
				Action:       "insert",
				Data:         rowData,
				CellSources: map[string]CellProvenance{
					"title":      prov,
					"owner":      prov,
					"due_date":   prov,
					"source_uri": prov,
				},
			})

			fmt.Fprintf(&summarySB, "- **%s**", item.Title)
			if item.Owner != "" {
				fmt.Fprintf(&summarySB, " — Owner: %s", item.Owner)
			}
			if item.DueDate != "" {
				fmt.Fprintf(&summarySB, " (Due: %s)", item.DueDate)
			}
			if item.Timestamp != "" {
				fmt.Fprintf(&summarySB, " [`%s`](%s)", item.Timestamp, item.SourceURI)
			}
			summarySB.WriteString("\n")
		}
		summarySB.WriteString("\n")
	}

	return &RecipeRunResult{
		RecipeID:      strings.TrimSpace(recipeID),
		RecipeName:    recipeName,
		TargetTableID: targetTableID,
		MeetingIDs:    uniqueIDs,
		ActionItems:   allItems,
		ProposedRows:  proposedRows,
		SummaryMD:     strings.TrimSpace(summarySB.String()),
	}, nil
}

// PushActionItem pushes an action item to a host business table or project and records provenance.
func (p *Plugin) PushActionItem(ctx context.Context, principal extsdk.Principal, meetingID, itemID, targetKind, targetID string, authHeaders map[string]string) (*Meeting, ActionItemPushTarget, error) {
	mt, err := p.loadAuthorizedMeeting(ctx, principal, meetingID, accessWrite)
	if err != nil {
		return nil, ActionItemPushTarget{}, err
	}
	found := -1
	for i := range mt.ActionItems {
		if mt.ActionItems[i].ID == strings.TrimSpace(itemID) {
			found = i
			break
		}
	}
	if found < 0 {
		return nil, ActionItemPushTarget{}, fmt.Errorf("%w: action item %q", ErrNotFound, itemID)
	}
	item := mt.ActionItems[found]
	kind := strings.ToLower(strings.TrimSpace(targetKind))
	tid := strings.TrimSpace(targetID)
	if tid == "" {
		return nil, ActionItemPushTarget{}, fmt.Errorf("%w: target_id is required", ErrInvalidInput)
	}

	srcURI := item.SourceURI
	if srcURI == "" {
		srcURI = MeetingURIWithAnchor(mt.SpaceSlug, mt.ID, item.StartMS, item.Timestamp)
	}
	anchor := ""
	if item.StartMS > 0 {
		anchor = fmt.Sprintf("t=%d", item.StartMS)
	} else if item.Timestamp != "" {
		anchor = "t=" + item.Timestamp
	}

	target := ActionItemPushTarget{
		TargetKind: kind,
		TargetID:   tid,
		PushedAt:   p.now().UTC().Format(time.RFC3339),
	}

	switch kind {
	case "table":
		rowData := map[string]any{
			"title":         item.Title,
			"owner":         item.Owner,
			"due_date":      item.DueDate,
			"priority":      item.Priority,
			"status":        item.Status,
			"meeting_id":    mt.ID,
			"meeting_title": mt.Title,
			"source_uri":    srcURI,
		}
		prov := CellProvenance{URI: srcURI, Anchor: anchor, Confidence: item.Confidence}
		cellSources := map[string]CellProvenance{
			"title":      prov,
			"owner":      prov,
			"due_date":   prov,
			"source_uri": prov,
		}
		recID, err := p.pushClient.PushToTable(ctx, tid, rowData, cellSources, authHeaders)
		if err != nil {
			return nil, ActionItemPushTarget{}, err
		}
		target.RecordID = recID

	case "project":
		note := fmt.Sprintf("[Action Item] %s", item.Title)
		if item.Owner != "" {
			note += " · Owner: " + item.Owner
		}
		if item.DueDate != "" {
			note += " · Due: " + item.DueDate
		}
		linkID, err := p.pushClient.PushToProject(ctx, tid, srcURI, note, authHeaders)
		if err != nil {
			return nil, ActionItemPushTarget{}, err
		}
		target.LinkID = linkID

	default:
		return nil, ActionItemPushTarget{}, fmt.Errorf("%w: target_kind must be 'table' or 'project'", ErrInvalidInput)
	}

	items := append([]ActionItem(nil), mt.ActionItems...)
	items[found].PushedTargets = append(items[found].PushedTargets, target)
	updated, err := p.store.UpsertActionItems(ctx, mt.ID, items)
	if err != nil {
		return nil, ActionItemPushTarget{}, err
	}
	return updated, target, nil
}

// ToolSpecs returns all unified Agent + MCP tools exposed by workspace-meetings.
func (p *Plugin) ToolSpecs() []extsdk.ToolSpec {
	base := []extsdk.ToolSpec{
		{
			Name:           ToolListMeetings,
			Title:          "List Meetings",
			Description:    "List meetings in a workspace space with optional query, status, or speaker filter.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL0,
			ReadOnly:       true,
			RequiredScopes: []string{"space:read"},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"space_slug": map[string]any{"type": "string"},
					"query":      map[string]any{"type": "string"},
					"status":     map[string]any{"type": "string"},
					"speaker":    map[string]any{"type": "string"},
					"limit":      map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:           ToolCreateMeeting,
			Title:          "Create Meeting",
			Description:    "Create a new meeting record with optional structured transcript, notes, template, and retention policy.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"title"},
				"properties": map[string]any{
					"space_slug":       map[string]any{"type": "string"},
					"space_id":         map[string]any{"type": "string"},
					"title":            map[string]any{"type": "string"},
					"source":           map[string]any{"type": "string"},
					"user_notes_md":    map[string]any{"type": "string"},
					"transcript_md":    map[string]any{"type": "string"},
					"transcript_raw":   map[string]any{"type": "string"},
					"format":           map[string]any{"type": "string"},
					"template_key":     map[string]any{"type": "string"},
					"retention_policy": map[string]any{"type": "string"},
					"auto_enhance":     map[string]any{"type": "boolean"},
				},
			},
		},
		{
			Name:           ToolGetMeeting,
			Title:          "Get Meeting",
			Description:    "Retrieve full meeting notes, transcript, segments, speakers, chapters, keywords, and action items.",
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
			Name:           ToolUpdateMeeting,
			Title:          "Update Meeting Metadata",
			Description:    "Update meeting title, template_key, retention_policy, or project_id.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id":               map[string]any{"type": "string"},
					"title":            map[string]any{"type": "string"},
					"template_key":     map[string]any{"type": "string"},
					"retention_policy": map[string]any{"type": "string"},
					"project_id":       map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolDeleteMeeting,
			Title:          "Delete Meeting",
			Description:    "Delete a meeting and its attachments.",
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
			Name:           ToolUpdateNotes,
			Title:          "Update Meeting Notes",
			Description:    "Update or clear transcript, user notes, or enhanced summary markdown for a meeting.",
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
			Name:           ToolEnhanceMeeting,
			Title:          "Enhance Meeting Notes",
			Description:    "Run dual-ink AI/deterministic note enhancement with scene templates without overwriting handwritten notes.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id":                  map[string]any{"type": "string"},
					"template_key":        map[string]any{"type": "string"},
					"rule_id":             map[string]any{"type": "string"},
					"include_attachments": map[string]any{"type": "boolean"},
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
			Name:           ToolRenameSpeaker,
			Title:          "Rename Meeting Speaker",
			Description:    "Rename a speaker label within a single meeting (and update matching action item owners).",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id", "from", "to"},
				"properties": map[string]any{
					"id":          map[string]any{"type": "string"},
					"from":        map[string]any{"type": "string"},
					"to":          map[string]any{"type": "string"},
					"segment_ids": map[string]any{"type": "array"},
				},
			},
		},
		{
			Name:           ToolUpdateSegment,
			Title:          "Update Transcript Segment",
			Description:    "Edit text, speaker name, or bookmark metadata on a single transcript segment.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id", "segment_id"},
				"properties": map[string]any{
					"id":            map[string]any{"type": "string"},
					"segment_id":    map[string]any{"type": "string"},
					"text":          map[string]any{"type": "string"},
					"speaker_name":  map[string]any{"type": "string"},
					"bookmarked":    map[string]any{"type": "boolean"},
					"bookmark_note": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolExportMeeting,
			Title:          "Export Meeting",
			Description:    "Export a meeting as Markdown, SRT, WebVTT, or JSON.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL0,
			ReadOnly:       true,
			RequiredScopes: []string{"space:read"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id":     map[string]any{"type": "string"},
					"format": map[string]any{"type": "string", "enum": []string{"md", "markdown", "srt", "vtt", "json"}},
				},
			},
		},
		{
			Name:           ToolRunRecipe,
			Title:          "Run Cross-Meeting Recipe",
			Description:    "Execute a cross-meeting extraction recipe across authorized meetings.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL0,
			ReadOnly:       true,
			RequiredScopes: []string{"space:read"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"meeting_ids"},
				"properties": map[string]any{
					"recipe_id":   map[string]any{"type": "string"},
					"meeting_ids": map[string]any{"type": "array"},
				},
			},
		},
		{
			Name:           ToolIssueAudioTicket,
			Title:          "Issue Host Scoped Audio Stream Ticket",
			Description:    "Request a DECISIONS #26 host-signed scoped-ticket and /api/v1/ext/vfs-stream/{ticket} URL for out-of-band meeting audio upload/download.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"meeting_id", "operation"},
				"properties": map[string]any{
					"meeting_id": map[string]any{"type": "string"},
					"operation":  map[string]any{"type": "string", "enum": []string{AudioOpUpload, AudioOpDownload}},
					"rel_path":   map[string]any{"type": "string"},
					"mime_type":  map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:           ToolTranscribeMeeting,
			Title:          "Transcribe Meeting Audio",
			Description:    "Run ASR transcription (with automatic WAV chunking) on a meeting using a DECISIONS #26 host vfs-stream URL or rel_path.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL1,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id":           map[string]any{"type": "string"},
					"stream_url":   map[string]any{"type": "string"},
					"rel_path":     map[string]any{"type": "string"},
					"language":     map[string]any{"type": "string"},
					"auto_enhance": map[string]any{"type": "boolean"},
					"consent_ack":  map[string]any{"type": "boolean"},
				},
			},
		},
		{
			Name:           ToolPurgeExpiredRaw,
			Title:          "Purge Expired Raw Meeting Media",
			Description:    "Execute retention compliance sweep clearing expired raw audio/transcripts (burn_24h/burn_7d) for the caller organization.",
			PluginSlug:     p.cfg.Slug,
			RiskLevel:      extsdk.RiskL2,
			RequiredScopes: []string{"space:write"},
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
	}
	return append(base, p.adr0011ToolSpecs()...)
}

// ExecuteTool dispatches tool calls from fdbased with full Principal/OrgID/SpaceACL enforcement.
func (p *Plugin) ExecuteTool(ctx context.Context, inv extsdk.ToolInvocation) (*extsdk.ToolResult, error) {
	if err := requireAuthenticated(inv.Principal); err != nil {
		return suitekit.ToolErr(err.Error()), nil
	}
	if strings.TrimSpace(inv.Principal.OrgID) != "" {
		ctx = suitekit.WithTenantContext(ctx, inv.Principal.OrgID, "")
	}

	switch inv.ToolName {
	case ToolListMeetings:
		var in struct {
			SpaceSlug string `json:"space_slug"`
			Query     string `json:"query"`
			Status    string `json:"status"`
			Speaker   string `json:"speaker"`
			Limit     int    `json:"limit"`
		}
		_ = json.Unmarshal(inv.Arguments, &in)
		if in.SpaceSlug == "" {
			in.SpaceSlug = firstNonEmpty(inv.SpaceSlug, inv.Principal.SpaceSlug)
		}
		if in.SpaceSlug != "" {
			if err := authorizeAccess(inv.Principal, inv.Principal.OrgID, "", in.SpaceSlug, accessRead); err != nil {
				return suitekit.ToolErr(err.Error()), nil
			}
		} else if err := authorizeAccess(inv.Principal, inv.Principal.OrgID, "", "", accessRead); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		mts, err := p.store.ListMeetings(ctx, ListMeetingsFilter{
			OrgID:     inv.Principal.OrgID,
			SpaceSlug: in.SpaceSlug,
			Query:     in.Query,
			Status:    in.Status,
			Speaker:   in.Speaker,
			Limit:     in.Limit,
		})
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		mts = filterReadableMeetings(inv.Principal, mts)
		return suitekit.ToolOK(fmt.Sprintf("found %d meeting(s)", len(mts)), map[string]any{"meetings": mts})

	case ToolCreateMeeting:
		mt, err := p.createMeetingFromPayload(ctx, inv.Principal, inv.SpaceSlug, inv.Arguments, nil)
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
		mt, err := p.loadAuthorizedMeeting(ctx, inv.Principal, in.ID, accessRead)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(mt.Title, mt)

	case ToolUpdateMeeting:
		var in struct {
			ID string `json:"id"`
			UpdateMeetingInput
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.ID) == "" {
			return suitekit.ToolErr("meeting id is required"), nil
		}
		if _, err := p.loadAuthorizedMeeting(ctx, inv.Principal, in.ID, accessWrite); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		mt, err := p.store.UpdateMeeting(ctx, in.ID, in.UpdateMeetingInput)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("updated meeting "+mt.ID, mt)

	case ToolDeleteMeeting:
		var in struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.ID) == "" {
			return suitekit.ToolErr("meeting id is required"), nil
		}
		if _, err := p.loadAuthorizedMeeting(ctx, inv.Principal, in.ID, accessWrite); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		if err := p.store.DeleteMeeting(ctx, in.ID); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("deleted meeting "+in.ID, map[string]any{"deleted": true, "id": in.ID})

	case ToolUpdateNotes:
		var in struct {
			ID string `json:"id"`
			UpdateNotesInput
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.ID) == "" {
			return suitekit.ToolErr("meeting id is required"), nil
		}
		if _, err := p.loadAuthorizedMeeting(ctx, inv.Principal, in.ID, accessWrite); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		mt, err := p.store.UpdateNotes(ctx, in.ID, in.UpdateNotesInput)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("updated notes for "+mt.ID, mt)

	case ToolEnhanceMeeting:
		var in struct {
			ID string `json:"id"`
			EnhanceOptions
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.ID) == "" {
			return suitekit.ToolErr("meeting id is required"), nil
		}
		mt, err := p.EnhanceMeeting(ctx, inv.Principal, in.ID, in.EnhanceOptions)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("enhanced meeting "+mt.ID, mt)

	case ToolUpsertActionItems:
		var in struct {
			ID          string       `json:"id"`
			ActionItems []ActionItem `json:"action_items"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.ID) == "" {
			return suitekit.ToolErr("meeting id is required"), nil
		}
		if _, err := p.loadAuthorizedMeeting(ctx, inv.Principal, in.ID, accessWrite); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		mt, err := p.store.UpsertActionItems(ctx, in.ID, in.ActionItems)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(fmt.Sprintf("updated %d action item(s)", len(mt.ActionItems)), mt)

	case ToolRenameSpeaker:
		var in struct {
			ID string `json:"id"`
			RenameSpeakerInput
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.ID) == "" {
			return suitekit.ToolErr("meeting id, from, and to are required"), nil
		}
		mt, err := p.RenameSpeaker(ctx, inv.Principal, in.ID, in.RenameSpeakerInput)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("renamed speaker in "+mt.ID, mt)

	case ToolUpdateSegment:
		var in struct {
			ID        string `json:"id"`
			SegmentID string `json:"segment_id"`
			UpdateSegmentInput
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.ID) == "" || strings.TrimSpace(in.SegmentID) == "" {
			return suitekit.ToolErr("meeting id and segment_id are required"), nil
		}
		mt, err := p.UpdateSegment(ctx, inv.Principal, in.ID, in.SegmentID, in.UpdateSegmentInput)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("updated segment "+in.SegmentID, mt)

	case ToolExportMeeting:
		var in struct {
			ID     string `json:"id"`
			Format string `json:"format"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.ID) == "" {
			return suitekit.ToolErr("meeting id is required"), nil
		}
		mt, err := p.loadAuthorizedMeeting(ctx, inv.Principal, in.ID, accessRead)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		content, contentType, filename, err := renderMeetingExport(*mt, in.Format)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(content, map[string]any{
			"filename":     filename,
			"content_type": contentType,
			"content":      content,
		})

	case ToolRunRecipe:
		var in struct {
			RecipeID   string   `json:"recipe_id"`
			MeetingIDs []string `json:"meeting_ids"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil {
			return suitekit.ToolErr("invalid run_recipe payload: " + err.Error()), nil
		}
		res, err := p.RunRecipe(ctx, inv.Principal, in.RecipeID, in.MeetingIDs)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(res.SummaryMD, res)

	case ToolIssueAudioTicket:
		var in struct {
			MeetingID string `json:"meeting_id"`
			Operation string `json:"operation"`
			RelPath   string `json:"rel_path"`
			MimeType  string `json:"mime_type"`
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.MeetingID) == "" {
			return suitekit.ToolErr("meeting_id and operation are required"), nil
		}
		issued, err := p.IssueAudioTicket(ctx, inv.Principal, in.MeetingID, in.Operation, in.RelPath, in.MimeType, nil)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("issued host scoped-ticket for "+in.MeetingID, issued)

	case ToolTranscribeMeeting:
		var in struct {
			ID string `json:"id"`
			TranscribeMeetingInput
		}
		if err := json.Unmarshal(inv.Arguments, &in); err != nil || strings.TrimSpace(in.ID) == "" {
			return suitekit.ToolErr("meeting id is required"), nil
		}
		mt, err := p.TranscribeMeeting(ctx, inv.Principal, in.ID, in.TranscribeMeetingInput, nil)
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK("transcribed meeting "+mt.ID, mt)

	case ToolPurgeExpiredRaw:
		if err := authorizeAccess(inv.Principal, inv.Principal.OrgID, "", "", accessAdmin); err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		res, err := p.store.PurgeExpiredRaw(ctx, inv.Principal.OrgID, p.now().UTC())
		if err != nil {
			return suitekit.ToolErr(err.Error()), nil
		}
		return suitekit.ToolOK(fmt.Sprintf("purged %d expired meeting(s)", res.PurgedCount), res)

	default:
		if res, ok := p.executeADR0011Tool(ctx, inv); ok {
			return res, nil
		}
		return suitekit.ToolErr(fmt.Sprintf("unknown tool %q", inv.ToolName)), nil
	}
}

// Search implements the SearchProvider handler with strict OrgID & SpaceACL enforcement.
func (p *Plugin) Search(ctx context.Context, principal extsdk.Principal, q extsdk.SearchQuery) (*extsdk.SearchResponse, error) {
	if err := authorizeAccess(principal, principal.OrgID, "", "", accessRead); err != nil {
		return nil, err
	}
	if strings.TrimSpace(principal.OrgID) != "" {
		ctx = suitekit.WithTenantContext(ctx, principal.OrgID, "")
	}
	spaceSlugs := q.SpaceSlugs
	if len(spaceSlugs) == 0 && strings.TrimSpace(principal.SpaceSlug) != "" && !isOrgAdminRole(principal.Role) {
		spaceSlugs = []string{strings.TrimSpace(principal.SpaceSlug)}
	}
	mts, err := p.store.SearchMeetings(ctx, principal.OrgID, q.Query, spaceSlugs, q.Limit)
	if err != nil {
		return nil, err
	}
	mts = filterReadableMeetings(principal, mts)

	hits := make([]extsdk.SearchHit, 0, len(mts))
	for _, mt := range mts {
		snippet := firstNonEmpty(mt.EnhancedMD, mt.UserNotesMD, mt.TranscriptMD)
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

// ResolveResource resolves fdb://<space>/workspace-meetings/meeting/<id> URIs with strict OrgID/SpaceACL checks.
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
	if (parsed.Provider != DefaultSlug && parsed.Provider != "ext:"+DefaultSlug && parsed.Provider != "ext:"+p.cfg.Slug) || parsed.Kind != "meeting" {
		return nil, fmt.Errorf("unsupported workspace-meetings URI %q", rawURI)
	}
	mt, err := p.loadAuthorizedMeeting(ctx, principal, parsed.ResourceID, accessRead)
	if err != nil {
		return nil, err
	}
	if parsed.Space != "" && mt.SpaceSlug != "" && parsed.Space != mt.SpaceSlug {
		return nil, ErrNotFound
	}
	summary := firstNonEmpty(mt.EnhancedMD, mt.UserNotesMD, mt.SummaryJSON.Overview)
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
			"template_key": mt.TemplateKey,
		},
	}, nil
}

// HandleEvent reacts to space.deleted and approval.decided CloudEvents.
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
	case "approval.decided":
		return p.handleApprovalDecidedEvent(ctx, evt)
	}
	return nil
}

type createMeetingPayload struct {
	OrgID                        string       `json:"org_id,omitempty"`
	SpaceID                      string       `json:"space_id,omitempty"`
	SpaceSlug                    string       `json:"space_slug,omitempty"`
	Title                        string       `json:"title"`
	Source                       string       `json:"source,omitempty"`
	Status                       string       `json:"status,omitempty"`
	AudioFileID                  string       `json:"audio_file_id,omitempty"`
	AudioFilename                string       `json:"audio_filename,omitempty"`
	AudioMimeType                string       `json:"audio_mime_type,omitempty"`
	AudioSizeBytes               int64        `json:"audio_size_bytes,omitempty"`
	TranscriptMDPath             string       `json:"transcript_md_path,omitempty"`
	TranscriptMD                 string       `json:"transcript_md,omitempty"`
	TranscriptRaw                string       `json:"transcript_raw,omitempty"`
	Format                       string       `json:"format,omitempty"`
	UserNotesMD                  string       `json:"user_notes_md,omitempty"`
	EnhancedMD                   string       `json:"enhanced_md,omitempty"`
	ActionItems                  []ActionItem `json:"action_items,omitempty"`
	TemplateKey                  string       `json:"template_key,omitempty"`
	ProjectID                    string       `json:"project_id,omitempty"`
	ConsentMode                  string       `json:"consent_mode,omitempty"`
	ConsentAck                   bool         `json:"consent_ack,omitempty"`
	ConsentAckAt                 *time.Time   `json:"consent_ack_at,omitempty"`
	RetentionPolicy              string       `json:"retention_policy,omitempty"`
	DurationSec                  int          `json:"duration_sec,omitempty"`
	AutoEnhance                  bool         `json:"auto_enhance,omitempty"`
	IsPersonalDevice             bool         `json:"is_personal_device,omitempty"`
	AllowSharedSpace             bool         `json:"allow_shared_space,omitempty"`
	EnableCrossMeetingVoiceprint bool         `json:"enable_cross_meeting_voiceprint,omitempty"`
}

func (p *Plugin) createMeetingFromPayload(ctx context.Context, principal extsdk.Principal, fallbackSpaceSlug string, rawBody []byte, headers map[string]string) (*Meeting, error) {
	var in createMeetingPayload
	if err := json.Unmarshal(rawBody, &in); err != nil {
		return nil, fmt.Errorf("%w: invalid json: %v", ErrInvalidInput, err)
	}
	if in.SpaceSlug == "" {
		in.SpaceSlug = fallbackSpaceSlug
	}
	orgID, spaceID, spaceSlug, err := resolveCreateTenantScope(principal, in.OrgID, in.SpaceID, in.SpaceSlug)
	if err != nil {
		return nil, err
	}
	if in.EnableCrossMeetingVoiceprint {
		if _, vpErr := p.CheckVoiceprintPolicyAllowed(ctx, orgID, principal.UserID); vpErr != nil {
			return nil, vpErr
		}
	}
	source := strings.TrimSpace(in.Source)
	if source == "" {
		source = SourceUpload
	}
	if err := ValidatePersonalIsolation(source, spaceSlug, in.IsPersonalDevice, in.AllowSharedSpace); err != nil {
		return nil, err
	}

	now := p.now().UTC()
	var consentAckAt *time.Time
	if in.ConsentAckAt != nil && !in.ConsentAckAt.IsZero() {
		t := in.ConsentAckAt.UTC()
		consentAckAt = &t
	} else if in.ConsentAck {
		t := now
		consentAckAt = &t
	}

	rawTranscript := firstNonEmpty(in.TranscriptRaw, in.TranscriptMD)
	var segments []TranscriptSegment
	var chapters []Chapter
	var keywords []Keyword
	var summary SummaryData
	transcriptMD := in.TranscriptMD
	durSec := in.DurationSec
	userNotes := in.UserNotesMD
	if rawTranscript != "" {
		parsed, pErr := ParseTranscript(rawTranscript, in.Format)
		if pErr != nil {
			return nil, pErr
		}
		segments = parsed.Segments
		transcriptMD = parsed.Markdown
		if durSec <= 0 {
			durSec = parsed.DurationSec
		}
		summary.Speakers = parsed.Speakers
		chapters = buildDeterministicChapters(segments, in.Title, isChineseText(in.Title+" "+transcriptMD))
		keywords = extractKeywordsFromSegments(segments, 12)
		if strings.TrimSpace(userNotes) == "" && len(parsed.Bookmarks) > 0 {
			var sb strings.Builder
			for _, bm := range parsed.Bookmarks {
				note := firstNonEmpty(bm.BookmarkNote, bm.Text)
				fmt.Fprintf(&sb, "- [%s] %s\n", bm.Timestamp, note)
			}
			userNotes = strings.TrimSpace(sb.String())
		}
	}

	mt := Meeting{
		OrgID:            orgID,
		SpaceID:          spaceID,
		SpaceSlug:        spaceSlug,
		Title:            in.Title,
		Source:           source,
		Status:           in.Status,
		AudioFileID:      in.AudioFileID,
		AudioFilename:    in.AudioFilename,
		AudioMimeType:    in.AudioMimeType,
		AudioSizeBytes:   in.AudioSizeBytes,
		TranscriptMDPath: in.TranscriptMDPath,
		TranscriptMD:     transcriptMD,
		UserNotesMD:      userNotes,
		EnhancedMD:       in.EnhancedMD,
		SummaryJSON:      summary,
		ActionItems:      in.ActionItems,
		Segments:         segments,
		Chapters:         chapters,
		Keywords:         keywords,
		TemplateKey:      in.TemplateKey,
		ProjectID:        in.ProjectID,
		ConsentMode:      in.ConsentMode,
		ConsentAckAt:     consentAckAt,
		RetentionPolicy:  in.RetentionPolicy,
		PurgeRawAt:       ComputePurgeRawAt(in.RetentionPolicy, now),
		DurationSec:      durSec,
		CreatedBy:        principal.UserID,
		CreatedAt:        now,
	}

	created, err := p.store.CreateMeeting(ctx, mt)
	if err != nil {
		return nil, err
	}
	if in.AutoEnhance {
		if enhanced, eErr := p.EnhanceMeeting(ctx, principal, created.ID, EnhanceOptions{TemplateKey: created.TemplateKey}); eErr == nil && enhanced != nil {
			return enhanced, nil
		}
	}
	return created, nil
}

// HandleHTTP serves ext/wire v2 http.invoke routes for workspace-meetings,
// including read-only embedded Tone UI v1.3 assets under /apps/<slug>/*.
func (p *Plugin) HandleHTTP(ctx context.Context, req wireclient.HTTPInvokeParams) (wireclient.HTTPInvokeResult, error) {
	if res, ok := suitekit.ServeStaticAsset(p.cfg.Slug, embeddedUIAssets, req); ok {
		return res, nil
	}
	if err := requireAuthenticated(req.Principal); err != nil {
		return mapMeetingErr(err), nil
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

	if adrRes, handled := p.handleADR0011HTTP(ctx, req, segs, method); handled {
		return adrRes, nil
	}

	// GET /templates
	if len(segs) == 1 && segs[0] == "templates" && method == http.MethodGet {
		if err := authorizeAccess(req.Principal, req.Principal.OrgID, "", "", accessRead); err != nil {
			return mapMeetingErr(err), nil
		}
		return wireclient.JSONResponse(http.StatusOK, map[string]any{"templates": BuiltinTemplates()}), nil
	}

	// GET /asr/status & POST /asr/test
	if len(segs) == 2 && segs[0] == "asr" {
		if segs[1] == "status" && method == http.MethodGet {
			if err := authorizeAccess(req.Principal, req.Principal.OrgID, "", "", accessRead); err != nil {
				return mapMeetingErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusOK, p.ASRStatusInfo()), nil
		}
		if segs[1] == "test" && method == http.MethodPost {
			if err := authorizeAccess(req.Principal, req.Principal.OrgID, "", "", accessWrite); err != nil {
				return mapMeetingErr(err), nil
			}
			st := p.ASRStatusInfo()
			if !st.Configured {
				return mapMeetingErr(ErrASRNotConfigured), nil
			}
			return wireclient.JSONResponse(http.StatusOK, map[string]any{"ok": true, "status": st}), nil
		}
	}

	// POST /maintenance/purge-raw
	if len(segs) == 2 && segs[0] == "maintenance" && segs[1] == "purge-raw" && method == http.MethodPost {
		if err := authorizeAccess(req.Principal, req.Principal.OrgID, "", "", accessAdmin); err != nil {
			return mapMeetingErr(err), nil
		}
		res, err := p.store.PurgeExpiredRaw(ctx, req.Principal.OrgID, p.now().UTC())
		if err != nil {
			return mapMeetingErr(err), nil
		}
		return wireclient.JSONResponse(http.StatusOK, res), nil
	}

	// POST /recipes/run
	if len(segs) == 2 && segs[0] == "recipes" && segs[1] == "run" && method == http.MethodPost {
		var in struct {
			RecipeID   string   `json:"recipe_id"`
			MeetingIDs []string `json:"meeting_ids"`
		}
		if err := json.Unmarshal(req.Body, &in); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
		}
		res, err := p.RunRecipe(ctx, req.Principal, in.RecipeID, in.MeetingIDs)
		if err != nil {
			return mapMeetingErr(err), nil
		}
		return wireclient.JSONResponse(http.StatusOK, res), nil
	}

	// /meetings
	if len(segs) == 1 && segs[0] == "meetings" {
		switch method {
		case http.MethodGet:
			spaceSlug := suitekit.ParseQueryParam(req.Query, "space_slug")
			if spaceSlug != "" {
				if err := authorizeAccess(req.Principal, req.Principal.OrgID, "", spaceSlug, accessRead); err != nil {
					return mapMeetingErr(err), nil
				}
			} else if err := authorizeAccess(req.Principal, req.Principal.OrgID, "", "", accessRead); err != nil {
				return mapMeetingErr(err), nil
			}
			limit, _ := strconv.Atoi(suitekit.ParseQueryParam(req.Query, "limit"))
			offset, _ := strconv.Atoi(suitekit.ParseQueryParam(req.Query, "offset"))
			q := firstNonEmpty(suitekit.ParseQueryParam(req.Query, "q"), suitekit.ParseQueryParam(req.Query, "query"))
			mts, err := p.store.ListMeetings(ctx, ListMeetingsFilter{
				OrgID:     req.Principal.OrgID,
				SpaceSlug: spaceSlug,
				Query:     q,
				Status:    suitekit.ParseQueryParam(req.Query, "status"),
				Speaker:   suitekit.ParseQueryParam(req.Query, "speaker"),
				Limit:     limit,
				Offset:    offset,
			})
			if err != nil {
				return suitekit.HTTPError(http.StatusInternalServerError, "store_error", err.Error()), nil
			}
			mts = filterReadableMeetings(req.Principal, mts)
			return wireclient.JSONResponse(http.StatusOK, map[string]any{"meetings": mts}), nil

		case http.MethodPost:
			created, err := p.createMeetingFromPayload(ctx, req.Principal, "", req.Body, req.Headers)
			if err != nil {
				return mapMeetingErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusCreated, created), nil
		}
	}

	// POST /meetings/transcribe (create + transcribe in one call)
	if len(segs) == 2 && segs[0] == "meetings" && segs[1] == "transcribe" && method == http.MethodPost {
		var createIn createMeetingPayload
		if err := json.Unmarshal(req.Body, &createIn); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
		}
		var transIn TranscribeMeetingInput
		if err := json.Unmarshal(req.Body, &transIn); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
		}
		if strings.TrimSpace(createIn.Title) == "" {
			createIn.Title = firstNonEmpty(transIn.Filename, createIn.AudioFilename, "Transcribed Meeting")
		}
		if createIn.Status == "" {
			createIn.Status = StatusUploaded
		}
		createIn.AutoEnhance = false // handled after transcription finishes
		createRaw, _ := json.Marshal(createIn)
		created, err := p.createMeetingFromPayload(ctx, req.Principal, "", createRaw, req.Headers)
		if err != nil {
			return mapMeetingErr(err), nil
		}
		transcribed, err := p.TranscribeMeeting(ctx, req.Principal, created.ID, transIn, req.Headers)
		if err != nil {
			return mapMeetingErr(err), nil
		}
		return wireclient.JSONResponse(http.StatusCreated, transcribed), nil
	}

	// /meetings/{id}
	if len(segs) == 2 && segs[0] == "meetings" {
		meetingID := segs[1]
		switch method {
		case http.MethodGet:
			mt, err := p.loadAuthorizedMeeting(ctx, req.Principal, meetingID, accessRead)
			if err != nil {
				return mapMeetingErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusOK, mt), nil

		case http.MethodPatch, http.MethodPut:
			if _, err := p.loadAuthorizedMeeting(ctx, req.Principal, meetingID, accessWrite); err != nil {
				return mapMeetingErr(err), nil
			}
			var in UpdateMeetingInput
			if err := json.Unmarshal(req.Body, &in); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
			}
			updated, err := p.store.UpdateMeeting(ctx, meetingID, in)
			if err != nil {
				return mapMeetingErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusOK, updated), nil

		case http.MethodDelete:
			if _, err := p.loadAuthorizedMeeting(ctx, req.Principal, meetingID, accessWrite); err != nil {
				return mapMeetingErr(err), nil
			}
			if err := p.store.DeleteMeeting(ctx, meetingID); err != nil {
				return mapMeetingErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusOK, map[string]any{"deleted": true, "id": meetingID}), nil
		}
	}

	// /meetings/{id}/notes
	if len(segs) == 3 && segs[0] == "meetings" && segs[2] == "notes" && (method == http.MethodPatch || method == http.MethodPut) {
		if _, err := p.loadAuthorizedMeeting(ctx, req.Principal, segs[1], accessWrite); err != nil {
			return mapMeetingErr(err), nil
		}
		var in UpdateNotesInput
		if err := json.Unmarshal(req.Body, &in); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
		}
		mt, err := p.store.UpdateNotes(ctx, segs[1], in)
		if err != nil {
			return mapMeetingErr(err), nil
		}
		return wireclient.JSONResponse(http.StatusOK, mt), nil
	}

	// POST /meetings/{id}/enhance
	if len(segs) == 3 && segs[0] == "meetings" && segs[2] == "enhance" && method == http.MethodPost {
		var in EnhanceOptions
		if len(req.Body) > 0 {
			if err := json.Unmarshal(req.Body, &in); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
			}
		}
		mt, err := p.EnhanceMeeting(ctx, req.Principal, segs[1], in)
		if err != nil {
			return mapMeetingErr(err), nil
		}
		return wireclient.JSONResponse(http.StatusOK, mt), nil
	}

	// POST /meetings/{id}/transcribe
	if len(segs) == 3 && segs[0] == "meetings" && segs[2] == "transcribe" && method == http.MethodPost {
		var in TranscribeMeetingInput
		if err := json.Unmarshal(req.Body, &in); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
		}
		mt, err := p.TranscribeMeeting(ctx, req.Principal, segs[1], in, req.Headers)
		if err != nil {
			return mapMeetingErr(err), nil
		}
		return wireclient.JSONResponse(http.StatusOK, mt), nil
	}

	// GET /meetings/{id}/export?format=md|srt|vtt|json
	if len(segs) == 3 && segs[0] == "meetings" && segs[2] == "export" && method == http.MethodGet {
		mt, err := p.loadAuthorizedMeeting(ctx, req.Principal, segs[1], accessRead)
		if err != nil {
			return mapMeetingErr(err), nil
		}
		format := suitekit.ParseQueryParam(req.Query, "format")
		content, contentType, filename, err := renderMeetingExport(*mt, format)
		if err != nil {
			return mapMeetingErr(err), nil
		}
		if strings.EqualFold(strings.TrimSpace(format), "json") {
			return wireclient.JSONResponse(http.StatusOK, mt), nil
		}
		return suitekit.TextResponse(http.StatusOK, contentType, map[string]string{
			"Content-Disposition": fmt.Sprintf(`attachment; filename=%q`, filename),
		}, content), nil
	}

	// GET /meetings/{id}/speakers
	if len(segs) == 3 && segs[0] == "meetings" && segs[2] == "speakers" && method == http.MethodGet {
		mt, err := p.loadAuthorizedMeeting(ctx, req.Principal, segs[1], accessRead)
		if err != nil {
			return mapMeetingErr(err), nil
		}
		return wireclient.JSONResponse(http.StatusOK, map[string]any{"speakers": ComputeSpeakerStats(mt.Segments, mt.DurationSec)}), nil
	}

	// POST /meetings/{id}/speakers/rename
	if len(segs) == 4 && segs[0] == "meetings" && segs[2] == "speakers" && segs[3] == "rename" && method == http.MethodPost {
		var in RenameSpeakerInput
		if err := json.Unmarshal(req.Body, &in); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
		}
		mt, err := p.RenameSpeaker(ctx, req.Principal, segs[1], in)
		if err != nil {
			return mapMeetingErr(err), nil
		}
		return wireclient.JSONResponse(http.StatusOK, mt), nil
	}

	// PATCH /meetings/{id}/segments/{seg_id}
	if len(segs) == 4 && segs[0] == "meetings" && segs[2] == "segments" && (method == http.MethodPatch || method == http.MethodPut) {
		var in UpdateSegmentInput
		if err := json.Unmarshal(req.Body, &in); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
		}
		mt, err := p.UpdateSegment(ctx, req.Principal, segs[1], segs[3], in)
		if err != nil {
			return mapMeetingErr(err), nil
		}
		return wireclient.JSONResponse(http.StatusOK, mt), nil
	}

	// /meetings/{id}/action-items
	if len(segs) == 3 && segs[0] == "meetings" && segs[2] == "action-items" {
		switch method {
		case http.MethodPut:
			if _, err := p.loadAuthorizedMeeting(ctx, req.Principal, segs[1], accessWrite); err != nil {
				return mapMeetingErr(err), nil
			}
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

		case http.MethodPost:
			mt, err := p.loadAuthorizedMeeting(ctx, req.Principal, segs[1], accessWrite)
			if err != nil {
				return mapMeetingErr(err), nil
			}
			var bulk struct {
				ActionItems []ActionItem `json:"action_items"`
			}
			if err := json.Unmarshal(req.Body, &bulk); err == nil && bulk.ActionItems != nil {
				updated, err := p.store.UpsertActionItems(ctx, mt.ID, bulk.ActionItems)
				if err != nil {
					return mapMeetingErr(err), nil
				}
				return wireclient.JSONResponse(http.StatusOK, updated), nil
			}
			var single CreateActionItemInput
			if err := json.Unmarshal(req.Body, &single); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
			}
			title := strings.TrimSpace(single.Title)
			if title == "" {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_input", "action item title is required"), nil
			}
			prio := strings.ToLower(strings.TrimSpace(single.Priority))
			if prio == "" {
				prio = "medium"
			}
			if prio != "high" && prio != "medium" && prio != "low" {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_input", "priority must be high|medium|low"), nil
			}
			startMS := single.StartMS
			ts := strings.TrimSpace(single.Timestamp)
			if startMS <= 0 && ts != "" {
				if parsed, ok := ParseTimestampMS(ts); ok {
					startMS = parsed
				}
			}
			if ts == "" && startMS > 0 {
				ts = FormatTimestamp(int(startMS / 1000))
			}
			h := sha256.Sum256([]byte(mt.ID + "|" + title + "|" + p.now().UTC().Format(time.RFC3339Nano)))
			item := ActionItem{
				ID:           "act_" + hex.EncodeToString(h[:])[:10],
				Title:        title,
				Owner:        strings.TrimSpace(single.Owner),
				DueDate:      strings.TrimSpace(single.DueDate),
				Priority:     prio,
				Status:       "open",
				Done:         false,
				Timestamp:    ts,
				StartMS:      startMS,
				SourceURI:    MeetingURIWithAnchor(mt.SpaceSlug, mt.ID, startMS, ts),
				MeetingID:    mt.ID,
				MeetingTitle: mt.Title,
				Confidence:   1.0,
			}
			next := append(append([]ActionItem(nil), mt.ActionItems...), item)
			updated, err := p.store.UpsertActionItems(ctx, mt.ID, next)
			if err != nil {
				return mapMeetingErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusCreated, updated), nil
		}
	}

	// PATCH/DELETE /meetings/{id}/action-items/{item_id}
	if len(segs) == 4 && segs[0] == "meetings" && segs[2] == "action-items" {
		mt, err := p.loadAuthorizedMeeting(ctx, req.Principal, segs[1], accessWrite)
		if err != nil {
			return mapMeetingErr(err), nil
		}
		itemID := strings.TrimSpace(segs[3])
		switch method {
		case http.MethodPatch, http.MethodPut:
			var in UpdateActionItemInput
			if err := json.Unmarshal(req.Body, &in); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
			}
			items := append([]ActionItem(nil), mt.ActionItems...)
			found := -1
			for i := range items {
				if items[i].ID == itemID {
					found = i
					break
				}
			}
			if found < 0 {
				return mapMeetingErr(fmt.Errorf("%w: action item %q", ErrNotFound, itemID)), nil
			}
			if in.Title != nil {
				t := strings.TrimSpace(*in.Title)
				if t == "" {
					return suitekit.HTTPError(http.StatusBadRequest, "invalid_input", "action item title cannot be empty"), nil
				}
				items[found].Title = t
			}
			if in.Owner != nil {
				items[found].Owner = strings.TrimSpace(*in.Owner)
			}
			if in.DueDate != nil {
				items[found].DueDate = strings.TrimSpace(*in.DueDate)
			}
			if in.Priority != nil {
				pr := strings.ToLower(strings.TrimSpace(*in.Priority))
				if pr != "high" && pr != "medium" && pr != "low" {
					return suitekit.HTTPError(http.StatusBadRequest, "invalid_input", "priority must be high|medium|low"), nil
				}
				items[found].Priority = pr
			}
			if in.Status != nil {
				st := strings.ToLower(strings.TrimSpace(*in.Status))
				if st != "open" && st != "done" {
					return suitekit.HTTPError(http.StatusBadRequest, "invalid_input", "status must be open or done"), nil
				}
				items[found].Status = st
				items[found].Done = st == "done"
			}
			if in.Done != nil {
				items[found].Done = *in.Done
				if *in.Done {
					items[found].Status = "done"
				} else {
					items[found].Status = "open"
				}
			}
			updated, err := p.store.UpsertActionItems(ctx, mt.ID, items)
			if err != nil {
				return mapMeetingErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusOK, updated), nil

		case http.MethodDelete:
			filtered := make([]ActionItem, 0, len(mt.ActionItems))
			removed := false
			for _, it := range mt.ActionItems {
				if it.ID == itemID {
					removed = true
					continue
				}
				filtered = append(filtered, it)
			}
			if !removed {
				return mapMeetingErr(fmt.Errorf("%w: action item %q", ErrNotFound, itemID)), nil
			}
			updated, err := p.store.UpsertActionItems(ctx, mt.ID, filtered)
			if err != nil {
				return mapMeetingErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusOK, updated), nil
		}
	}

	// POST /meetings/{id}/action-items/{item_id}/push
	if len(segs) == 5 && segs[0] == "meetings" && segs[2] == "action-items" && segs[4] == "push" && method == http.MethodPost {
		var in struct {
			TargetKind string `json:"target_kind"`
			TargetID   string `json:"target_id"`
		}
		if err := json.Unmarshal(req.Body, &in); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
		}
		updated, target, err := p.PushActionItem(ctx, req.Principal, segs[1], segs[3], in.TargetKind, in.TargetID, req.Headers)
		if err != nil {
			return mapMeetingErr(err), nil
		}
		return wireclient.JSONResponse(http.StatusOK, map[string]any{
			"target_kind": target.TargetKind,
			"target_id":   target.TargetID,
			"record_id":   target.RecordID,
			"link_id":     target.LinkID,
			"meeting":     updated,
		}), nil
	}

	// POST /meetings/{id}/audio/ticket
	if len(segs) == 4 && segs[0] == "meetings" && segs[2] == "audio" && segs[3] == "ticket" && method == http.MethodPost {
		var in struct {
			Operation string `json:"operation"`
			RelPath   string `json:"rel_path"`
			MimeType  string `json:"mime_type"`
		}
		if err := json.Unmarshal(req.Body, &in); err != nil {
			return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
		}
		issued, err := p.IssueAudioTicket(ctx, req.Principal, segs[1], in.Operation, in.RelPath, in.MimeType, req.Headers)
		if err != nil {
			return mapMeetingErr(err), nil
		}
		return wireclient.JSONResponse(http.StatusOK, issued), nil
	}

	// /meetings/{id}/media/cas (L2-CAS-01 content-addressed media upload/read via wireclient.CASClient)
	if len(segs) == 4 && segs[0] == "meetings" && segs[2] == "media" && segs[3] == "cas" {
		switch method {
		case http.MethodPost:
			var in struct {
				Filename      string `json:"filename"`
				MimeType      string `json:"mime_type"`
				ContentBase64 string `json:"content_base64"`
			}
			var rawData []byte
			ct := strings.ToLower(strings.TrimSpace(headerGetFold(req.Headers, "Content-Type")))
			trimmedBody := bytes.TrimSpace(req.Body)
			if strings.Contains(ct, "application/json") || (len(trimmedBody) > 0 && trimmedBody[0] == '{') {
				if err := json.Unmarshal(req.Body, &in); err != nil {
					return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
				}
				decoded, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(in.ContentBase64))
				if decErr != nil {
					return suitekit.HTTPError(http.StatusBadRequest, "invalid_base64", decErr.Error()), nil
				}
				rawData = decoded
			} else {
				rawData = req.Body
				in.Filename = suitekit.ParseQueryParam(req.Query, "filename")
				in.MimeType = ct
			}
			ref, err := p.UploadMeetingMediaCAS(ctx, req.Principal, segs[1], in.Filename, in.MimeType, rawData)
			if err != nil {
				return mapMeetingErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusCreated, ref), nil

		case http.MethodGet:
			shaParam := suitekit.ParseQueryParam(req.Query, "sha256")
			data, ct, err := p.ReadMeetingMediaCAS(ctx, req.Principal, segs[1], shaParam, DefaultMaxAudioBytes)
			if err != nil {
				return mapMeetingErr(err), nil
			}
			if ct == "" {
				ct = "application/octet-stream"
			}
			return suitekit.BinaryResponse(http.StatusOK, ct, nil, data), nil
		}
	}

	// /meetings/{id}/attachments
	if len(segs) == 3 && segs[0] == "meetings" && segs[2] == "attachments" {
		switch method {
		case http.MethodGet:
			if _, err := p.loadAuthorizedMeeting(ctx, req.Principal, segs[1], accessRead); err != nil {
				return mapMeetingErr(err), nil
			}
			atts, err := p.store.ListAttachments(ctx, segs[1])
			if err != nil {
				return mapMeetingErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusOK, map[string]any{"attachments": atts}), nil

		case http.MethodPost:
			mt, err := p.loadAuthorizedMeeting(ctx, req.Principal, segs[1], accessWrite)
			if err != nil {
				return mapMeetingErr(err), nil
			}
			var in struct {
				FileID          string `json:"file_id,omitempty"`
				Filename        string `json:"filename"`
				MimeType        string `json:"mime_type,omitempty"`
				SizeBytes       int64  `json:"size_bytes,omitempty"`
				Kind            string `json:"kind,omitempty"`
				ExtractedText   string `json:"extracted_text,omitempty"`
				Content         string `json:"content,omitempty"`
				ContentBase64   string `json:"content_base64,omitempty"`
				CASSHA256       string `json:"cas_sha256,omitempty"`
				StreamURL       string `json:"stream_url,omitempty"`
				RelPath         string `json:"rel_path,omitempty"`
				ApplyTranscript bool   `json:"apply_transcript,omitempty"`
			}
			if err := json.Unmarshal(req.Body, &in); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
			}

			var rawBytes []byte
			switch {
			case strings.TrimSpace(in.CASSHA256) != "":
				cleanHash, vErr := p.verifyMeetingCASDigest(ctx, mt, in.CASSHA256)
				if vErr != nil {
					return mapMeetingErr(vErr), nil
				}
				b, ct, cErr := p.getCASObject(ctx, mt.OrgID, cleanHash, maxAttachmentBytes)
				if cErr != nil {
					return mapMeetingErr(cErr), nil
				}
				rawBytes = b
				if in.MimeType == "" && ct != "" {
					in.MimeType = ct
				}
				if in.FileID == "" {
					in.FileID = "cas:" + cleanHash
				}
			case strings.TrimSpace(in.StreamURL) != "":
				b, ct, dErr := p.ticketClient.DownloadVFSStream(ctx, in.StreamURL, maxAttachmentBytes)
				if dErr != nil {
					return mapMeetingErr(dErr), nil
				}
				rawBytes = b
				if in.MimeType == "" && ct != "" {
					in.MimeType = ct
				}
			case strings.TrimSpace(in.RelPath) != "":
				issued, tErr := p.IssueAudioTicket(ctx, req.Principal, mt.ID, AudioOpDownload, in.RelPath, in.MimeType, req.Headers)
				if tErr != nil {
					return mapMeetingErr(tErr), nil
				}
				b, ct, dErr := p.ticketClient.DownloadVFSStream(ctx, issued.StreamURL, maxAttachmentBytes)
				if dErr != nil {
					return mapMeetingErr(dErr), nil
				}
				rawBytes = b
				if in.MimeType == "" && ct != "" {
					in.MimeType = ct
				}
				if strings.TrimSpace(in.Filename) == "" {
					in.Filename = path.Base(in.RelPath)
				}
			case strings.TrimSpace(in.ContentBase64) != "":
				b, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(in.ContentBase64))
				if decErr != nil {
					return suitekit.HTTPError(http.StatusBadRequest, "invalid_base64", decErr.Error()), nil
				}
				if len(b) > maxAttachmentBytes {
					return suitekit.HTTPError(http.StatusRequestEntityTooLarge, "too_large", "attachment exceeds 32 MiB limit"), nil
				}
				rawBytes = b
			case in.Content != "":
				rawBytes = []byte(in.Content)
			}

			if len(rawBytes) > 0 && in.FileID == "" && p.casActive() {
				effMime := firstNonEmpty(in.MimeType, "application/octet-stream")
				if sumHex, _, cErr := p.putCASObject(ctx, mt.OrgID, effMime, rawBytes); cErr == nil {
					in.FileID = "cas:" + sumHex
				}
			}

			att := MeetingAttachment{
				MeetingID:     mt.ID,
				OrgID:         mt.OrgID,
				SpaceID:       mt.SpaceID,
				FileID:        in.FileID,
				Filename:      in.Filename,
				MimeType:      in.MimeType,
				SizeBytes:     in.SizeBytes,
				Kind:          in.Kind,
				ParseStatus:   AttachmentParseReady,
				ExtractedText: in.ExtractedText,
				CreatedBy:     req.Principal.UserID,
			}
			var parsedTranscript *ParsedTranscript
			if len(rawBytes) > 0 {
				if att.SizeBytes <= 0 {
					att.SizeBytes = int64(len(rawBytes))
				}
				parsed := ParseAttachmentBytes(att.Filename, att.MimeType, rawBytes)
				if att.Kind == "" {
					att.Kind = parsed.Kind
				}
				att.ParseStatus = parsed.ParseStatus
				att.ParseError = parsed.ParseError
				if att.ExtractedText == "" {
					att.ExtractedText = parsed.ExtractedText
				}
				parsedTranscript = parsed.ParsedTranscript
			}

			created, err := p.store.AddAttachment(ctx, att)
			if err != nil {
				return mapMeetingErr(err), nil
			}
			if parsedTranscript != nil && len(parsedTranscript.Segments) > 0 && (in.ApplyTranscript || strings.TrimSpace(mt.TranscriptMD) == "") {
				chapters := buildDeterministicChapters(parsedTranscript.Segments, mt.Title, isChineseText(mt.Title+" "+parsedTranscript.Markdown))
				keywords := extractKeywordsFromSegments(parsedTranscript.Segments, 12)
				summary := mt.SummaryJSON
				summary.Speakers = parsedTranscript.Speakers
				_, _ = p.store.ApplyTranscription(ctx, mt.ID, parsedTranscript.Markdown, parsedTranscript.Segments, chapters, keywords, summary, parsedTranscript.DurationSec, "import:"+parsedTranscript.Format, mt.TemplateKey, "Transcript imported from attachment")
			}
			return wireclient.JSONResponse(http.StatusCreated, created), nil
		}
	}

	// DELETE /meetings/{id}/attachments/{att_id}
	if len(segs) == 4 && segs[0] == "meetings" && segs[2] == "attachments" && method == http.MethodDelete {
		if _, err := p.loadAuthorizedMeeting(ctx, req.Principal, segs[1], accessWrite); err != nil {
			return mapMeetingErr(err), nil
		}
		if err := p.store.DeleteAttachment(ctx, segs[1], segs[3]); err != nil {
			return mapMeetingErr(err), nil
		}
		return wireclient.JSONResponse(http.StatusOK, map[string]any{"deleted": true, "id": segs[3]}), nil
	}

	// /rules
	if len(segs) == 1 && segs[0] == "rules" {
		switch method {
		case http.MethodGet:
			spaceSlug := suitekit.ParseQueryParam(req.Query, "space_slug")
			if spaceSlug != "" {
				if err := authorizeAccess(req.Principal, req.Principal.OrgID, "", spaceSlug, accessRead); err != nil {
					return mapMeetingErr(err), nil
				}
			} else if err := authorizeAccess(req.Principal, req.Principal.OrgID, "", "", accessRead); err != nil {
				return mapMeetingErr(err), nil
			}
			rules, err := p.store.ListRules(ctx, req.Principal.OrgID, spaceSlug, suitekit.ParseQueryParam(req.Query, "kind"))
			if err != nil {
				return suitekit.HTTPError(http.StatusInternalServerError, "store_error", err.Error()), nil
			}
			rules = filterReadableRules(req.Principal, rules)
			return wireclient.JSONResponse(http.StatusOK, map[string]any{"rules": rules}), nil

		case http.MethodPost:
			var rule MeetingRule
			if err := json.Unmarshal(req.Body, &rule); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
			}
			// Always ignore caller-supplied server-owned fields.
			rule.ID = ""
			rule.CreatedAt = time.Time{}
			rule.UpdatedAt = time.Time{}
			orgID, spaceID, spaceSlug, err := resolveCreateTenantScope(req.Principal, rule.OrgID, rule.SpaceID, rule.SpaceSlug)
			if err != nil {
				return mapMeetingErr(err), nil
			}
			rule.OrgID = orgID
			rule.SpaceID = spaceID
			rule.SpaceSlug = spaceSlug
			created, err := p.store.CreateRule(ctx, rule)
			if err != nil {
				return mapMeetingErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusCreated, created), nil
		}
	}

	// PATCH/DELETE /rules/{id}
	if len(segs) == 2 && segs[0] == "rules" {
		ruleID := segs[1]
		switch method {
		case http.MethodGet:
			r, err := p.loadAuthorizedRule(ctx, req.Principal, ruleID, accessRead)
			if err != nil {
				return mapMeetingErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusOK, r), nil
		case http.MethodPatch, http.MethodPut:
			if _, err := p.loadAuthorizedRule(ctx, req.Principal, ruleID, accessWrite); err != nil {
				return mapMeetingErr(err), nil
			}
			var in UpdateRuleInput
			if err := json.Unmarshal(req.Body, &in); err != nil {
				return suitekit.HTTPError(http.StatusBadRequest, "invalid_json", err.Error()), nil
			}
			updated, err := p.store.UpdateRule(ctx, ruleID, in)
			if err != nil {
				return mapMeetingErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusOK, updated), nil
		case http.MethodDelete:
			if _, err := p.loadAuthorizedRule(ctx, req.Principal, ruleID, accessWrite); err != nil {
				return mapMeetingErr(err), nil
			}
			if err := p.store.DeleteRule(ctx, ruleID); err != nil {
				return mapMeetingErr(err), nil
			}
			return wireclient.JSONResponse(http.StatusOK, map[string]any{"deleted": true, "id": ruleID}), nil
		}
	}

	return suitekit.HTTPError(http.StatusNotFound, "not_found", fmt.Sprintf("route %s %s not found", method, req.Path)), nil
}

func renderMeetingExport(mt Meeting, rawFormat string) (content, contentType, filename string, err error) {
	switch strings.ToLower(strings.TrimSpace(rawFormat)) {
	case "", "md", "markdown":
		return ExportMarkdown(mt), "text/markdown; charset=utf-8", sanitizeExportFilename(mt.Title, "md"), nil
	case "srt":
		return ExportSRT(mt), "application/x-subrip; charset=utf-8", sanitizeExportFilename(mt.Title, "srt"), nil
	case "vtt":
		return ExportVTT(mt), "text/vtt; charset=utf-8", sanitizeExportFilename(mt.Title, "vtt"), nil
	case "json":
		out, jErr := ExportJSON(mt)
		if jErr != nil {
			return "", "", "", jErr
		}
		return out, "application/json; charset=utf-8", sanitizeExportFilename(mt.Title, "json"), nil
	default:
		return "", "", "", fmt.Errorf("%w: unsupported export format %q (expected md|srt|vtt|json)", ErrInvalidInput, rawFormat)
	}
}

func mapMeetingErr(err error) wireclient.HTTPInvokeResult {
	switch {
	case errors.Is(err, ErrUnauthorized):
		return suitekit.HTTPError(http.StatusUnauthorized, "unauthorized", err.Error())
	case errors.Is(err, ErrVoiceprintForbidden):
		return suitekit.HTTPError(http.StatusForbidden, "MEETINGS_VOICEPRINT_FORBIDDEN", err.Error())
	case errors.Is(err, ErrForbidden), errors.Is(err, ErrVoiceprintAccessDenied), errors.Is(err, ErrPersonalIsolationRequired):
		return suitekit.HTTPError(http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, ErrNotFound):
		return suitekit.HTTPError(http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, ErrConflict):
		return suitekit.HTTPError(http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, ErrEvidenceQuoteMismatch):
		return suitekit.HTTPError(http.StatusUnprocessableEntity, "MEETINGS_EVIDENCE_MISMATCH", err.Error())
	case errors.Is(err, ErrEvidenceRawBurned):
		return suitekit.HTTPError(http.StatusGone, "MEETINGS_RAW_BURNED", err.Error())
	case errors.Is(err, ErrRawPurged):
		return suitekit.HTTPError(http.StatusGone, "raw_purged", err.Error())
	case errors.Is(err, ErrInvalidInput), errors.Is(err, ErrConsentRequired), errors.Is(err, ErrUnsafeServiceURL):
		return suitekit.HTTPError(http.StatusBadRequest, "invalid_input", err.Error())
	case errors.Is(err, ErrASRNotConfigured), errors.Is(err, ErrHostTicketUnavailable), errors.Is(err, ErrHostPushUnavailable), errors.Is(err, ErrHostApprovalUnavailable):
		return suitekit.HTTPError(http.StatusServiceUnavailable, "service_unavailable", err.Error())
	case errors.Is(err, ErrASRFailed):
		return suitekit.HTTPError(http.StatusBadGateway, "asr_failed", err.Error())
	default:
		return suitekit.HTTPError(http.StatusInternalServerError, "internal_error", err.Error())
	}
}
