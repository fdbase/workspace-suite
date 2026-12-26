package meetings

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

// RetrievalState is the canonical 7-state honest retrieval enum (ADR-0011 Step 3).
type RetrievalState string

const (
	RetrievalStateAnsweredExact        RetrievalState = "answered_exact"
	RetrievalStateAnsweredPartial      RetrievalState = "answered_partial"
	RetrievalStateAmbiguousConflict    RetrievalState = "ambiguous_conflict"
	RetrievalStateProcessingPending    RetrievalState = "processing_pending"
	RetrievalStateRawBurned            RetrievalState = "raw_burned"
	RetrievalStatePermissionRestricted RetrievalState = "permission_restricted"
	RetrievalStateNoCoverage           RetrievalState = "no_coverage"

	TargetKindOntologyObject = "ontology_object"
	TargetKindOntologyAction = "ontology_action"
	TargetKindApprovalCard   = "approval_card"

	EvidenceLinkStatusPendingApproval = "pending_approval"
	EvidenceLinkStatusCommitted       = "committed"
	EvidenceLinkStatusRejected        = "rejected"

	evidenceVerifyTimeToleranceMS = int64(1500)
)

// AllRetrievalStates returns the 7 canonical retrieval states in specification order.
func AllRetrievalStates() []RetrievalState {
	return []RetrievalState{
		RetrievalStateAnsweredExact,
		RetrievalStateAnsweredPartial,
		RetrievalStateAmbiguousConflict,
		RetrievalStateProcessingPending,
		RetrievalStateRawBurned,
		RetrievalStatePermissionRestricted,
		RetrievalStateNoCoverage,
	}
}

// MeetingEvidenceAnchor is a verifiable millisecond-precision quote anchor pointing into a meeting transcript.
type MeetingEvidenceAnchor struct {
	MeetingID    string  `json:"meeting_id"`
	MeetingTitle string  `json:"meeting_title"`
	SegmentIdx   int     `json:"segment_idx"`
	StartMS      int64   `json:"start_ms"`
	EndMS        int64   `json:"end_ms"`
	Speaker      string  `json:"speaker"`
	Quote        string  `json:"quote"`
	DeepLink     string  `json:"deep_link"`
	Confidence   float64 `json:"confidence"`
}

// FormatEvidenceDeepLink builds the canonical millisecond deep link `fdbase://meetings/{meeting_id}#t={start_ms}-{end_ms}`.
func FormatEvidenceDeepLink(meetingID string, startMS, endMS int64) string {
	if startMS < 0 {
		startMS = 0
	}
	if endMS < startMS {
		endMS = startMS
	}
	return fmt.Sprintf("fdbase://meetings/%s#t=%d-%d", strings.TrimSpace(meetingID), startMS, endMS)
}

// HonestSearchCoverage reports transparent search scope & gap metadata.
type HonestSearchCoverage struct {
	SearchedMeetingsCount int      `json:"searched_meetings_count"`
	MatchedMeetingsCount  int      `json:"matched_meetings_count"`
	PendingMeetingsCount  int      `json:"pending_meetings_count,omitempty"`
	BurnedMeetingsCount   int      `json:"burned_meetings_count,omitempty"`
	CoverageGaps          []string `json:"coverage_gaps,omitempty"`
}

// EvidenceConflictPair records two conflicting millisecond evidence anchors for human adjudication.
type EvidenceConflictPair struct {
	Reason  string                `json:"reason"`
	AnchorA MeetingEvidenceAnchor `json:"anchor_a"`
	AnchorB MeetingEvidenceAnchor `json:"anchor_b"`
}

