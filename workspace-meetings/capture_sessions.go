package meetings

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

// Supported cross-device capture session source types and their canonical quality priority order.
const (
	CaptureSourceDesktopDualTrack = "desktop_dual_track"
	CaptureSourceMobileIOS        = "mobile_ios"
	CaptureSourceMobileAndroid    = "mobile_android"
	CaptureSourceUSBWatch         = "usb_watch"
	CaptureSourceOmiBLE           = "omi_ble"
	CaptureSourceWebhook          = "webhook"

	CaptureChannelMono        = "mono"
	CaptureChannelStereo      = "stereo"
	CaptureChannelDualTrack   = "dual_track"
	CaptureChannelDualTrackLR = "dual_track_lr"

	CaptureStatusRecording = "recording"
	CaptureStatusFinalized = "finalized"
	CaptureStatusMerged    = "merged"
	CaptureStatusCancelled = "cancelled"

	SegmentDedupUnique = "unique"
	SegmentDedupExact  = "dup_exact"

	DedupDecisionPrimary              = "primary"
	DedupDecisionSecondaryMerged      = "secondary_merged"
	DedupDecisionKeptSeparateLowSim   = "kept_separate_low_similarity"
	DedupDecisionKeptSeparateDiffNoFP = "kept_separate_diff_user_no_fingerprint"

	// L2/L3 cross-device deduplication thresholds locked in ADR-0011 Step 2.
	CaptureOverlapMinRatio     = 0.50
	CaptureOverlapMaxOffset    = 120 * time.Second
	CaptureDiffUserMinCosine   = 0.85
	CaptureSameUserSplitCosine = 0.35
)

// CaptureSourcePriority returns the deterministic source-quality rank used when selecting
// the primary track within an overlapping cross-device dedup group.
// Order: desktop_dual_track(100) > mobile_ios(80) = mobile_android(80) > usb_watch(70) > omi_ble(60) > webhook(50).
func CaptureSourcePriority(sourceType string) int {
	switch strings.ToLower(strings.TrimSpace(sourceType)) {
	case CaptureSourceDesktopDualTrack:
		return 100
	case CaptureSourceMobileIOS, CaptureSourceMobileAndroid:
		return 80
	case CaptureSourceUSBWatch:
		return 70
	case CaptureSourceOmiBLE:
		return 60
	case CaptureSourceWebhook:
		return 50
	default:
		return 0
	}
}

func isValidCaptureSourceType(src string) bool {
	return CaptureSourcePriority(src) > 0
}

func isValidCaptureChannelLayout(layout string) bool {
	switch strings.ToLower(strings.TrimSpace(layout)) {
	case CaptureChannelMono, CaptureChannelStereo, CaptureChannelDualTrack, CaptureChannelDualTrackLR:
		return true
	default:
		return false
	}
}

func mapCaptureSourceToMeetingSource(sourceType string) string {
	if strings.ToLower(strings.TrimSpace(sourceType)) == CaptureSourceDesktopDualTrack {
		return SourceDesktopDualTrack
	}
	return SourceAudioIngest
}

func normalizeSHA256Hex(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if len(s) != 64 {
		return "", fmt.Errorf("%w: sha256 must be 64 hex characters", ErrInvalidInput)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "", fmt.Errorf("%w: sha256 contains non-hex character", ErrInvalidInput)
		}
	}
	return s, nil
}

// TimeWindowsOverlap reports whether [aStart, aEnd] and [bStart, bEnd] overlap enough for L2 grouping:
// overlap ratio >= 50% (of the shorter duration) OR both start and end offsets <= 120s.
func TimeWindowsOverlap(aStart, aEnd, bStart, bEnd time.Time) bool {
	if aEnd.Before(aStart) {
		aEnd = aStart
	}
	if bEnd.Before(bStart) {
		bEnd = bStart
	}

	startDiff := aStart.Sub(bStart)
	if startDiff < 0 {
		startDiff = -startDiff
	}
	endDiff := aEnd.Sub(bEnd)
	if endDiff < 0 {
		endDiff = -endDiff
	}
	if startDiff <= CaptureOverlapMaxOffset && endDiff <= CaptureOverlapMaxOffset {
		return true
	}

	ovStart := aStart
	if bStart.After(ovStart) {
		ovStart = bStart
	}
	ovEnd := aEnd
	if bEnd.Before(ovEnd) {
		ovEnd = bEnd
	}
	overlap := ovEnd.Sub(ovStart)
	if overlap <= 0 {
		return false
	}

	durA := aEnd.Sub(aStart)
	durB := bEnd.Sub(bStart)
	minDur := durA
	if durB < minDur {
		minDur = durB
	}
	if minDur <= 0 {
		return false
	}
	return float64(overlap)/float64(minDur) >= CaptureOverlapMinRatio
}

