package meetings

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

const (
	// ApprovalKindMeetingActionProposal is the canonical Layer 1 core/approvals kind for
	// meeting-evidence-backed Open Enterprise Ontology action proposals (ADR-0011 Step 3).
	ApprovalKindMeetingActionProposal = "meetings.action_proposal"

	// Action proposal lifecycle statuses.
	ProposalStatusDraft           = "draft"
	ProposalStatusPendingApproval = "pending_approval"
	ProposalStatusApproved        = "approved"
	ProposalStatusExecuted        = "executed"
	ProposalStatusRejected        = "rejected"
	ProposalStatusFailed          = "failed"

	// Default 15-second raw audio playback clip window embedded in HITL approval preview cards.
	DefaultProposalPlaybackWindowMS int64 = 15_000
)

// MeetingActionProposal maps to `meeting_action_proposals`.
type MeetingActionProposal struct {
	ID                string         `json:"id"`
	OrgID             string         `json:"org_id"`
	SpaceID           string         `json:"space_id"`
	SpaceSlug         string         `json:"space_slug,omitempty"`
	MeetingID         string         `json:"meeting_id"`
	CreatedBy         string         `json:"created_by,omitempty"`
	DecidedBy         string         `json:"decided_by,omitempty"`
	Title             string         `json:"title"`
	Summary           string         `json:"summary"`
	EvidenceURI       string         `json:"evidence_uri"`
	EvidenceStartMS   int64          `json:"evidence_start_ms"`
	EvidenceEndMS     int64          `json:"evidence_end_ms"`
	PlaybackStartMS   int64          `json:"playback_start_ms"`
	PlaybackEndMS     int64          `json:"playback_end_ms"`
	PlaybackAnchorURI string         `json:"playback_anchor_uri"`
	AudioRangeURL     string         `json:"audio_range_url"`
	ActionURI         string         `json:"action_uri"`
	RiskLevel         string         `json:"risk_level"`
	Payload           map[string]any `json:"payload"`
	ToneCard          map[string]any `json:"tone_card,omitempty"`
	ApprovalID        string         `json:"approval_id,omitempty"`
	Status            string         `json:"status"`
	ExecutionResult   map[string]any `json:"execution_result,omitempty"`
	ErrorMessage      string         `json:"error_message,omitempty"`
	DecidedAt         *time.Time     `json:"decided_at,omitempty"`
	ExecutedAt        *time.Time     `json:"executed_at,omitempty"`
	CreatedAt         time.Time      `json:"created_at"`
	UpdatedAt         time.Time      `json:"updated_at"`
}

// CreateActionProposalInput configures creating a millisecond-evidence-backed Ontology action proposal.
type CreateActionProposalInput struct {
	Title       string         `json:"title,omitempty"`
	Summary     string         `json:"summary,omitempty"`
	EvidenceURI string         `json:"evidence_uri"`
	ActionURI   string         `json:"action_uri"`
	RiskLevel   string         `json:"risk_level,omitempty"`
	Payload     map[string]any `json:"payload,omitempty"`
	Draft       bool           `json:"draft,omitempty"`
}

// DecideActionProposalInput approves or rejects a pending meeting action proposal.
type DecideActionProposalInput struct {
	Decision string `json:"decision"` // approved | rejected
	Note     string `json:"note,omitempty"`
}

// ParsedEvidenceAnchor holds validated millisecond coordinates extracted from an evidence_uri.
type ParsedEvidenceAnchor struct {
	CanonicalURI string
	SpaceSlug    string
	MeetingID    string
	StartMS      int64
	EndMS        int64
}