// MeetingEvidenceLink maps to app_workspace_meetings.meeting_evidence_links.
type MeetingEvidenceLink struct {
	ID          string         `json:"id"`
	OrgID       string         `json:"org_id"`
	SpaceID     string         `json:"space_id"`
	MeetingID   string         `json:"meeting_id"`
	SegmentIdx  int            `json:"segment_idx"`
	StartMS     int64          `json:"start_ms"`
	EndMS       int64          `json:"end_ms"`
	Speaker     string         `json:"speaker"`
	Quote       string         `json:"quote"`
	DeepLink    string         `json:"deep_link"`
	TargetKind  string         `json:"target_kind"` // ontology_object | ontology_action | approval_card
	TargetType  string         `json:"target_type"`
	TargetID    string         `json:"target_id,omitempty"`
	ApprovalID  string         `json:"approval_id,omitempty"`
	PayloadJSON map[string]any `json:"payload_json"`
	Status      string         `json:"status"` // pending_approval | committed | rejected
	CreatedBy   string         `json:"created_by,omitempty"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
}

// ProposeEvidenceActionInput configures an evidence-backed Ontology action or L1 HITL approval proposal.
type ProposeEvidenceActionInput struct {
	SegmentIdx  int            `json:"segment_idx,omitempty"`
	StartMS     int64          `json:"start_ms"`
	EndMS       int64          `json:"end_ms"`
	Speaker     string         `json:"speaker,omitempty"`
	Quote       string         `json:"quote"`
	Namespace   string         `json:"namespace,omitempty"`
	TargetKind  string         `json:"target_kind,omitempty"`
	TargetType  string         `json:"target_type"`
	TargetID    string         `json:"target_id,omitempty"`
	RiskLevel   string         `json:"risk_level,omitempty"`
	Title       string         `json:"title,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
	RequireHITL *bool          `json:"require_hitl,omitempty"`
	ActorType   string         `json:"-"` // "user" | "agent" (agent ALWAYS forces HITL)
}

// ProposeEvidenceActionResult returns the persisted evidence link and HITL approval metadata.
type ProposeEvidenceActionResult struct {
	Link       MeetingEvidenceLink `json:"link"`
	ApprovalID string              `json:"approval_id,omitempty"`
	Status     string              `json:"status"`
	DeepLink   string              `json:"deep_link"`
}

var (
	evidenceNumericRe     = regexp.MustCompile(`\b\d+(?:\.\d+)?(?:\s*(?:%|ms|s|min|h|k|m|b|万|亿|元|美元|天|周|月))?\b`)
	evidenceNegationWords = []string{"not ", "no ", "cancel", "reject", "postpone", "delay", "never", "不", "取消", "拒绝", "推迟", "延期", "否决"}
)

func enrichHonestSearchResult(searched []Meeting, res *HonestSearchResult) *HonestSearchResult {
	if res == nil {
		return nil
	}
	anchors := make([]MeetingEvidenceAnchor, 0, len(res.Matches))
	matchedSet := make(map[string]struct{}, len(res.Matches))
	for idx, h := range res.Matches {
		matchedSet[h.MeetingID] = struct{}{}
		anchors = append(anchors, MeetingEvidenceAnchor{
			MeetingID:    h.MeetingID,
			MeetingTitle: h.MeetingTitle,
			SegmentIdx:   idx,
			StartMS:      h.StartMS,
			EndMS:        h.EndMS,
			Speaker:      h.Speaker,
			Quote:        h.Text,
			DeepLink:     FormatEvidenceDeepLink(h.MeetingID, h.StartMS, h.EndMS),
			Confidence:   0.92,
		})
	}
	conflicts := detectEvidenceConflicts(anchors)

	pendingCount := 0
	burnedCount := 0
	gaps := make([]string, 0, len(res.MissingIntervals))
	for _, mi := range res.MissingIntervals {
		gaps = append(gaps, fmt.Sprintf("missing coverage %d..%d (%s)", mi.StartUTCMS, mi.EndUTCMS, mi.Reason))
	}
	lowQ := strings.ToLower(strings.TrimSpace(res.Query))
	for _, m := range searched {
		switch strings.ToLower(strings.TrimSpace(m.Status)) {
		case StatusUploaded, "queued", StatusTranscribing, StatusAnalyzing, "enhancing":
			pendingCount++
		}
		if m.RawPurgedAt != nil {
			hay := strings.ToLower(m.Title + " " + m.EnhancedMD + " " + m.UserNotesMD + " " + m.SummaryJSON.Overview)
			if lowQ == "" || strings.Contains(hay, lowQ) {
				burnedCount++
				gaps = append(gaps, fmt.Sprintf("meeting %q (%s) raw transcript burned under %s", m.Title, m.ID, m.RetentionPolicy))
			}
		}
	}

	switch {
	case res.Status == HonestStatusNoPermission || res.Status == HonestStatusPrivacyOff || res.Status == HonestStatusDisabled:
		res.RetrievalState = RetrievalStatePermissionRestricted
	case len(anchors) > 0 && len(conflicts) > 0:
		res.RetrievalState = RetrievalStateAmbiguousConflict
	case len(anchors) == 0 && burnedCount > 0:
		res.RetrievalState = RetrievalStateRawBurned
	case pendingCount > 0:
		res.RetrievalState = RetrievalStateProcessingPending
	case len(anchors) == 0:
		res.RetrievalState = RetrievalStateNoCoverage
	case res.Truncated || burnedCount > 0 || len(res.MissingIntervals) > 0:
		res.RetrievalState = RetrievalStateAnsweredPartial
	default:
		res.RetrievalState = RetrievalStateAnsweredExact
	}

	res.HonestReason = res.Message
	if strings.TrimSpace(res.HonestReason) == "" {
		res.HonestReason = fmt.Sprintf("retrieval_state=%s", res.RetrievalState)
	}
	res.SearchedMeetingsCount = len(searched)
	res.CoverageGaps = gaps
	res.Anchors = anchors
	res.ConflictPairs = conflicts
	res.Coverage = HonestSearchCoverage{
		SearchedMeetingsCount: len(searched),
		MatchedMeetingsCount:  len(matchedSet),
		PendingMeetingsCount:  pendingCount,
		BurnedMeetingsCount:   burnedCount,
		CoverageGaps:          gaps,
	}
	return res
}