// sessionOutranks returns true when candidate a outranks b for primary track selection.
func sessionOutranks(a, b CaptureSession) bool {
	pa := CaptureSourcePriority(a.SourceType)
	pb := CaptureSourcePriority(b.SourceType)
	if pa != pb {
		return pa > pb
	}
	if math.Abs(a.QualityScore-b.QualityScore) > 1e-9 {
		return a.QualityScore > b.QualityScore
	}
	if !a.StartedAt.Equal(b.StartedAt) {
		return a.StartedAt.Before(b.StartedAt)
	}
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	return a.ID < b.ID
}

// CaptureSession maps to the `capture_sessions` table.
type CaptureSession struct {
	ID               string         `json:"id"`
	OrgID            string         `json:"org_id"`
	SpaceID          string         `json:"space_id"`
	SpaceSlug        string         `json:"space_slug,omitempty"`
	UserID           string         `json:"user_id,omitempty"`
	DeviceID         string         `json:"device_id"`
	SourceType       string         `json:"source_type"`
	ChannelLayout    string         `json:"channel_layout"`
	StartedAt        time.Time      `json:"started_at"`
	EndedAt          *time.Time     `json:"ended_at,omitempty"`
	Status           string         `json:"status"`
	MeetingID        string         `json:"meeting_id,omitempty"`
	DedupGroupID     string         `json:"dedup_group_id,omitempty"`
	PrimarySessionID string         `json:"primary_session_id,omitempty"`
	IsPrimary        bool           `json:"is_primary"`
	QualityScore     float64        `json:"quality_score"`
	CoverageGaps     []CoverageGap  `json:"coverage_gaps,omitempty"`
	Metadata         map[string]any `json:"metadata,omitempty"`
	CreatedAt        time.Time      `json:"created_at"`
	UpdatedAt        time.Time      `json:"updated_at"`
}

// AudioSegment maps to the `audio_segments` table.
type AudioSegment struct {
	ID                   string    `json:"id"`
	SessionID            string    `json:"session_id"`
	OrgID                string    `json:"org_id"`
	SeqNo                int       `json:"seq_no"`
	StartMS              int64     `json:"start_ms"`
	EndMS                int64     `json:"end_ms"`
	SHA256               string    `json:"sha256"`
	AudioFingerprint     string    `json:"audio_fingerprint,omitempty"`
	VFSFileID            string    `json:"vfs_file_id,omitempty"`
	DurationMS           int64     `json:"duration_ms"`
	SizeBytes            int64     `json:"size_bytes"`
	DedupStatus          string    `json:"dedup_status"`
	DuplicateOfSegmentID string    `json:"duplicate_of_segment_id,omitempty"`
	IsDuplicate          bool      `json:"is_duplicate"`
	CreatedAt            time.Time `json:"created_at"`
}

// CaptureSessionDetail returns a capture session together with its ordered segments.
type CaptureSessionDetail struct {
	CaptureSession
	Segments []AudioSegment `json:"segments"`
}

// FinalizeCaptureSessionResult returns the finalized session state and dedup/transcription decisions.
type FinalizeCaptureSessionResult struct {
	CaptureSession
	TranscriptionEnqueued bool     `json:"transcription_enqueued"`
	DedupDecision         string   `json:"dedup_decision"`
	FingerprintSimilarity *float64 `json:"fingerprint_similarity,omitempty"`
	MergedSessionIDs      []string `json:"merged_session_ids,omitempty"`
}