// HostApprovalCreateRequest is sent to host L1 core/approvals when submitting a non-draft proposal.
type HostApprovalCreateRequest struct {
	OrgID          string          `json:"org_id"`
	SpaceID        string          `json:"space_id"`
	SpaceSlug      string          `json:"space_slug"`
	Kind           string          `json:"kind"`
	ProposalID     string          `json:"proposal_id"`
	MeetingID      string          `json:"meeting_id"`
	Title          string          `json:"title"`
	Summary        string          `json:"summary"`
	RiskLevel      string          `json:"risk_level"`
	ActionURI      string          `json:"action_uri"`
	EvidenceURI    string          `json:"evidence_uri"`
	PlaybackAnchor string          `json:"playback_anchor"`
	RequestedBy    string          `json:"requested_by"`
	ContextSummary json.RawMessage `json:"context_summary"`
	Payload        json.RawMessage `json:"payload"`
	AuthHeaders    map[string]string `json:"-"`
}

// HostApprovalReceipt is returned by host L1 core/approvals upon creating an approval request.
type HostApprovalReceipt struct {
	ApprovalID string `json:"approval_id"`
	Status     string `json:"status,omitempty"`
}

// HostOntologyExecuteRequest executes an approved Ontology action on the host.
type HostOntologyExecuteRequest struct {
	OrgID       string         `json:"org_id"`
	SpaceID     string         `json:"space_id"`
	SpaceSlug   string         `json:"space_slug"`
	ProposalID  string         `json:"proposal_id"`
	MeetingID   string         `json:"meeting_id"`
	ActionURI   string         `json:"action_uri"`
	EvidenceURI string         `json:"evidence_uri"`
	Payload     map[string]any `json:"payload"`
	ActorUserID string         `json:"actor_user_id"`
	ApprovalID  string         `json:"approval_id"`
}

// HostOntologyExecuteResult captures the host Ontology action execution result.
type HostOntologyExecuteResult struct {
	ExecutionID string         `json:"execution_id,omitempty"`
	Status      string         `json:"status"` // executed | failed | rejected
	Output      map[string]any `json:"output,omitempty"`
	Error       string         `json:"error,omitempty"`
}

// HostApprovalClient abstracts optional host L1 approvals + Ontology action execution bridges.
type HostApprovalClient interface {
	CreateApproval(ctx context.Context, req HostApprovalCreateRequest) (*HostApprovalReceipt, error)
	ExecuteOntologyAction(ctx context.Context, req HostOntologyExecuteRequest) (*HostOntologyExecuteResult, error)
}

// HTTPHostApprovalClient talks to fdbased's L1 approvals & ontology execution HTTP endpoints.
type HTTPHostApprovalClient struct {
	BaseURL    string
	Token      string
	HTTPClient *http.Client
}

func (c *HTTPHostApprovalClient) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return newSafeHTTPClient(20 * time.Second)
}

func (c *HTTPHostApprovalClient) CreateApproval(ctx context.Context, req HostApprovalCreateRequest) (*HostApprovalReceipt, error) {
	base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if base == "" {
		return nil, fmt.Errorf("%w: host base URL not configured", ErrHostApprovalUnavailable)
	}
	if _, err := suitekit.ValidateHTTPServiceURL(base, "vfs_base_url"); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsafeServiceURL, err)
	}
	body, err := json.Marshal(map[string]any{
		"kind":            ApprovalKindMeetingActionProposal,
		"space_id":        req.SpaceID,
		"title":           req.Title,
		"summary":         req.Summary,
		"risk_level":      req.RiskLevel,
		"subject_uri":     req.EvidenceURI,
		"context_summary": req.ContextSummary,
		"payload":         req.Payload,
	})
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v1/approvals", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	applyHostAuthHeaders(httpReq, req.AuthHeaders, c.Token)
	resp, err := c.httpClient().Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("%w: create approval failed: %v", ErrHostApprovalUnavailable, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%w: host approval HTTP %d: %s", ErrHostApprovalUnavailable, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		ID         string `json:"id"`
		ApprovalID string `json:"approval_id"`
		Status     string `json:"status"`
	}
	_ = json.Unmarshal(raw, &out)
	return &HostApprovalReceipt{
		ApprovalID: firstNonEmpty(out.ApprovalID, out.ID),
		Status:     out.Status,
	}, nil
}