func detectEvidenceConflicts(anchors []MeetingEvidenceAnchor) []EvidenceConflictPair {
	if len(anchors) < 2 {
		return nil
	}
	var conflicts []EvidenceConflictPair
	for i := 0; i < len(anchors) && len(conflicts) < 5; i++ {
		for j := i + 1; j < len(anchors) && len(conflicts) < 5; j++ {
			a, b := anchors[i], anchors[j]
			if a.MeetingID == b.MeetingID && a.SegmentIdx == b.SegmentIdx {
				continue
			}
			negA := containsEvidenceNegation(a.Quote)
			negB := containsEvidenceNegation(b.Quote)
			if negA != negB {
				conflicts = append(conflicts, EvidenceConflictPair{Reason: "conflicting_polarity", AnchorA: a, AnchorB: b})
				continue
			}
			numsA := evidenceNumericRe.FindAllString(strings.ToLower(a.Quote), -1)
			numsB := evidenceNumericRe.FindAllString(strings.ToLower(b.Quote), -1)
			if len(numsA) > 0 && len(numsB) > 0 && strings.Join(numsA, ",") != strings.Join(numsB, ",") {
				conflicts = append(conflicts, EvidenceConflictPair{Reason: "conflicting_numeric_values", AnchorA: a, AnchorB: b})
			}
		}
	}
	return conflicts
}

func containsEvidenceNegation(s string) bool {
	low := strings.ToLower(s)
	for _, w := range evidenceNegationWords {
		if strings.Contains(low, w) {
			return true
		}
	}
	return false
}

func isValidEvidenceTargetKind(kind string) bool {
	switch kind {
	case TargetKindOntologyObject, TargetKindOntologyAction, TargetKindApprovalCard:
		return true
	default:
		return false
	}
}