// CreateCaptureSessionInput configures creation of a new cross-device capture session.
type CreateCaptureSessionInput struct {
	OrgID         string         `json:"org_id,omitempty"`
	SpaceID       string         `json:"space_id,omitempty"`
	SpaceSlug     string         `json:"space_slug,omitempty"`
	DeviceID      string         `json:"device_id,omitempty"`
	SourceType    string         `json:"source_type"`
	ChannelLayout string         `json:"channel_layout,omitempty"`
	StartedAt     *time.Time     `json:"started_at,omitempty"`
	QualityScore  *float64       `json:"quality_score,omitempty"`
	Title         string         `json:"title,omitempty"`
	CoverageGaps  []CoverageGap  `json:"coverage_gaps,omitempty"`
	Metadata      map[string]any `json:"metadata,omitempty"`
}

// AddCaptureSegmentInput registers one audio segment with L1 exact deduplication.
type AddCaptureSegmentInput struct {
	SeqNo            int            `json:"seq_no"`
	StartMS          int64          `json:"start_ms"`
	EndMS            int64          `json:"end_ms"`
	SHA256           string         `json:"sha256"`
	AudioFingerprint string         `json:"audio_fingerprint,omitempty"`
	VFSFileID        string         `json:"vfs_file_id,omitempty"`
	DurationMS       int64          `json:"duration_ms,omitempty"`
	SizeBytes        int64          `json:"size_bytes,omitempty"`
	TranscriptText   string         `json:"transcript_text,omitempty"`
	Speaker          string         `json:"speaker,omitempty"`
	Metadata         map[string]any `json:"metadata,omitempty"`
}

// FinalizeCaptureSessionInput closes a capture session and runs L2/L3 cross-device deduplication.
type FinalizeCaptureSessionInput struct {
	EndedAt          *time.Time     `json:"ended_at,omitempty"`
	AudioFingerprint string         `json:"audio_fingerprint,omitempty"`
	QualityScore     *float64       `json:"quality_score,omitempty"`
	TotalSegments    int            `json:"total_segments,omitempty"`
	TotalDurationMS  int64          `json:"total_duration_ms,omitempty"`
	Title            string         `json:"title,omitempty"`
	Summary          string         `json:"summary,omitempty"`
	TranscriptRaw    string         `json:"transcript_raw,omitempty"`
	ConsentMode      string         `json:"consent_mode,omitempty"`
	ConsentAck       *bool          `json:"consent_ack,omitempty"`
	RetentionPolicy  string         `json:"retention_policy,omitempty"`
	AutoTranscribe   *bool          `json:"auto_transcribe,omitempty"`
	CoverageGaps     []CoverageGap  `json:"coverage_gaps,omitempty"`
	Metadata         map[string]any `json:"metadata,omitempty"`
}

type segmentTranscriptEntry struct {
	SeqNo   int    `json:"seq_no"`
	StartMS int64  `json:"start_ms"`
	EndMS   int64  `json:"end_ms"`
	Speaker string `json:"speaker,omitempty"`
	Text    string `json:"text"`
}