func (c *HTTPHostApprovalClient) ExecuteOntologyAction(ctx context.Context, req HostOntologyExecuteRequest) (*HostOntologyExecuteResult, error) {
	base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if base == "" {
		return nil, fmt.Errorf("%w: host base URL not configured", ErrHostApprovalUnavailable)
	}
	if _, err := suitekit.ValidateHTTPServiceURL(base, "vfs_base_url"); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsafeServiceURL, err)
	}
	body, err := json.Marshal(map[string]any{
		"space_id":     req.SpaceID,
		"action_uri":   req.ActionURI,
		"evidence_uri": req.EvidenceURI,
		"approval_id":  req.ApprovalID,
		"params":       req.Payload,
	})
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v1/ontology/actions/execute", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	applyHostAuthHeaders(httpReq, nil, c.Token)
	resp, err := c.httpClient().Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("%w: execute ontology action failed: %v", ErrHostApprovalUnavailable, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%w: ontology action HTTP %d: %s", ErrHostApprovalUnavailable, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var res HostOntologyExecuteResult
	_ = json.Unmarshal(raw, &res)
	if res.Status == "" {
		res.Status = "executed"
	}
	return &res, nil
}

// ParseAndValidateEvidenceURI strictly validates that rawURI points to expectedMeetingID
// using canonical `#t=<start_ms>-<end_ms>` millisecond coordinates within the meeting's bounds.
func ParseAndValidateEvidenceURI(rawURI, expectedMeetingID, expectedSpaceSlug string, durationSec int) (*ParsedEvidenceAnchor, error) {
	trimmed := strings.TrimSpace(rawURI)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: evidence_uri is required", ErrInvalidInput)
	}
	basePart, frag, hasFrag := strings.Cut(trimmed, "#")
	if !hasFrag || !strings.HasPrefix(frag, "t=") {
		return nil, fmt.Errorf("%w: evidence_uri must include #t=<start_ms>-<end_ms> anchor", ErrInvalidInput)
	}

	parsedURI, err := extsdk.ParseURI(basePart)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid evidence_uri base: %v", ErrInvalidInput, err)
	}
	switch parsedURI.Provider {
	case "ext:" + DefaultSlug, DefaultSlug, "ext:meetings", "meetings":
	default:
		return nil, fmt.Errorf("%w: evidence_uri provider must be ext:%s, got %q", ErrInvalidInput, DefaultSlug, parsedURI.Provider)
	}
	if parsedURI.Kind != "meeting" {
		return nil, fmt.Errorf("%w: evidence_uri kind must be meeting, got %q", ErrInvalidInput, parsedURI.Kind)
	}
	if strings.TrimSpace(parsedURI.ResourceID) != strings.TrimSpace(expectedMeetingID) {
		return nil, fmt.Errorf("%w: evidence_uri meeting_id %q does not match target meeting %q", ErrInvalidInput, parsedURI.ResourceID, expectedMeetingID)
	}
	if sp := strings.TrimSpace(expectedSpaceSlug); sp != "" && !strings.EqualFold(parsedURI.Space, sp) {
		return nil, fmt.Errorf("%w: evidence_uri space %q does not match meeting space %q", ErrInvalidInput, parsedURI.Space, sp)
	}

	rangeStr := strings.TrimPrefix(frag, "t=")
	startStr, endStr, hasDash := strings.Cut(rangeStr, "-")
	if !hasDash || strings.TrimSpace(startStr) == "" || strings.TrimSpace(endStr) == "" {
		return nil, fmt.Errorf("%w: evidence_uri anchor must be #t=<start_ms>-<end_ms>", ErrInvalidInput)
	}
	startMS, err := parseNonNegInt64(startStr)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid evidence start_ms %q", ErrInvalidInput, startStr)
	}
	endMS, err := parseNonNegInt64(endStr)
	if err != nil || endMS <= startMS {
		return nil, fmt.Errorf("%w: evidence end_ms must be > start_ms (%d..%d)", ErrInvalidInput, startMS, endMS)
	}
	if durationSec > 0 {
		maxMS := int64(durationSec)*1000 + 5000
		if startMS > maxMS {
			return nil, fmt.Errorf("%w: evidence start_ms %d exceeds meeting duration (%d ms)", ErrInvalidInput, startMS, int64(durationSec)*1000)
		}
	}

	slug := firstNonEmpty(strings.TrimSpace(expectedSpaceSlug), parsedURI.Space)
	return &ParsedEvidenceAnchor{
		CanonicalURI: BuildCanonicalEvidenceURI(slug, expectedMeetingID, startMS, endMS),
		SpaceSlug:    slug,
		MeetingID:    expectedMeetingID,
		StartMS:      startMS,
		EndMS:        endMS,
	}, nil
}