func normalizeQuoteForVerify(s string) string {
	var sb strings.Builder
	sb.Grow(len(s))
	prevSpace := true
	for _, r := range strings.TrimSpace(s) {
		if unicode.IsSpace(r) {
			if !prevSpace {
				sb.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		sb.WriteRune(unicode.ToLower(r))
		prevSpace = false
	}
	return strings.TrimSpace(sb.String())
}

func segmentOverlapsEvidenceWindow(segStart, segEnd, reqStart, reqEnd int64) bool {
	lo := reqStart - evidenceVerifyTimeToleranceMS
	if lo < 0 {
		lo = 0
	}
	hi := reqEnd + evidenceVerifyTimeToleranceMS
	if segEnd < segStart {
		segEnd = segStart
	}
	return segEnd >= lo && segStart <= hi
}

// VerifyEvidenceQuote enforces anti-hallucination: the submitted quote and [start_ms, end_ms]
// must exist verbatim (up to whitespace/case normalization) in the meeting's ground-truth segments
// or transcript_md, and the meeting must not have been burned under retention policy.
func VerifyEvidenceQuote(m *Meeting, segmentIdx int, startMS, endMS int64, quote string) (int, string, error) {
	if m == nil {
		return 0, "", fmt.Errorf("%w: meeting is required", ErrNotFound)
	}
	if m.RawPurgedAt != nil {
		return 0, "", fmt.Errorf("%w: meeting %s raw transcript burned at %s", ErrEvidenceRawBurned, m.ID, m.RawPurgedAt.UTC().Format(time.RFC3339))
	}
	if startMS < 0 || endMS < startMS {
		return 0, "", fmt.Errorf("%w: invalid timestamp range [%d, %d]", ErrInvalidInput, startMS, endMS)
	}
	normQuote := normalizeQuoteForVerify(quote)
	if normQuote == "" {
		return 0, "", fmt.Errorf("%w: quote is required", ErrInvalidInput)
	}

	segs := m.Segments
	if len(segs) == 0 && len(m.RawSegments) > 0 {
		segs = make([]TranscriptSegment, 0, len(m.RawSegments))
		for i, rs := range m.RawSegments {
			segs = append(segs, TranscriptSegment{
				ID:          fmt.Sprintf("raw_%d", i),
				SpeakerName: rs.Speaker,
				Speaker:     rs.Speaker,
				StartMS:     rs.StartMS,
				EndMS:       rs.EndMS,
				Text:        rs.Text,
			})
		}
	}
	if len(segs) > 0 {
		if segmentIdx >= 0 && segmentIdx < len(segs) {
			seg := segs[segmentIdx]
			if segmentOverlapsEvidenceWindow(seg.StartMS, seg.EndMS, startMS, endMS) &&
				strings.Contains(normalizeQuoteForVerify(seg.Text), normQuote) {
				return segmentIdx, firstNonEmpty(seg.SpeakerName, seg.Speaker, seg.SpeakerID), nil
			}
		}
		var concatBuf strings.Builder
		firstIdx := -1
		firstSpeaker := ""
		for i, seg := range segs {
			if !segmentOverlapsEvidenceWindow(seg.StartMS, seg.EndMS, startMS, endMS) {
				continue
			}
			normSeg := normalizeQuoteForVerify(seg.Text)
			if strings.Contains(normSeg, normQuote) {
				return i, firstNonEmpty(seg.SpeakerName, seg.Speaker, seg.SpeakerID), nil
			}
			if firstIdx < 0 {
				firstIdx = i
				firstSpeaker = firstNonEmpty(seg.SpeakerName, seg.Speaker, seg.SpeakerID)
			}
			if concatBuf.Len() > 0 {
				concatBuf.WriteByte(' ')
			}
			concatBuf.WriteString(normSeg)
		}
		if firstIdx >= 0 && strings.Contains(concatBuf.String(), normQuote) {
			return firstIdx, firstSpeaker, nil
		}
		return 0, "", fmt.Errorf("%w: quote not found within [%d, %d]ms of meeting %s transcript segments", ErrEvidenceQuoteMismatch, startMS, endMS, m.ID)
	}

	normTranscript := normalizeQuoteForVerify(m.TranscriptMD)
	if normTranscript == "" {
		return 0, "", fmt.Errorf("%w: meeting %s has no ground-truth transcript available for verification", ErrEvidenceQuoteMismatch, m.ID)
	}
	if !strings.Contains(normTranscript, normQuote) {
		return 0, "", fmt.Errorf("%w: quote not found in meeting %s transcript", ErrEvidenceQuoteMismatch, m.ID)
	}
	if segmentIdx < 0 {
		segmentIdx = 0
	}
	return segmentIdx, "", nil
}

// ProposeEvidenceAction verifies a millisecond quote anchor against the meeting transcript,
// enforces HITL (mandatory for AI agents and default for users), and persists a meeting_evidence_links row.
func (p *Plugin) ProposeEvidenceAction(ctx context.Context, principal extsdk.Principal, meetingID string, in ProposeEvidenceActionInput) (*ProposeEvidenceActionResult, error) {
	mt, err := p.loadAuthorizedMeeting(ctx, principal, meetingID, accessWrite)
	if err != nil {
		return nil, err
	}
	targetKind := strings.ToLower(strings.TrimSpace(in.TargetKind))
	if targetKind == "" {
		targetKind = TargetKindOntologyAction
	}
	if !isValidEvidenceTargetKind(targetKind) {
		return nil, fmt.Errorf("%w: unsupported target_kind %q", ErrInvalidInput, targetKind)
	}
	targetType := strings.TrimSpace(in.TargetType)
	if targetType == "" {
		return nil, fmt.Errorf("%w: target_type is required", ErrInvalidInput)
	}

	verifiedIdx, verifiedSpeaker, err := VerifyEvidenceQuote(mt, in.SegmentIdx, in.StartMS, in.EndMS, in.Quote)
	if err != nil {
		return nil, err
	}
	speaker := firstNonEmpty(in.Speaker, verifiedSpeaker)
	quote := strings.TrimSpace(in.Quote)
	deepLink := FormatEvidenceDeepLink(mt.ID, in.StartMS, in.EndMS)
	riskLevel := strings.ToLower(strings.TrimSpace(in.RiskLevel))
	if riskLevel == "" {
		riskLevel = "medium"
	}
	switch riskLevel {
	case "low", "medium", "high", "critical":
	default:
		return nil, fmt.Errorf("%w: invalid risk_level %q", ErrInvalidInput, riskLevel)
	}
	namespace := firstNonEmpty(in.Namespace, "meetings")

	// Default require_hitl = true; AI agents are NEVER permitted to bypass L1 HITL approval.
	requireHITL := true
	if in.RequireHITL != nil && !strings.EqualFold(strings.TrimSpace(in.ActorType), "agent") {
		requireHITL = *in.RequireHITL
	}

	status := EvidenceLinkStatusPendingApproval
	approvalID := ""
	if requireHITL || targetKind == TargetKindApprovalCard {
		status = EvidenceLinkStatusPendingApproval
		approvalID = "apr_" + suitekit.NewUUID()
	} else {
		status = EvidenceLinkStatusCommitted
	}

	payload := map[string]any{
		"namespace":    namespace,
		"risk_level":   riskLevel,
		"title":        firstNonEmpty(in.Title, fmt.Sprintf("%s (%s)", targetType, mt.Title)),
		"require_hitl": requireHITL,
		"parameters":   in.Parameters,
	}
	now := p.now().UTC()
	link := MeetingEvidenceLink{
		ID:          suitekit.NewUUID(),
		OrgID:       mt.OrgID,
		SpaceID:     mt.SpaceID,
		MeetingID:   mt.ID,
		SegmentIdx:  verifiedIdx,
		StartMS:     in.StartMS,
		EndMS:       in.EndMS,
		Speaker:     speaker,
		Quote:       quote,
		DeepLink:    deepLink,
		TargetKind:  targetKind,
		TargetType:  targetType,
		TargetID:    strings.TrimSpace(in.TargetID),
		ApprovalID:  approvalID,
		PayloadJSON: payload,
		Status:      status,
		CreatedBy:   principal.UserID,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	saved, err := p.store.CreateEvidenceLink(ctx, link)
	if err != nil {
		return nil, err
	}
	return &ProposeEvidenceActionResult{
		Link:       *saved,
		ApprovalID: saved.ApprovalID,
		Status:     saved.Status,
		DeepLink:   saved.DeepLink,
	}, nil
}

// ListEvidenceLinks returns all millisecond evidence links for an authorized meeting.
func (p *Plugin) ListEvidenceLinks(ctx context.Context, principal extsdk.Principal, meetingID string) ([]MeetingEvidenceLink, error) {
	mt, err := p.loadAuthorizedMeeting(ctx, principal, meetingID, accessRead)
	if err != nil {
		return nil, err
	}
	return p.store.ListEvidenceLinks(ctx, mt.ID)
}

// --- MemoryStore & PGStore persistence for meeting_evidence_links ---

func (m *MemoryStore) CreateEvidenceLink(_ context.Context, link MeetingEvidenceLink) (*MeetingEvidenceLink, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if link.ID == "" {
		link.ID = suitekit.NewUUID()
	}
	m.evidenceLinks[link.MeetingID] = append(m.evidenceLinks[link.MeetingID], link)
	cp := link
	return &cp, nil
}

func (m *MemoryStore) ListEvidenceLinks(_ context.Context, meetingID string) ([]MeetingEvidenceLink, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := append([]MeetingEvidenceLink(nil), m.evidenceLinks[meetingID]...)
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (s *PGStore) CreateEvidenceLink(ctx context.Context, link MeetingEvidenceLink) (*MeetingEvidenceLink, error) {
	ctx = suitekit.WithTenantContextIfMissing(ctx, link.OrgID, "")
	if link.ID == "" {
		link.ID = suitekit.NewUUID()
	}
	payloadJSON, _ := json.Marshal(link.PayloadJSON)
	if link.PayloadJSON == nil {
		payloadJSON = []byte("{}")
	}
	var createdBy any
	if suitekit.IsUUID(strings.TrimSpace(link.CreatedBy)) {
		createdBy = strings.TrimSpace(link.CreatedBy)
	}
	err := s.pool.QueryRow(ctx, `
INSERT INTO app_workspace_meetings.meeting_evidence_links (
  id, org_id, space_id, meeting_id, segment_idx, start_ms, end_ms, speaker, quote, deep_link,
  target_kind, target_type, target_id, approval_id, payload_json, status, created_by, created_at, updated_at
)
VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, $5, $6, $7, $8, $9, $10,
        $11, $12, $13, $14, $15::jsonb, $16, $17::uuid, $18, $19)
RETURNING created_at, updated_at`,
		link.ID, link.OrgID, link.SpaceID, link.MeetingID, link.SegmentIdx, link.StartMS, link.EndMS, link.Speaker, link.Quote, link.DeepLink,
		link.TargetKind, link.TargetType, link.TargetID, link.ApprovalID, string(payloadJSON), link.Status, createdBy, link.CreatedAt, link.UpdatedAt,
	).Scan(&link.CreatedAt, &link.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &link, nil
}

func (s *PGStore) ListEvidenceLinks(ctx context.Context, meetingID string) ([]MeetingEvidenceLink, error) {
	if !suitekit.IsUUID(meetingID) {
		return []MeetingEvidenceLink{}, nil
	}
	rows, err := s.pool.Query(ctx, `
SELECT id::text, org_id::text, space_id::text, meeting_id::text,
       segment_idx, start_ms, end_ms, speaker, quote, deep_link,
       target_kind, target_type, target_id, approval_id, payload_json,
       status, COALESCE(created_by::text,''), created_at, updated_at
FROM app_workspace_meetings.meeting_evidence_links
WHERE meeting_id = $1::uuid
ORDER BY created_at DESC`, meetingID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]MeetingEvidenceLink, 0)
	for rows.Next() {
		var l MeetingEvidenceLink
		var payRaw []byte
		if err := rows.Scan(
			&l.ID, &l.OrgID, &l.SpaceID, &l.MeetingID,
			&l.SegmentIdx, &l.StartMS, &l.EndMS, &l.Speaker, &l.Quote, &l.DeepLink,
			&l.TargetKind, &l.TargetType, &l.TargetID, &l.ApprovalID, &payRaw,
			&l.Status, &l.CreatedBy, &l.CreatedAt, &l.UpdatedAt,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(payRaw, &l.PayloadJSON)
		out = append(out, l)
	}
	return out, rows.Err()
}