// CreateCaptureSession starts a new cross-device capture session with strict tenant/SpaceACL enforcement.
func (p *Plugin) CreateCaptureSession(ctx context.Context, principal extsdk.Principal, in CreateCaptureSessionInput) (*CaptureSession, error) {
	orgID, spaceID, spaceSlug, err := resolveCreateTenantScope(principal, in.OrgID, in.SpaceID, in.SpaceSlug)
	if err != nil {
		return nil, err
	}
	sourceType := strings.ToLower(strings.TrimSpace(in.SourceType))
	if !isValidCaptureSourceType(sourceType) {
		return nil, fmt.Errorf("%w: unsupported source_type %q", ErrInvalidInput, in.SourceType)
	}
	channelLayout := strings.ToLower(strings.TrimSpace(in.ChannelLayout))
	if channelLayout == "" {
		if sourceType == CaptureSourceDesktopDualTrack {
			channelLayout = CaptureChannelDualTrackLR
		} else {
			channelLayout = CaptureChannelMono
		}
	}
	if !isValidCaptureChannelLayout(channelLayout) {
		return nil, fmt.Errorf("%w: unsupported channel_layout %q", ErrInvalidInput, in.ChannelLayout)
	}
	deviceID := strings.TrimSpace(in.DeviceID)
	if len(deviceID) > 256 {
		return nil, fmt.Errorf("%w: device_id exceeds 256 bytes", ErrInvalidInput)
	}
	qualityScore := 0.0
	if in.QualityScore != nil {
		if math.IsNaN(*in.QualityScore) || math.IsInf(*in.QualityScore, 0) || *in.QualityScore < 0 {
			return nil, fmt.Errorf("%w: quality_score must be a finite number >= 0", ErrInvalidInput)
		}
		qualityScore = *in.QualityScore
	}

	now := p.now().UTC()
	startedAt := now
	if in.StartedAt != nil && !in.StartedAt.IsZero() {
		startedAt = in.StartedAt.UTC()
	}
	meta := cloneMetadataMap(in.Metadata)
	if title := strings.TrimSpace(in.Title); title != "" {
		meta["title"] = title
	}

	cs := CaptureSession{
		OrgID:         orgID,
		SpaceID:       spaceID,
		SpaceSlug:     spaceSlug,
		UserID:        strings.TrimSpace(principal.UserID),
		DeviceID:      deviceID,
		SourceType:    sourceType,
		ChannelLayout: channelLayout,
		StartedAt:     startedAt,
		Status:        CaptureStatusRecording,
		IsPrimary:     true,
		QualityScore:  qualityScore,
		CoverageGaps:  normalizeCoverageGaps(in.CoverageGaps),
		Metadata:      meta,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	return p.store.CreateCaptureSession(ctx, cs)
}

// GetCaptureSession loads a capture session and its ordered segments with read ACL check.
func (p *Plugin) GetCaptureSession(ctx context.Context, principal extsdk.Principal, sessionID string) (*CaptureSessionDetail, error) {
	if err := requireAuthenticated(principal); err != nil {
		return nil, err
	}
	detail, err := p.store.GetCaptureSession(ctx, strings.TrimSpace(sessionID))
	if err != nil {
		return nil, err
	}
	if err := authorizeAccess(principal, detail.OrgID, detail.SpaceID, detail.SpaceSlug, accessRead); err != nil {
		return nil, err
	}
	return detail, nil
}

// ListCaptureSessions lists capture sessions visible to principal.
func (p *Plugin) ListCaptureSessions(ctx context.Context, principal extsdk.Principal, spaceSlug string, limit int) ([]CaptureSession, error) {
	spaceSlug = strings.TrimSpace(spaceSlug)
	if err := authorizeAccess(principal, principal.OrgID, "", spaceSlug, accessRead); err != nil {
		return nil, err
	}
	items, err := p.store.ListCaptureSessions(ctx, principal.OrgID, spaceSlug, limit)
	if err != nil {
		return nil, err
	}
	out := make([]CaptureSession, 0, len(items))
	for _, cs := range items {
		if authorizeAccess(principal, cs.OrgID, cs.SpaceID, cs.SpaceSlug, accessRead) == nil {
			out = append(out, cs)
		}
	}
	return out, nil
}

// AddCaptureSegment registers an audio segment with L1 exact deduplication.
func (p *Plugin) AddCaptureSegment(ctx context.Context, principal extsdk.Principal, sessionID string, in AddCaptureSegmentInput) (*AudioSegment, error) {
	if err := requireAuthenticated(principal); err != nil {
		return nil, err
	}
	detail, err := p.store.GetCaptureSession(ctx, strings.TrimSpace(sessionID))
	if err != nil {
		return nil, err
	}
	if err := authorizeAccess(principal, detail.OrgID, detail.SpaceID, detail.SpaceSlug, accessWrite); err != nil {
		return nil, err
	}
	if detail.Status == CaptureStatusCancelled {
		return nil, fmt.Errorf("%w: capture session is cancelled", ErrInvalidInput)
	}
	if in.SeqNo < 0 {
		return nil, fmt.Errorf("%w: seq_no must be >= 0", ErrInvalidInput)
	}
	if in.StartMS < 0 || in.EndMS < in.StartMS {
		return nil, fmt.Errorf("%w: invalid segment time range [%d, %d]", ErrInvalidInput, in.StartMS, in.EndMS)
	}
	if in.SizeBytes < 0 {
		return nil, fmt.Errorf("%w: size_bytes must be >= 0", ErrInvalidInput)
	}
	shaHex, err := normalizeSHA256Hex(in.SHA256)
	if err != nil {
		return nil, err
	}
	fp := strings.TrimSpace(in.AudioFingerprint)
	if fp != "" {
		if err := ValidateEnv32V1(fp); err != nil {
			return nil, err
		}
	}
	if vfid := strings.TrimSpace(in.VFSFileID); vfid != "" && !suitekit.IsUUID(vfid) {
		return nil, fmt.Errorf("%w: invalid vfs_file_id %q", ErrInvalidInput, vfid)
	}
	durationMS := in.DurationMS
	if durationMS < 0 {
		return nil, fmt.Errorf("%w: duration_ms must be >= 0", ErrInvalidInput)
	}
	if durationMS == 0 && in.EndMS > in.StartMS {
		durationMS = in.EndMS - in.StartMS
	}

	seg := AudioSegment{
		SessionID:        detail.ID,
		OrgID:            detail.OrgID,
		SeqNo:            in.SeqNo,
		StartMS:          in.StartMS,
		EndMS:            in.EndMS,
		SHA256:           shaHex,
		AudioFingerprint: fp,
		VFSFileID:        strings.TrimSpace(in.VFSFileID),
		DurationMS:       durationMS,
		SizeBytes:        in.SizeBytes,
		CreatedAt:        p.now().UTC(),
	}
	var transcriptEntry *segmentTranscriptEntry
	if strings.TrimSpace(in.TranscriptText) != "" {
		transcriptEntry = &segmentTranscriptEntry{
			SeqNo:   in.SeqNo,
			StartMS: in.StartMS,
			EndMS:   in.EndMS,
			Speaker: strings.TrimSpace(in.Speaker),
			Text:    strings.TrimSpace(in.TranscriptText),
		}
	}
	return p.store.AddCaptureSegment(ctx, detail.SpaceID, seg, transcriptEntry)
}

// FinalizeCaptureSession executes L2/L3 cross-device deduplication, elects the primary track,
// and creates/links the meeting only for the primary track.
func (p *Plugin) FinalizeCaptureSession(ctx context.Context, principal extsdk.Principal, sessionID string, in FinalizeCaptureSessionInput) (*FinalizeCaptureSessionResult, error) {
	if err := requireAuthenticated(principal); err != nil {
		return nil, err
	}
	detail, err := p.store.GetCaptureSession(ctx, strings.TrimSpace(sessionID))
	if err != nil {
		return nil, err
	}
	if err := authorizeAccess(principal, detail.OrgID, detail.SpaceID, detail.SpaceSlug, accessWrite); err != nil {
		return nil, err
	}
	if fp := strings.TrimSpace(in.AudioFingerprint); fp != "" {
		if err := ValidateEnv32V1(fp); err != nil {
			return nil, err
		}
	}
	if in.QualityScore != nil {
		if math.IsNaN(*in.QualityScore) || math.IsInf(*in.QualityScore, 0) || *in.QualityScore < 0 {
			return nil, fmt.Errorf("%w: quality_score must be a finite number >= 0", ErrInvalidInput)
		}
	}
	return p.store.FinalizeCaptureSession(ctx, detail.ID, principal.UserID, in, p.now().UTC())
}

func resolveSessionEndedAt(startedAt time.Time, explicit *time.Time, totalDurationMS int64, segs []AudioSegment, now time.Time) time.Time {
	if explicit != nil && !explicit.IsZero() {
		return explicit.UTC()
	}
	if totalDurationMS > 0 {
		return startedAt.Add(time.Duration(totalDurationMS) * time.Millisecond)
	}
	var maxEndMS int64
	for _, seg := range segs {
		if seg.EndMS > maxEndMS {
			maxEndMS = seg.EndMS
		}
	}
	if maxEndMS > 0 {
		return startedAt.Add(time.Duration(maxEndMS) * time.Millisecond)
	}
	if now.After(startedAt) {
		return now
	}
	return startedAt
}

func extractSessionFingerprint(meta map[string]any, segs []AudioSegment) string {
	if meta != nil {
		if raw, ok := meta["audio_fingerprint"].(string); ok && strings.TrimSpace(raw) != "" {
			if ValidateEnv32V1(strings.TrimSpace(raw)) == nil {
				return strings.TrimSpace(raw)
			}
		}
	}
	fps := make([]string, 0, len(segs))
	for _, seg := range segs {
		if fp := strings.TrimSpace(seg.AudioFingerprint); fp != "" {
			fps = append(fps, fp)
		}
	}
	return CombineEnv32V1Fingerprints(fps)
}

func firstUniqueSegmentVFSFileID(segs []AudioSegment) string {
	for _, seg := range segs {
		if seg.DedupStatus == SegmentDedupUnique && strings.TrimSpace(seg.VFSFileID) != "" {
			return strings.TrimSpace(seg.VFSFileID)
		}
	}
	return ""
}

func resolveCaptureMeetingTitle(explicit string, meta map[string]any, startedAt time.Time) string {
	if t := strings.TrimSpace(explicit); t != "" {
		return t
	}
	if meta != nil {
		if t, ok := meta["title"].(string); ok && strings.TrimSpace(t) != "" {
			return strings.TrimSpace(t)
		}
	}
	return "Capture Session " + startedAt.UTC().Format("2006-01-02 15:04")
}

func resolveCaptureTranscriptRaw(explicit string, meta map[string]any) string {
	if t := strings.TrimSpace(explicit); t != "" {
		return t
	}
	if meta == nil {
		return ""
	}
	rawEntries, ok := meta["segment_transcripts"]
	if !ok || rawEntries == nil {
		return ""
	}
	b, err := json.Marshal(rawEntries)
	if err != nil {
		return ""
	}
	var entries []segmentTranscriptEntry
	if err := json.Unmarshal(b, &entries); err != nil || len(entries) == 0 {
		return ""
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].StartMS != entries[j].StartMS {
			return entries[i].StartMS < entries[j].StartMS
		}
		return entries[i].SeqNo < entries[j].SeqNo
	})
	var sb strings.Builder
	for _, e := range entries {
		if strings.TrimSpace(e.Text) == "" {
			continue
		}
		ts := FormatTimestamp(int(e.StartMS / 1000))
		if e.Speaker != "" {
			fmt.Fprintf(&sb, "[%s] %s: %s\n", ts, e.Speaker, e.Text)
		} else {
			fmt.Fprintf(&sb, "[%s] %s\n", ts, e.Text)
		}
	}
	return strings.TrimSpace(sb.String())
}

func cloneMetadataMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func evaluateCaptureOverlapAndDedup(
	sess CaptureSession,
	endedAt time.Time,
	sessFP string,
	candidates []CaptureSession,
	candSegsByID map[string][]AudioSegment,
) (matchedGroupID string, matchedPrimary CaptureSession, groupMembers map[string][]CaptureSession, matchedSim *float64, rejectionReason string, rejectionSim *float64) {
	groupPrimary := make(map[string]CaptureSession)
	groupMembers = make(map[string][]CaptureSession)
	for _, c := range candidates {
		gid := c.DedupGroupID
		if gid == "" {
			gid = c.ID
		}
		groupMembers[gid] = append(groupMembers[gid], c)
		prev, ok := groupPrimary[gid]
		if !ok || c.IsPrimary || (!prev.IsPrimary && sessionOutranks(c, prev)) {
			groupPrimary[gid] = c
		}
	}

	var bestSim float64 = -1
	groupIDs := make([]string, 0, len(groupMembers))
	for gid := range groupMembers {
		groupIDs = append(groupIDs, gid)
	}
	sort.Strings(groupIDs)

	for _, gid := range groupIDs {
		primary := groupPrimary[gid]
		overlaps := false
		var matchTarget CaptureSession
		for _, member := range groupMembers[gid] {
			if member.EndedAt != nil && TimeWindowsOverlap(sess.StartedAt, endedAt, member.StartedAt, *member.EndedAt) {
				overlaps = true
				matchTarget = member
				if member.ID == primary.ID {
					break
				}
			}
		}
		if !overlaps {
			continue
		}

		sameUser := sess.UserID != "" && matchTarget.UserID != "" && sess.UserID == matchTarget.UserID
		candFP := extractSessionFingerprint(matchTarget.Metadata, candSegsByID[matchTarget.ID])
		if candFP == "" && matchTarget.ID != primary.ID {
			candFP = extractSessionFingerprint(primary.Metadata, candSegsByID[primary.ID])
		}

		hasBothFP := sessFP != "" && candFP != ""
		var simVal float64
		if hasBothFP {
			simVal, _ = Env32V1CosineSimilarity(sessFP, candFP)
		}

		if !sameUser {
			if !hasBothFP {
				if rejectionReason == "" {
					rejectionReason = DedupDecisionKeptSeparateDiffNoFP
				}
				continue
			}
			if simVal < CaptureDiffUserMinCosine {
				rejectionReason = DedupDecisionKeptSeparateLowSim
				v := simVal
				rejectionSim = &v
				continue
			}
		} else if hasBothFP && simVal < CaptureSameUserSplitCosine {
			rejectionReason = DedupDecisionKeptSeparateLowSim
			v := simVal
			rejectionSim = &v
			continue
		}

		score := simVal
		if !hasBothFP {
			score = 0.5
		}
		if matchedGroupID == "" || score > bestSim || (math.Abs(score-bestSim) < 1e-9 && sessionOutranks(primary, matchedPrimary)) {
			matchedGroupID = gid
			matchedPrimary = primary
			bestSim = score
			if hasBothFP {
				v := simVal
				matchedSim = &v
			} else {
				matchedSim = nil
			}
		}
	}
	return matchedGroupID, matchedPrimary, groupMembers, matchedSim, rejectionReason, rejectionSim
}