func parseNonNegInt64(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, ErrInvalidInput
	}
	var v int64
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, ErrInvalidInput
		}
		v = v*10 + int64(c-'0')
	}
	return v, nil
}

// Compute15sPlaybackWindow expands an evidence interval [startMS, endMS] into a 15-second
// raw audio preview window centered around the evidence.
func Compute15sPlaybackWindow(startMS, endMS int64, durationSec int) (playStart, playEnd int64) {
	if startMS < 0 {
		startMS = 0
	}
	if endMS < startMS {
		endMS = startMS
	}
	span := endMS - startMS
	if span >= DefaultProposalPlaybackWindowMS {
		playStart = startMS
		playEnd = endMS
	} else {
		pad := (DefaultProposalPlaybackWindowMS - span) / 2
		playStart = startMS - pad
		if playStart < 0 {
			playStart = 0
		}
		playEnd = playStart + DefaultProposalPlaybackWindowMS
	}
	if durationSec > 0 {
		maxMS := int64(durationSec) * 1000
		if playEnd > maxMS && maxMS > playStart {
			playEnd = maxMS
		}
	}
	if playEnd < endMS {
		playEnd = endMS
	}
	return playStart, playEnd
}

// BuildApprovalPreviewToneCard builds a validated L1 Tone Blocks IR (`tone.blocks/v1`)
// `ApprovalActionCard` payload carrying the action URI, millisecond evidence anchor,
// 15-second raw audio playback window, and verbatim quote excerpt.
func BuildApprovalPreviewToneCard(
	proposalID, meetingID, title, summary, actionURI, evidenceURI, playbackAnchorURI, audioRangeURL, quoteExcerpt, riskLevel string,
	playStartMS, playEndMS int64,
	payload map[string]any,
) (map[string]any, json.RawMessage) {
	safeTitle := sanitizeToneText(firstNonEmpty(title, "Meeting Action Proposal"))
	safeSummary := sanitizeToneText(summary)
	safeExcerpt := sanitizeToneText(quoteExcerpt)
	card := map[string]any{
		"schema_version": extsdk.ToneBlocksSchemaVersionV1,
		"root": map[string]any{
			"id":    "meeting_action_proposal_" + strings.ReplaceAll(proposalID, "-", ""),
			"type":  "ApprovalActionCard",
			"title": safeTitle,
			"props": map[string]any{
				"proposal_id":         proposalID,
				"meeting_id":          meetingID,
				"summary":             safeSummary,
				"risk_level":          riskLevel,
				"action_uri":          actionURI,
				"evidence_uri":        evidenceURI,
				"playback_anchor_uri": playbackAnchorURI,
				"audio_range_url":     audioRangeURL,
				"playback_start_ms":   playStartMS,
				"playback_end_ms":     playEndMS,
				"playback_window_sec": 15,
				"quote_excerpt":       safeExcerpt,
				"payload_preview":     payload,
			},
		},
	}
	raw, _ := json.Marshal(card)
	return card, raw
}

func sanitizeToneText(s string) string {
	return strings.NewReplacer("<", " ", ">", " ").Replace(strings.TrimSpace(s))
}

func extractEvidenceExcerpt(m *Meeting, startMS, endMS int64) string {
	if m == nil || len(m.Segments) == 0 {
		return ""
	}
	var parts []string
	for _, seg := range m.Segments {
		if seg.EndMS >= startMS && seg.StartMS <= endMS {
			spk := firstNonEmpty(seg.SpeakerName, seg.Speaker, seg.SpeakerID)
			if spk != "" {
				parts = append(parts, fmt.Sprintf("[%s] %s: %s", seg.Timestamp, spk, seg.Text))
			} else {
				parts = append(parts, fmt.Sprintf("[%s] %s", seg.Timestamp, seg.Text))
			}
			if len(parts) >= 4 {
				break
			}
		}
	}
	return clipRunesSimple(strings.Join(parts, " "), 360)
}

func normalizeProposalRiskLevel(raw string) (string, error) {
	r := strings.ToLower(strings.TrimSpace(raw))
	if r == "" {
		return "high", nil
	}
	switch r {
	case "low", "medium", "high", "critical":
		return r, nil
	default:
		return "", fmt.Errorf("%w: invalid risk_level %q (expected low|medium|high|critical)", ErrInvalidInput, raw)
	}
}

func hydrateActionProposalDerived(p *MeetingActionProposal) {
	if p == nil {
		return
	}
	if p.Payload == nil {
		p.Payload = map[string]any{}
	}
	slug := firstNonEmpty(p.SpaceSlug, "default")
	p.PlaybackAnchorURI = BuildCanonicalEvidenceURI(slug, p.MeetingID, p.PlaybackStartMS, p.PlaybackEndMS)
	p.AudioRangeURL = fmt.Sprintf("/api/v1/ext/routes/%s/meetings/%s/audio/ticket?start_ms=%d&end_ms=%d", DefaultSlug, p.MeetingID, p.PlaybackStartMS, p.PlaybackEndMS)
}

// CreateActionProposal validates millisecond evidence anchor & Ontology action_uri,
// persists `meeting_action_proposals`, and creates a Tone IR ApprovalActionCard + HITL approval request.
func (p *Plugin) CreateActionProposal(ctx context.Context, principal extsdk.Principal, meetingID string, in CreateActionProposalInput, authHeaders map[string]string) (*MeetingActionProposal, error) {
	mt, err := p.loadAuthorizedMeeting(ctx, principal, meetingID, accessWrite)
	if err != nil {
		return nil, err
	}

	anchor, err := ParseAndValidateEvidenceURI(in.EvidenceURI, mt.ID, mt.SpaceSlug, mt.DurationSec)
	if err != nil {
		return nil, err
	}
	parsedAction, err := extsdk.ParseActionURI(strings.TrimSpace(in.ActionURI))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	actionURI := parsedAction.String()

	riskLevel, err := normalizeProposalRiskLevel(in.RiskLevel)
	if err != nil {
		return nil, err
	}

	payload := in.Payload
	if payload == nil {
		payload = map[string]any{}
	}

	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = fmt.Sprintf("Meeting Action: %s.%s", parsedAction.Namespace, parsedAction.ActionType)
	}
	summary := strings.TrimSpace(in.Summary)
	excerpt := extractEvidenceExcerpt(mt, anchor.StartMS, anchor.EndMS)
	if summary == "" {
		if excerpt != "" {
			summary = fmt.Sprintf("Triggered from meeting %q: %s", mt.Title, excerpt)
		} else {
			summary = fmt.Sprintf("Action %s proposed from meeting %q (%s).", actionURI, mt.Title, anchor.CanonicalURI)
		}
	}

	playStart, playEnd := Compute15sPlaybackWindow(anchor.StartMS, anchor.EndMS, mt.DurationSec)
	playbackAnchorURI := BuildCanonicalEvidenceURI(anchor.SpaceSlug, mt.ID, playStart, playEnd)
	audioRangeURL := fmt.Sprintf("/api/v1/ext/routes/%s/meetings/%s/audio/ticket?start_ms=%d&end_ms=%d", DefaultSlug, mt.ID, playStart, playEnd)

	proposalID := suitekit.NewUUID()
	toneCardMap, _ := BuildApprovalPreviewToneCard(
		proposalID, mt.ID, title, summary, actionURI, anchor.CanonicalURI, playbackAnchorURI, audioRangeURL, excerpt, riskLevel,
		playStart, playEnd, payload,
	)

	status := ProposalStatusDraft
	approvalID := ""
	if !in.Draft {
		status = ProposalStatusPendingApproval
		if p.approvalClient != nil {
			ctxSummaryRaw, _ := json.Marshal(map[string]any{
				"title":               title,
				"summary":             summary,
				"risk_level":          riskLevel,
				"subject_uri":         anchor.CanonicalURI,
				"meeting_id":          mt.ID,
				"proposal_id":         proposalID,
				"action_uri":          actionURI,
				"evidence_uri":        anchor.CanonicalURI,
				"playback_anchor_uri": playbackAnchorURI,
				"audio_range_url":     audioRangeURL,
				"playback_start_ms":   playStart,
				"playback_end_ms":     playEnd,
			})
			apvPayloadRaw, _ := json.Marshal(map[string]any{
				"proposal_id":         proposalID,
				"meeting_id":          mt.ID,
				"action_uri":          actionURI,
				"evidence_uri":        anchor.CanonicalURI,
				"playback_anchor_uri": playbackAnchorURI,
				"audio_range_url":     audioRangeURL,
				"playback_start_ms":   playStart,
				"playback_end_ms":     playEnd,
				"quote_excerpt":       excerpt,
				"action_payload":      payload,
				"tone_card":           toneCardMap,
			})
			receipt, cErr := p.approvalClient.CreateApproval(ctx, HostApprovalCreateRequest{
				OrgID:          mt.OrgID,
				SpaceID:        mt.SpaceID,
				SpaceSlug:      anchor.SpaceSlug,
				Kind:           ApprovalKindMeetingActionProposal,
				ProposalID:     proposalID,
				MeetingID:      mt.ID,
				Title:          title,
				Summary:        summary,
				RiskLevel:      riskLevel,
				ActionURI:      actionURI,
				EvidenceURI:    anchor.CanonicalURI,
				PlaybackAnchor: playbackAnchorURI,
				RequestedBy:    principal.UserID,
				ContextSummary: ctxSummaryRaw,
				Payload:        apvPayloadRaw,
				AuthHeaders:    authHeaders,
			})
			if cErr != nil {
				return nil, cErr
			}
			if receipt != nil && strings.TrimSpace(receipt.ApprovalID) != "" {
				approvalID = strings.TrimSpace(receipt.ApprovalID)
			}
		}
		if approvalID == "" {
			approvalID = suitekit.NewUUID()
		}
	}

	now := p.now().UTC()
	prop := MeetingActionProposal{
		ID:                proposalID,
		OrgID:             mt.OrgID,
		SpaceID:           mt.SpaceID,
		SpaceSlug:         anchor.SpaceSlug,
		MeetingID:         mt.ID,
		CreatedBy:         principal.UserID,
		Title:             title,
		Summary:           summary,
		EvidenceURI:       anchor.CanonicalURI,
		EvidenceStartMS:   anchor.StartMS,
		EvidenceEndMS:     anchor.EndMS,
		PlaybackStartMS:   playStart,
		PlaybackEndMS:     playEnd,
		PlaybackAnchorURI: playbackAnchorURI,
		AudioRangeURL:     audioRangeURL,
		ActionURI:         actionURI,
		RiskLevel:         riskLevel,
		Payload:           payload,
		ToneCard:          toneCardMap,
		ApprovalID:        approvalID,
		Status:            status,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	return p.store.CreateActionProposal(ctx, prop)
}