func buildMeetingDraftForCapture(
	sess CaptureSession,
	title, transcriptRaw, primaryAudioID string,
	durationSec int,
	actorUserID string,
	in FinalizeCaptureSessionInput,
	now time.Time,
) (Meeting, error) {
	consentMode := strings.TrimSpace(in.ConsentMode)
	if consentMode == "" {
		consentMode = ConsentExplicitBanner
	}
	if !isValidConsentMode(consentMode) {
		return Meeting{}, fmt.Errorf("%w: unsupported consent_mode %q", ErrInvalidInput, consentMode)
	}
	retention := strings.TrimSpace(in.RetentionPolicy)
	if retention == "" {
		retention = RetentionKeep
	}
	if !isValidRetentionPolicy(retention) {
		return Meeting{}, fmt.Errorf("%w: unsupported retention_policy %q", ErrInvalidInput, retention)
	}
	consentAck := true
	if in.ConsentAck != nil {
		consentAck = *in.ConsentAck
	}
	if !consentAck {
		return Meeting{}, ErrConsentRequired
	}

	var parsed *ParsedTranscript
	if strings.TrimSpace(transcriptRaw) != "" {
		var err error
		parsed, err = ParseTranscript(transcriptRaw, FormatAuto)
		if err != nil {
			return Meeting{}, err
		}
	} else {
		parsed = &ParsedTranscript{Segments: []TranscriptSegment{}, Speakers: []string{}}
	}
	if durationSec <= 0 && parsed.DurationSec > 0 {
		durationSec = parsed.DurationSec
	}

	status := StatusAudioOnly
	progressPct := 100
	stageMsg := "Recording finalized"
	if strings.TrimSpace(parsed.Markdown) != "" {
		status = StatusReady
		stageMsg = "Transcription complete"
	} else if primaryAudioID != "" {
		status = StatusUploaded
		progressPct = 20
		stageMsg = "Audio ready for transcription"
	}

	segments := normalizeSegments(parsed.Segments)
	chapters := buildDeterministicChapters(segments, title, isChineseText(title+" "+parsed.Markdown))
	keywords := extractKeywordsFromSegments(segments, 12)
	summary := normalizeSummaryData(SummaryData{
		Overview:    strings.TrimSpace(in.Summary),
		Speakers:    parsed.Speakers,
		TemplateKey: TemplateGeneral,
	})
	ackAt := now
	return Meeting{
		OrgID:            sess.OrgID,
		SpaceID:          sess.SpaceID,
		SpaceSlug:        sess.SpaceSlug,
		Title:            title,
		Source:           mapCaptureSourceToMeetingSource(sess.SourceType),
		Status:           status,
		ProgressPct:      progressPct,
		StageMessage:     stageMsg,
		AudioFileID:      primaryAudioID,
		TranscriptMD:     parsed.Markdown,
		SummaryJSON:      summary,
		ActionItems:      []ActionItem{},
		Segments:         segments,
		Chapters:         chapters,
		Keywords:         keywords,
		TemplateKey:      TemplateGeneral,
		ConsentMode:      consentMode,
		ConsentAckAt:     &ackAt,
		RetentionPolicy:  retention,
		PurgeRawAt:       ComputePurgeRawAt(retention, now),
		DurationSec:      durationSec,
		CreatedBy:        firstNonEmpty(actorUserID, sess.UserID),
		CaptureSessionID: sess.ID,
		CreatedAt:        now,
		UpdatedAt:        now,
	}, nil
}