// ListActionProposals lists action proposals for a meeting with read ACL check.
func (p *Plugin) ListActionProposals(ctx context.Context, principal extsdk.Principal, meetingID string) ([]MeetingActionProposal, error) {
	mt, err := p.loadAuthorizedMeeting(ctx, principal, meetingID, accessRead)
	if err != nil {
		return nil, err
	}
	return p.store.ListActionProposals(ctx, mt.ID, mt.SpaceSlug)
}

// DecideActionProposal processes an explicit HITL approval/rejection decision for a pending proposal
// with atomic `pending_approval` claim semantics (never double-executes).
func (p *Plugin) DecideActionProposal(ctx context.Context, principal extsdk.Principal, meetingID, proposalID string, in DecideActionProposalInput) (*MeetingActionProposal, error) {
	mt, err := p.loadAuthorizedMeeting(ctx, principal, meetingID, accessWrite)
	if err != nil {
		return nil, err
	}
	decision := strings.ToLower(strings.TrimSpace(in.Decision))
	if decision != ProposalStatusApproved && decision != ProposalStatusRejected {
		return nil, fmt.Errorf("%w: decision must be approved or rejected", ErrInvalidInput)
	}
	existing, err := p.store.GetActionProposal(ctx, proposalID)
	if err != nil {
		return nil, err
	}
	if existing.MeetingID != mt.ID || !strings.EqualFold(existing.OrgID, mt.OrgID) {
		return nil, ErrNotFound
	}
	if existing.Status != ProposalStatusPendingApproval {
		return nil, fmt.Errorf("%w: proposal is in status %q, expected pending_approval", ErrConflict, existing.Status)
	}
	if err := p.handleApprovalDecision(ctx, existing.ApprovalID, mt.SpaceID, decision, principal.UserID, strings.TrimSpace(in.Note), p.now().UTC()); err != nil {
		return nil, err
	}
	return p.store.GetActionProposal(ctx, proposalID)
}

// handleApprovalDecision atomically claims a pending_approval proposal by approval_id and
// executes the Ontology action (if approved and approvalClient is configured).
func (p *Plugin) handleApprovalDecision(ctx context.Context, approvalID, spaceID, decision, actorID, note string, decidedAt time.Time) error {
	approvalID = strings.TrimSpace(approvalID)
	if approvalID == "" {
		return nil
	}
	targetStatus := ProposalStatusRejected
	if strings.EqualFold(strings.TrimSpace(decision), "approved") {
		if strings.TrimSpace(actorID) == "" {
			return fmt.Errorf("%w: approved event missing actor_id", ErrInvalidInput)
		}
		targetStatus = ProposalStatusApproved
	}
	errMsg := ""
	if targetStatus == ProposalStatusRejected {
		errMsg = firstNonEmpty(note, "approval "+decision)
	}
	claimed, ok, err := p.store.ClaimPendingProposalByApproval(ctx, approvalID, spaceID, targetStatus, actorID, errMsg, decidedAt)
	if err != nil || !ok {
		return err
	}
	if targetStatus != ProposalStatusApproved {
		return nil
	}

	if p.approvalClient == nil {
		return p.store.CompleteActionProposal(ctx, claimed.ID, ProposalStatusExecuted, map[string]any{
			"status":     "executed",
			"action_uri": claimed.ActionURI,
			"mode":       "sidecar_recorded",
		}, "", p.now().UTC())
	}

	execRes, execErr := p.approvalClient.ExecuteOntologyAction(ctx, HostOntologyExecuteRequest{
		OrgID:       claimed.OrgID,
		SpaceID:     claimed.SpaceID,
		SpaceSlug:   claimed.SpaceSlug,
		ProposalID:  claimed.ID,
		MeetingID:   claimed.MeetingID,
		ActionURI:   claimed.ActionURI,
		EvidenceURI: claimed.EvidenceURI,
		Payload:     claimed.Payload,
		ActorUserID: strings.TrimSpace(actorID),
		ApprovalID:  approvalID,
	})
	if execErr != nil {
		return p.store.CompleteActionProposal(ctx, claimed.ID, ProposalStatusFailed, nil, execErr.Error(), p.now().UTC())
	}
	resMap := map[string]any{}
	if execRes != nil {
		if b, mErr := json.Marshal(execRes); mErr == nil {
			_ = json.Unmarshal(b, &resMap)
		}
		if execRes.Status == "failed" || execRes.Status == "rejected" {
			return p.store.CompleteActionProposal(ctx, claimed.ID, ProposalStatusFailed, resMap, firstNonEmpty(execRes.Error, "ontology action "+execRes.Status), p.now().UTC())
		}
	}
	return p.store.CompleteActionProposal(ctx, claimed.ID, ProposalStatusExecuted, resMap, "", p.now().UTC())
}
