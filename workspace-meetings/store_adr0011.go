package meetings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/fdbase/workspace-suite/pkg/suitekit"
	"github.com/jackc/pgx/v5"
)

// =============================================================================
// MemoryStore ADR-0011 Step 1-3 Implementations
// =============================================================================

func (m *MemoryStore) ApplyPluginTranscription(_ context.Context, id string, transcriptMD string, segments []TranscriptSegment, rawSegments []ASRPluginSegment, centroids map[string][]float32, matches map[string]ASRPluginSpeakerMatch, chapters []Chapter, keywords []Keyword, summary SummaryData, durationSec int, asrModel, templateKey, stageMsg string) (*Meeting, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	mt, ok := m.meetings[id]
	if !ok {
		return nil, ErrNotFound
	}
	mt.TranscriptMD = transcriptMD
	mt.Segments = normalizeSegments(segments)
	mt.RawSegments = cloneASRPluginSegments(rawSegments)
	if centroids != nil {
		mt.SpeakerCentroids = make(map[string][]float32, len(centroids))
		for k, v := range centroids {
			cp := make([]float32, len(v))
			copy(cp, v)
			mt.SpeakerCentroids[k] = cp
		}
	}
	if matches != nil {
		mt.SpeakerMatches = make(map[string]ASRPluginSpeakerMatch, len(matches))
		for k, v := range matches {
			mt.SpeakerMatches[k] = v
		}
	}
	mt.Chapters = chapters
	mt.Keywords = keywords
	mt.SummaryJSON = normalizeSummaryData(summary)
	if durationSec > 0 {
		mt.DurationSec = durationSec
	}
	if strings.TrimSpace(asrModel) != "" {
		mt.ASRModel = strings.TrimSpace(asrModel)
	}
	if templateKey != "" && IsValidTemplateKey(templateKey) {
		mt.TemplateKey = templateKey
	}
	mt.Status = StatusReady
	mt.ProgressPct = 100
	mt.StageMessage = strings.TrimSpace(stageMsg)
	mt.ErrorMessage = ""
	mt.UpdatedAt = time.Now().UTC()
	m.meetings[id] = mt
	return cloneMeeting(mt, m.attachments[id]), nil
}

func (m *MemoryStore) UpdateSegmentsMatchesAndActions(_ context.Context, id string, transcriptMD string, segments []TranscriptSegment, rawSegments []ASRPluginSegment, centroids map[string][]float32, matches map[string]ASRPluginSpeakerMatch, summary SummaryData, keywords []Keyword, actions []ActionItem) (*Meeting, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	mt, ok := m.meetings[id]
	if !ok {
		return nil, ErrNotFound
	}
	mt.TranscriptMD = transcriptMD
	mt.Segments = normalizeSegments(segments)
	if rawSegments != nil {
		mt.RawSegments = cloneASRPluginSegments(rawSegments)
	}
	if centroids != nil {
		mt.SpeakerCentroids = make(map[string][]float32, len(centroids))
		for k, v := range centroids {
			cp := make([]float32, len(v))
			copy(cp, v)
			mt.SpeakerCentroids[k] = cp
		}
	}
	if matches != nil {
		mt.SpeakerMatches = make(map[string]ASRPluginSpeakerMatch, len(matches))
		for k, v := range matches {
			mt.SpeakerMatches[k] = v
		}
	}
	mt.SummaryJSON = normalizeSummaryData(summary)
	mt.Keywords = keywords
	mt.ActionItems = normalizeActionItems(actions, mt.ID, mt.Title, mt.SpaceSlug)
	mt.UpdatedAt = time.Now().UTC()
	m.meetings[id] = mt
	return cloneMeeting(mt, m.attachments[id]), nil
}

// --- Voiceprints (MemoryStore) ---

func (m *MemoryStore) GetVoiceprintPolicy(_ context.Context, orgID string) (VoiceprintPolicyState, error) {
	orgID = strings.TrimSpace(orgID)
	def := VoiceprintPolicyState{OrgID: orgID, Policy: VoiceprintPolicyDisabled}
	if orgID == "" {
		return def, nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if st, ok := m.voiceprintPolicies[orgID]; ok {
		return st, nil
	}
	return def, nil
}

func (m *MemoryStore) SetVoiceprintPolicy(_ context.Context, orgID, policy, actorUserID string, now time.Time) (VoiceprintPolicyState, error) {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return VoiceprintPolicyState{}, fmt.Errorf("%w: org_id is required", ErrInvalidInput)
	}
	if !isValidVoiceprintPolicy(policy) {
		return VoiceprintPolicyState{}, fmt.Errorf("%w: invalid voiceprint policy %q", ErrInvalidInput, policy)
	}
	ts := now.UTC()
	st := VoiceprintPolicyState{
		OrgID:     orgID,
		Policy:    policy,
		UpdatedBy: strings.TrimSpace(actorUserID),
		UpdatedAt: &ts,
	}
	m.mu.Lock()
	m.voiceprintPolicies[orgID] = st
	m.mu.Unlock()
	return st, nil
}

func cloneVoiceprint(vp SpeakerVoiceprint, protos []VoiceprintPrototypeRecord, includeVecs bool) SpeakerVoiceprint {
	cp := vp
	cp.Aliases = append([]string{}, vp.Aliases...)
	if len(vp.Centroid) > 0 {
		cp.Centroid = make([]float32, len(vp.Centroid))
		copy(cp.Centroid, vp.Centroid)
		cp.CentroidDim = len(cp.Centroid)
	}
	cp.PrototypeCount = len(protos)
	if includeVecs {
		cp.Prototypes = make([][]float32, 0, len(protos))
		for _, pr := range protos {
			vc := make([]float32, len(pr.Vector))
			copy(vc, pr.Vector)
			cp.Prototypes = append(cp.Prototypes, vc)
		}
	}
	return cp
}

func (m *MemoryStore) ListVoiceprints(_ context.Context, orgID, ownerUserID string) ([]SpeakerVoiceprint, error) {
	return m.listVoiceprintsInternal(orgID, ownerUserID, false)
}

func (m *MemoryStore) ListVoiceprintsWithPrototypes(_ context.Context, orgID, ownerUserID string) ([]SpeakerVoiceprint, error) {
	return m.listVoiceprintsInternal(orgID, ownerUserID, true)
}

func (m *MemoryStore) listVoiceprintsInternal(orgID, ownerUserID string, includeVecs bool) ([]SpeakerVoiceprint, error) {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return []SpeakerVoiceprint{}, nil
	}
	ownerUserID = strings.TrimSpace(ownerUserID)
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]SpeakerVoiceprint, 0)
	for _, vp := range m.voiceprints {
		if !strings.EqualFold(vp.OrgID, orgID) {
			continue
		}
		if ownerUserID != "" && !strings.EqualFold(vp.OwnerUserID, ownerUserID) {
			continue
		}
		out = append(out, cloneVoiceprint(vp, m.voiceprintPrototypes[vp.ID], includeVecs))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID > out[j].ID
	})
	return out, nil
}

func (m *MemoryStore) GetVoiceprint(_ context.Context, orgID, voiceprintID string) (*SpeakerVoiceprint, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	vp, ok := m.voiceprints[strings.TrimSpace(voiceprintID)]
	if !ok || !strings.EqualFold(vp.OrgID, strings.TrimSpace(orgID)) {
		return nil, ErrNotFound
	}
	cp := cloneVoiceprint(vp, m.voiceprintPrototypes[vp.ID], true)
	return &cp, nil
}

func (m *MemoryStore) FindVoiceprintByDisplayName(_ context.Context, orgID, displayName, ownerUserID string) (*SpeakerVoiceprint, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, vp := range m.voiceprints {
		if !strings.EqualFold(vp.OrgID, strings.TrimSpace(orgID)) {
			continue
		}
		if ownerUserID != "" && !strings.EqualFold(vp.OwnerUserID, strings.TrimSpace(ownerUserID)) {
			continue
		}
		if strings.EqualFold(vp.DisplayName, strings.TrimSpace(displayName)) {
			cp := cloneVoiceprint(vp, m.voiceprintPrototypes[vp.ID], true)
			return &cp, nil
		}
	}
	return nil, nil
}

func (m *MemoryStore) CreateVoiceprint(_ context.Context, vp SpeakerVoiceprint, sourceTag string) (*SpeakerVoiceprint, error) {
	if vp.ID == "" {
		vp.ID = suitekit.NewUUID()
	}
	if vp.CreatedAt.IsZero() {
		vp.CreatedAt = time.Now().UTC()
	}
	vp.UpdatedAt = vp.CreatedAt
	vp.CentroidDim = len(vp.Centroid)
	vp.PrototypeCount = 1

	proto := VoiceprintPrototypeRecord{
		ID:           suitekit.NewUUID(),
		VoiceprintID: vp.ID,
		OrgID:        vp.OrgID,
		SourceTag:    sourceTag,
		Vector:       append([]float32(nil), vp.Centroid...),
		CreatedAt:    vp.CreatedAt,
	}

	m.mu.Lock()
	m.voiceprints[vp.ID] = vp
	m.voiceprintPrototypes[vp.ID] = []VoiceprintPrototypeRecord{proto}
	m.mu.Unlock()

	cp := cloneVoiceprint(vp, []VoiceprintPrototypeRecord{proto}, true)
	return &cp, nil
}

func (m *MemoryStore) AddVoiceprintPrototype(_ context.Context, orgID, voiceprintID, sourceTag string, vec []float32, emaAlpha float64, now time.Time) (*SpeakerVoiceprint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	vp, ok := m.voiceprints[strings.TrimSpace(voiceprintID)]
	if !ok || !strings.EqualFold(vp.OrgID, strings.TrimSpace(orgID)) {
		return nil, ErrNotFound
	}
	protos := append([]VoiceprintPrototypeRecord(nil), m.voiceprintPrototypes[vp.ID]...)
	protos = append(protos, VoiceprintPrototypeRecord{
		ID:           suitekit.NewUUID(),
		VoiceprintID: vp.ID,
		OrgID:        vp.OrgID,
		SourceTag:    sourceTag,
		Vector:       append([]float32(nil), vec...),
		CreatedAt:    now.UTC(),
	})
	for len(protos) > MaxVoiceprintPrototypes {
		vecs := make([][]float32, len(protos))
		for i, pr := range protos {
			vecs[i] = pr.Vector
		}
		dropIdx := findMostRedundantOlderIndex(vecs)
		protos = append(protos[:dropIdx], protos[dropIdx+1:]...)
	}
	if vp.AutoUpdate || len(vp.Centroid) != len(vec) {
		vp.Centroid = emaUpdateCentroid(vp.Centroid, vec, emaAlpha)
		vp.CentroidDim = len(vp.Centroid)
	}
	vp.PrototypeCount = len(protos)
	vp.UpdatedAt = now.UTC()
	m.voiceprints[vp.ID] = vp
	m.voiceprintPrototypes[vp.ID] = protos

	cp := cloneVoiceprint(vp, protos, true)
	return &cp, nil
}

func (m *MemoryStore) DeleteVoiceprint(_ context.Context, orgID, voiceprintID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	vp, ok := m.voiceprints[strings.TrimSpace(voiceprintID)]
	if !ok || !strings.EqualFold(vp.OrgID, strings.TrimSpace(orgID)) {
		return ErrNotFound
	}
	delete(m.voiceprintPrototypes, vp.ID)
	delete(m.voiceprints, vp.ID)
	return nil
}

// --- Glossary & Evolution (MemoryStore) ---

func (m *MemoryStore) ListGlossaryTerms(_ context.Context, orgID, spaceID, spaceSlug, kind string) ([]GlossaryTerm, error) {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return []GlossaryTerm{}, nil
	}
	spaceID = strings.TrimSpace(spaceID)
	spaceSlug = strings.TrimSpace(spaceSlug)
	kind = strings.ToLower(strings.TrimSpace(kind))

	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]GlossaryTerm, 0)
	for _, g := range m.glossaryTerms {
		if !strings.EqualFold(g.OrgID, orgID) {
			continue
		}
		if spaceID != "" && g.SpaceID != "" && !strings.EqualFold(g.SpaceID, spaceID) {
			continue
		}
		if spaceSlug != "" && g.SpaceSlug != "" && !strings.EqualFold(g.SpaceSlug, spaceSlug) {
			continue
		}
		if kind != "" && g.Kind != kind {
			continue
		}
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Weight != out[j].Weight {
			return out[i].Weight > out[j].Weight
		}
		if out[i].Hits != out[j].Hits {
			return out[i].Hits > out[j].Hits
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out, nil
}

func (m *MemoryStore) GetGlossaryTerm(_ context.Context, orgID, termID string) (*GlossaryTerm, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	g, ok := m.glossaryTerms[strings.TrimSpace(termID)]
	if !ok || !strings.EqualFold(g.OrgID, strings.TrimSpace(orgID)) {
		return nil, ErrNotFound
	}
	cp := g
	return &cp, nil
}

func (m *MemoryStore) CreateGlossaryTerm(_ context.Context, term GlossaryTerm) (*GlossaryTerm, error) {
	if term.ID == "" {
		term.ID = suitekit.NewUUID()
	}
	now := time.Now().UTC()
	if term.CreatedAt.IsZero() {
		term.CreatedAt = now
	}
	term.UpdatedAt = term.CreatedAt
	m.mu.Lock()
	m.glossaryTerms[term.ID] = term
	m.mu.Unlock()
	cp := term
	return &cp, nil
}

func (m *MemoryStore) DeleteGlossaryTerm(_ context.Context, orgID, termID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.glossaryTerms[strings.TrimSpace(termID)]
	if !ok || !strings.EqualFold(g.OrgID, strings.TrimSpace(orgID)) {
		return ErrNotFound
	}
	delete(m.glossaryTerms, g.ID)
	return nil
}

func (m *MemoryStore) ListEvolutionCandidates(_ context.Context, orgID, status string) ([]EvolutionCandidate, error) {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return []EvolutionCandidate{}, nil
	}
	status = strings.ToLower(strings.TrimSpace(status))
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]EvolutionCandidate, 0)
	for _, c := range m.evolutionCandidates {
		if !strings.EqualFold(c.OrgID, orgID) {
			continue
		}
		if status != "" && c.Status != status {
			continue
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID > out[j].ID
	})
	if len(out) > 200 {
		out = out[:200]
	}
	return out, nil
}

func (m *MemoryStore) UpsertEvolutionCandidate(_ context.Context, orgID, spaceID, spaceSlug, meetingID string, item ASRPluginDiffCandidate, now time.Time) (*EvolutionCandidate, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, c := range m.evolutionCandidates {
		if strings.EqualFold(c.OrgID, orgID) &&
			strings.EqualFold(c.SpaceID, spaceID) &&
			c.WrongText == item.Wrong &&
			c.RightText == item.Right &&
			c.Status == EvolutionStatusPending {
			c.Occurrences += item.Occurrences
			if meetingID != "" {
				c.MeetingID = meetingID
			}
			c.PinyinMatch = c.PinyinMatch || item.PinyinMatch
			c.PinyinNear = c.PinyinNear || item.PinyinNear
			c.UpdatedAt = now.UTC()
			m.evolutionCandidates[id] = c
			cp := c
			return &cp, nil
		}
	}
	c := EvolutionCandidate{
		ID:          suitekit.NewUUID(),
		OrgID:       orgID,
		SpaceID:     spaceID,
		SpaceSlug:   spaceSlug,
		MeetingID:   meetingID,
		WrongText:   item.Wrong,
		RightText:   item.Right,
		Occurrences: item.Occurrences,
		PinyinMatch: item.PinyinMatch,
		PinyinNear:  item.PinyinNear,
		Status:      EvolutionStatusPending,
		CreatedAt:   now.UTC(),
		UpdatedAt:   now.UTC(),
	}
	m.evolutionCandidates[c.ID] = c
	cp := c
	return &cp, nil
}

func (m *MemoryStore) UpdateEvolutionCandidateStatus(_ context.Context, orgID, candidateID, status, reviewedBy string, now time.Time) (*EvolutionCandidate, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.evolutionCandidates[strings.TrimSpace(candidateID)]
	if !ok || !strings.EqualFold(c.OrgID, strings.TrimSpace(orgID)) {
		return nil, fmt.Errorf("%w: evolution candidate %q", ErrNotFound, candidateID)
	}
	c.Status = status
	c.ReviewedBy = strings.TrimSpace(reviewedBy)
	c.UpdatedAt = now.UTC()
	m.evolutionCandidates[c.ID] = c
	cp := c
	return &cp, nil
}

// --- Capture Sessions & Audio Segments (MemoryStore) ---

func cloneCaptureSession(cs CaptureSession) CaptureSession {
	cp := cs
	cp.CoverageGaps = append([]CoverageGap(nil), cs.CoverageGaps...)
	cp.Metadata = cloneMetadataMap(cs.Metadata)
	return cp
}

func (m *MemoryStore) CreateCaptureSession(_ context.Context, cs CaptureSession) (*CaptureSession, error) {
	if cs.ID == "" {
		cs.ID = suitekit.NewUUID()
	}
	if cs.CreatedAt.IsZero() {
		cs.CreatedAt = time.Now().UTC()
	}
	cs.UpdatedAt = cs.CreatedAt
	cs.IsPrimary = cs.Status != CaptureStatusMerged && (cs.PrimarySessionID == "" || cs.PrimarySessionID == cs.ID)
	m.mu.Lock()
	m.captureSessions[cs.ID] = cloneCaptureSession(cs)
	m.mu.Unlock()
	cp := cloneCaptureSession(cs)
	return &cp, nil
}

func (m *MemoryStore) GetCaptureSession(_ context.Context, sessionID string) (*CaptureSessionDetail, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	cs, ok := m.captureSessions[strings.TrimSpace(sessionID)]
	if !ok {
		return nil, fmt.Errorf("%w: capture session %q", ErrNotFound, sessionID)
	}
	segs := append([]AudioSegment(nil), m.audioSegments[cs.ID]...)
	sort.Slice(segs, func(i, j int) bool { return segs[i].SeqNo < segs[j].SeqNo })
	return &CaptureSessionDetail{
		CaptureSession: cloneCaptureSession(cs),
		Segments:       segs,
	}, nil
}

func (m *MemoryStore) ListCaptureSessions(_ context.Context, orgID, spaceSlug string, limit int) ([]CaptureSession, error) {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return []CaptureSession{}, nil
	}
	spaceSlug = strings.TrimSpace(spaceSlug)
	if limit <= 0 {
		limit = 50
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]CaptureSession, 0)
	for _, cs := range m.captureSessions {
		if !strings.EqualFold(cs.OrgID, orgID) {
			continue
		}
		if spaceSlug != "" && cs.SpaceSlug != spaceSlug {
			continue
		}
		out = append(out, cloneCaptureSession(cs))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt.After(out[j].StartedAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) AddCaptureSegment(_ context.Context, spaceID string, seg AudioSegment, transcriptEntry *segmentTranscriptEntry) (*AudioSegment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cs, ok := m.captureSessions[seg.SessionID]
	if !ok {
		return nil, ErrNotFound
	}
	// L1 Check 1: idempotent retry on same (session_id, seq_no).
	for _, existing := range m.audioSegments[seg.SessionID] {
		if existing.SeqNo == seg.SeqNo {
			origID := existing.ID
			if existing.DuplicateOfSegmentID != "" {
				origID = existing.DuplicateOfSegmentID
			}
			cp := existing
			cp.DedupStatus = SegmentDedupExact
			cp.DuplicateOfSegmentID = origID
			cp.IsDuplicate = true
			return &cp, nil
		}
	}
	// L1 Check 2: exact SHA-256 match within same (org_id, space_id).
	var existingUniqueID string
	for otherSessID, list := range m.audioSegments {
		otherCS, exists := m.captureSessions[otherSessID]
		if !exists || !strings.EqualFold(otherCS.OrgID, cs.OrgID) || !strings.EqualFold(otherCS.SpaceID, spaceID) {
			continue
		}
		for _, item := range list {
			if item.SHA256 == seg.SHA256 && item.DedupStatus == SegmentDedupUnique {
				existingUniqueID = item.ID
				break
			}
		}
		if existingUniqueID != "" {
			break
		}
	}

	seg.ID = suitekit.NewUUID()
	if existingUniqueID != "" {
		seg.DedupStatus = SegmentDedupExact
		seg.DuplicateOfSegmentID = existingUniqueID
		seg.IsDuplicate = true
		seg.VFSFileID = ""
	} else {
		seg.DedupStatus = SegmentDedupUnique
		seg.IsDuplicate = false
	}
	m.audioSegments[seg.SessionID] = append(m.audioSegments[seg.SessionID], seg)

	if seg.DedupStatus == SegmentDedupUnique && transcriptEntry != nil {
		if cs.Metadata == nil {
			cs.Metadata = map[string]any{}
		}
		var entries []segmentTranscriptEntry
		if raw, ok := cs.Metadata["segment_transcripts"]; ok {
			b, _ := json.Marshal(raw)
			_ = json.Unmarshal(b, &entries)
		}
		entries = append(entries, *transcriptEntry)
		cs.Metadata["segment_transcripts"] = entries
		cs.UpdatedAt = time.Now().UTC()
		m.captureSessions[cs.ID] = cs
	}
	cp := seg
	return &cp, nil
}

func (m *MemoryStore) FinalizeCaptureSession(_ context.Context, sessionID, actorUserID string, in FinalizeCaptureSessionInput, now time.Time) (*FinalizeCaptureSessionResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sess, ok := m.captureSessions[sessionID]
	if !ok {
		return nil, fmt.Errorf("%w: capture session %q", ErrNotFound, sessionID)
	}
	if sess.Status == CaptureStatusCancelled {
		return nil, fmt.Errorf("%w: cannot finalize cancelled capture session", ErrInvalidInput)
	}
	if sess.Status == CaptureStatusFinalized || sess.Status == CaptureStatusMerged {
		decision := DedupDecisionPrimary
		if sess.Status == CaptureStatusMerged || !sess.IsPrimary {
			decision = DedupDecisionSecondaryMerged
		}
		return &FinalizeCaptureSessionResult{
			CaptureSession:        cloneCaptureSession(sess),
			TranscriptionEnqueued: false,
			DedupDecision:         decision,
		}, nil
	}

	segs := append([]AudioSegment(nil), m.audioSegments[sess.ID]...)
	endedAt := resolveSessionEndedAt(sess.StartedAt, in.EndedAt, in.TotalDurationMS, segs, now)
	if endedAt.Before(sess.StartedAt) {
		return nil, fmt.Errorf("%w: ended_at must be >= started_at", ErrInvalidInput)
	}
	sess.EndedAt = &endedAt
	if in.QualityScore != nil {
		sess.QualityScore = *in.QualityScore
	}
	meta := cloneMetadataMap(sess.Metadata)
	for k, v := range in.Metadata {
		meta[k] = v
	}
	if title := strings.TrimSpace(in.Title); title != "" {
		meta["title"] = title
	}
	if summary := strings.TrimSpace(in.Summary); summary != "" {
		meta["summary"] = summary
	}
	if fp := strings.TrimSpace(in.AudioFingerprint); fp != "" {
		meta["audio_fingerprint"] = fp
	}
	if in.TotalSegments > 0 {
		meta["total_segments"] = in.TotalSegments
	}
	if in.TotalDurationMS > 0 {
		meta["total_duration_ms"] = in.TotalDurationMS
	}
	sess.Metadata = meta
	if len(in.CoverageGaps) > 0 {
		sess.CoverageGaps = normalizeCoverageGaps(append(append([]CoverageGap(nil), sess.CoverageGaps...), in.CoverageGaps...))
	}

	sessFP := extractSessionFingerprint(sess.Metadata, segs)
	windowStart := sess.StartedAt.Add(-CaptureOverlapMaxOffset)
	windowEnd := endedAt.Add(CaptureOverlapMaxOffset)

	candidates := make([]CaptureSession, 0)
	candSegsByID := make(map[string][]AudioSegment)
	for _, c := range m.captureSessions {
		if c.ID == sess.ID || !strings.EqualFold(c.OrgID, sess.OrgID) || !strings.EqualFold(c.SpaceID, sess.SpaceID) {
			continue
		}
		if c.Status != CaptureStatusFinalized && c.Status != CaptureStatusMerged {
			continue
		}
		if c.EndedAt == nil || c.StartedAt.After(windowEnd) || c.EndedAt.Before(windowStart) {
			continue
		}
		candidates = append(candidates, c)
		candSegsByID[c.ID] = append([]AudioSegment(nil), m.audioSegments[c.ID]...)
	}

	matchedGroupID, matchedPrimary, groupMembers, matchedSim, rejectionReason, rejectionSim :=
		evaluateCaptureOverlapAndDedup(sess, endedAt, sessFP, candidates, candSegsByID)

	var (
		dedupDecision  string
		mergedIDs      []string
		primaryAudioID = firstUniqueSegmentVFSFileID(segs)
		transcriptRaw  = resolveCaptureTranscriptRaw(in.TranscriptRaw, sess.Metadata)
		meetingTitle   = resolveCaptureMeetingTitle(in.Title, sess.Metadata, sess.StartedAt)
		durationSec    = int(math.Round(endedAt.Sub(sess.StartedAt).Seconds()))
	)
	if durationSec < 0 {
		durationSec = 0
	}

	if matchedGroupID != "" {
		sess.DedupGroupID = matchedGroupID
		for _, gm := range groupMembers[matchedGroupID] {
			mergedIDs = append(mergedIDs, gm.ID)
		}
		if sessionOutranks(sess, matchedPrimary) {
			sess.PrimarySessionID = sess.ID
			sess.Status = CaptureStatusFinalized
			sess.IsPrimary = true
			sess.MeetingID = matchedPrimary.MeetingID
			dedupDecision = DedupDecisionPrimary
			for id, other := range m.captureSessions {
				if other.DedupGroupID == matchedGroupID && id != sess.ID {
					other.Status = CaptureStatusMerged
					other.PrimarySessionID = sess.ID
					other.IsPrimary = false
					other.UpdatedAt = now.UTC()
					m.captureSessions[id] = other
				}
			}
			if sess.MeetingID != "" {
				if mt, ok := m.meetings[sess.MeetingID]; ok {
					mt.CaptureSessionID = sess.ID
					mt.Source = mapCaptureSourceToMeetingSource(sess.SourceType)
					if primaryAudioID != "" {
						mt.AudioFileID = primaryAudioID
					}
					mt.UpdatedAt = now.UTC()
					m.meetings[mt.ID] = mt
				}
			}
		} else {
			sess.PrimarySessionID = matchedPrimary.ID
			sess.Status = CaptureStatusMerged
			sess.IsPrimary = false
			sess.MeetingID = matchedPrimary.MeetingID
			dedupDecision = DedupDecisionSecondaryMerged
		}
	} else {
		newGroupID := suitekit.NewUUID()
		sess.DedupGroupID = newGroupID
		sess.PrimarySessionID = sess.ID
		sess.Status = CaptureStatusFinalized
		sess.IsPrimary = true
		if rejectionReason != "" {
			dedupDecision = rejectionReason
			matchedSim = rejectionSim
		} else {
			dedupDecision = DedupDecisionPrimary
		}

		draft, err := buildMeetingDraftForCapture(sess, meetingTitle, transcriptRaw, primaryAudioID, durationSec, actorUserID, in, now)
		if err != nil {
			return nil, err
		}
		prepared, err := prepareMeetingForCreate(draft, false)
		if err != nil {
			return nil, err
		}
		m.meetings[prepared.ID] = prepared
		sess.MeetingID = prepared.ID
	}

	sess.UpdatedAt = now.UTC()
	m.captureSessions[sess.ID] = cloneCaptureSession(sess)

	return &FinalizeCaptureSessionResult{
		CaptureSession:        cloneCaptureSession(sess),
		TranscriptionEnqueued: false,
		DedupDecision:         dedupDecision,
		FingerprintSimilarity: matchedSim,
		MergedSessionIDs:      mergedIDs,
	}, nil
}

// --- Honest Retrieval Helpers (MemoryStore) ---

func (m *MemoryStore) QueryHonestCandidates(_ context.Context, orgID string, spaceIDs []string, spaceSlug, query, speaker string, fromMS, toMS int64, hasWindow bool, limit int) ([]Meeting, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	spaceSet := make(map[string]struct{}, len(spaceIDs))
	for _, sid := range spaceIDs {
		spaceSet[strings.ToLower(strings.TrimSpace(sid))] = struct{}{}
	}
	lowQ := strings.ToLower(strings.TrimSpace(query))
	lowSpk := strings.ToLower(strings.TrimSpace(speaker))
	slug := strings.TrimSpace(spaceSlug)

	out := make([]Meeting, 0)
	for _, mt := range m.meetings {
		if !strings.EqualFold(mt.OrgID, orgID) {
			continue
		}
		if len(spaceSet) > 0 {
			if _, ok := spaceSet[strings.ToLower(mt.SpaceID)]; !ok {
				continue
			}
		}
		if slug != "" && !strings.EqualFold(mt.SpaceSlug, slug) {
			continue
		}
		if hasWindow {
			durSec := mt.DurationSec
			if durSec < 60 {
				durSec = 60
			}
			mStart := mt.CreatedAt.UTC().UnixMilli()
			mEnd := mStart + int64(durSec)*1000
			overlaps := mStart <= toMS && mEnd >= fromMS
			if !overlaps {
				for _, cs := range m.captureSessions {
					if cs.MeetingID == mt.ID && cs.Status != CaptureStatusCancelled {
						cStart := cs.StartedAt.UTC().UnixMilli()
						cEnd := cs.UpdatedAt.UTC().UnixMilli()
						if cs.EndedAt != nil {
							cEnd = cs.EndedAt.UTC().UnixMilli()
						}
						if cStart <= toMS && cEnd >= fromMS {
							overlaps = true
							break
						}
					}
				}
			}
			if !overlaps {
				continue
			}
		}
		if lowQ != "" && !matchesMeetingText(mt, lowQ) {
			continue
		}
		if lowSpk != "" && !meetingHasSpeaker(mt, lowSpk) {
			continue
		}
		out = append(out, *cloneMeeting(mt, nil))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) ListCoverageSessions(_ context.Context, orgID string, spaceIDs []string, spaceSlug string, fromMS, toMS int64) ([]CaptureSession, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	spaceSet := make(map[string]struct{}, len(spaceIDs))
	for _, sid := range spaceIDs {
		spaceSet[strings.ToLower(strings.TrimSpace(sid))] = struct{}{}
	}
	slug := strings.TrimSpace(spaceSlug)
	out := make([]CaptureSession, 0)
	for _, cs := range m.captureSessions {
		if !strings.EqualFold(cs.OrgID, orgID) || cs.Status == CaptureStatusCancelled {
			continue
		}
		if len(spaceSet) > 0 {
			if _, ok := spaceSet[strings.ToLower(cs.SpaceID)]; !ok {
				continue
			}
		}
		if slug != "" && !strings.EqualFold(cs.SpaceSlug, slug) {
			continue
		}
		sStart := cs.StartedAt.UTC().UnixMilli()
		sEnd := cs.UpdatedAt.UTC().UnixMilli()
		if cs.EndedAt != nil {
			sEnd = cs.EndedAt.UTC().UnixMilli()
		}
		if sStart <= toMS && sEnd >= fromMS {
			out = append(out, cloneCaptureSession(cs))
		}
	}
	return out, nil
}

func (m *MemoryStore) ListCoverageMeetings(_ context.Context, orgID string, spaceIDs []string, spaceSlug string, fromMS, toMS int64) ([]Meeting, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	spaceSet := make(map[string]struct{}, len(spaceIDs))
	for _, sid := range spaceIDs {
		spaceSet[strings.ToLower(strings.TrimSpace(sid))] = struct{}{}
	}
	slug := strings.TrimSpace(spaceSlug)
	out := make([]Meeting, 0)
	for _, mt := range m.meetings {
		if !strings.EqualFold(mt.OrgID, orgID) || mt.CaptureSessionID != "" || mt.RawPurgedAt != nil {
			continue
		}
		if len(spaceSet) > 0 {
			if _, ok := spaceSet[strings.ToLower(mt.SpaceID)]; !ok {
				continue
			}
		}
		if slug != "" && !strings.EqualFold(mt.SpaceSlug, slug) {
			continue
		}
		durSec := mt.DurationSec
		if durSec < 60 {
			durSec = 60
		}
		mStart := mt.CreatedAt.UTC().UnixMilli()
		mEnd := mStart + int64(durSec)*1000
		if mStart <= toMS && mEnd >= fromMS {
			out = append(out, *cloneMeeting(mt, nil))
		}
	}
	return out, nil
}

func (m *MemoryStore) HasUnpromotedPersonalMatch(_ context.Context, orgID, actorUserID string, searchedSpaceIDs []string, searchedSpaceSlug, query string) (bool, error) {
	lowQ := strings.ToLower(strings.TrimSpace(query))
	if lowQ == "" || strings.TrimSpace(actorUserID) == "" {
		return false, nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	searchedSet := make(map[string]struct{}, len(searchedSpaceIDs))
	for _, sid := range searchedSpaceIDs {
		searchedSet[strings.ToLower(strings.TrimSpace(sid))] = struct{}{}
	}
	for _, mt := range m.meetings {
		if !strings.EqualFold(mt.OrgID, orgID) {
			continue
		}
		if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(mt.SpaceSlug)), "personal-") {
			continue
		}
		if !strings.EqualFold(mt.CreatedBy, strings.TrimSpace(actorUserID)) {
			continue
		}
		if _, inSearched := searchedSet[strings.ToLower(mt.SpaceID)]; inSearched {
			continue
		}
		if searchedSpaceSlug != "" && strings.EqualFold(mt.SpaceSlug, searchedSpaceSlug) {
			continue
		}
		if !matchesMeetingText(mt, lowQ) {
			continue
		}
		promoted := false
		for _, pm := range m.meetings {
			if pm.PromotedFromMeetingID == mt.ID {
				if _, inSearched := searchedSet[strings.ToLower(pm.SpaceID)]; inSearched || (searchedSpaceSlug != "" && strings.EqualFold(pm.SpaceSlug, searchedSpaceSlug)) {
					promoted = true
					break
				}
			}
		}
		if !promoted {
			return true, nil
		}
	}
	return false, nil
}

// --- Action Proposals (MemoryStore) ---

func cloneActionProposal(p MeetingActionProposal) MeetingActionProposal {
	cp := p
	cp.Payload = cloneMetadataMap(p.Payload)
	if p.ToneCard != nil {
		cp.ToneCard = cloneMetadataMap(p.ToneCard)
	}
	if p.ExecutionResult != nil {
		cp.ExecutionResult = cloneMetadataMap(p.ExecutionResult)
	}
	hydrateActionProposalDerived(&cp)
	return cp
}

func (m *MemoryStore) CreateActionProposal(_ context.Context, prop MeetingActionProposal) (*MeetingActionProposal, error) {
	if prop.ID == "" {
		prop.ID = suitekit.NewUUID()
	}
	m.mu.Lock()
	m.actionProposals[prop.ID] = cloneActionProposal(prop)
	m.mu.Unlock()
	cp := cloneActionProposal(prop)
	return &cp, nil
}

func (m *MemoryStore) GetActionProposal(_ context.Context, proposalID string) (*MeetingActionProposal, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	p, ok := m.actionProposals[strings.TrimSpace(proposalID)]
	if !ok {
		return nil, fmt.Errorf("%w: action proposal %q", ErrNotFound, proposalID)
	}
	cp := cloneActionProposal(p)
	return &cp, nil
}

func (m *MemoryStore) ListActionProposals(_ context.Context, meetingID, spaceSlug string) ([]MeetingActionProposal, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]MeetingActionProposal, 0)
	for _, p := range m.actionProposals {
		if p.MeetingID != strings.TrimSpace(meetingID) {
			continue
		}
		cp := cloneActionProposal(p)
		if cp.SpaceSlug == "" {
			cp.SpaceSlug = spaceSlug
			hydrateActionProposalDerived(&cp)
		}
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID > out[j].ID
	})
	return out, nil
}

func (m *MemoryStore) ClaimPendingProposalByApproval(_ context.Context, approvalID, spaceID, targetStatus, actorID, errMsg string, decidedAt time.Time) (*MeetingActionProposal, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, p := range m.actionProposals {
		if !strings.EqualFold(p.ApprovalID, strings.TrimSpace(approvalID)) {
			continue
		}
		if spaceID != "" && !strings.EqualFold(p.SpaceID, strings.TrimSpace(spaceID)) {
			continue
		}
		if p.Status != ProposalStatusPendingApproval {
			return nil, false, nil
		}
		p.Status = targetStatus
		p.DecidedBy = strings.TrimSpace(actorID)
		ts := decidedAt.UTC()
		p.DecidedAt = &ts
		if targetStatus == ProposalStatusRejected && errMsg != "" {
			p.ErrorMessage = errMsg
		}
		p.UpdatedAt = ts
		m.actionProposals[id] = p
		cp := cloneActionProposal(p)
		return &cp, true, nil
	}
	return nil, false, nil
}

func (m *MemoryStore) CompleteActionProposal(_ context.Context, proposalID, status string, execResult map[string]any, errMsg string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.actionProposals[strings.TrimSpace(proposalID)]
	if !ok {
		return ErrNotFound
	}
	p.Status = status
	p.ExecutionResult = cloneMetadataMap(execResult)
	p.ErrorMessage = strings.TrimSpace(errMsg)
	ts := now.UTC()
	if status == ProposalStatusExecuted {
		p.ExecutedAt = &ts
	}
	p.UpdatedAt = ts
	m.actionProposals[p.ID] = p
	return nil
}

// =============================================================================
// PGStore ADR-0011 Step 1-3 Implementations (Fresh + Adopted Non-Owner Safe)
// =============================================================================

func pgNullableUUID(raw string) any {
	s := strings.TrimSpace(raw)
	if s == "" || !suitekit.IsUUID(s) {
		return nil
	}
	return s
}

func (s *PGStore) ApplyPluginTranscription(ctx context.Context, id string, transcriptMD string, segments []TranscriptSegment, rawSegments []ASRPluginSegment, centroids map[string][]float32, matches map[string]ASRPluginSpeakerMatch, chapters []Chapter, keywords []Keyword, summary SummaryData, durationSec int, asrModel, templateKey, stageMsg string) (*Meeting, error) {
	mt, err := s.GetMeeting(ctx, id)
	if err != nil {
		return nil, err
	}
	if durationSec <= 0 {
		durationSec = mt.DurationSec
	}
	if templateKey == "" || !IsValidTemplateKey(templateKey) {
		templateKey = mt.TemplateKey
	}
	if strings.TrimSpace(asrModel) == "" {
		asrModel = mt.ASRModel
	}
	segsJSON, _ := json.Marshal(normalizeSegments(segments))
	chapsJSON, _ := json.Marshal(chapters)
	kwsJSON, _ := json.Marshal(keywords)
	sumJSON, _ := json.Marshal(normalizeSummaryData(summary))
	if rawSegments == nil {
		rawSegments = []ASRPluginSegment{}
	}
	if centroids == nil {
		centroids = map[string][]float32{}
	}
	if matches == nil {
		matches = map[string]ASRPluginSpeakerMatch{}
	}
	rawJSON, _ := json.Marshal(rawSegments)
	centJSON, _ := json.Marshal(centroids)
	matchJSON, _ := json.Marshal(matches)
	tokenSrc := BuildMeetingSearchTokenSource(mt.Title, mt.EnhancedMD, mt.UserNotesMD, transcriptMD)

	if s.meetingsHasADR0011Cols {
		const q = `
UPDATE app_workspace_meetings.meetings
SET transcript_md=$2, segments_json=$3, chapters_json=$4, keywords_json=$5, summary_json=$6,
    raw_segments_json=$7, speaker_centroids_json=$8, speaker_matches_json=$9,
    search_tokens=to_tsvector('simple', $10),
    duration_sec=$11, asr_model=$12, template_key=$13, status='ready', progress_pct=100,
    stage_message=$14, error_message='', updated_at=now()
WHERE id=$1::uuid`
		if _, err := s.pool.Exec(ctx, q, mt.ID, transcriptMD, segsJSON, chapsJSON, kwsJSON, sumJSON, rawJSON, centJSON, matchJSON, tokenSrc, durationSec, strings.TrimSpace(asrModel), templateKey, strings.TrimSpace(stageMsg)); err != nil {
			return nil, err
		}
	} else {
		return s.ApplyTranscription(ctx, id, transcriptMD, segments, chapters, keywords, summary, durationSec, asrModel, templateKey, stageMsg)
	}
	return s.GetMeeting(ctx, mt.ID)
}

func (s *PGStore) UpdateSegmentsMatchesAndActions(ctx context.Context, id string, transcriptMD string, segments []TranscriptSegment, rawSegments []ASRPluginSegment, centroids map[string][]float32, matches map[string]ASRPluginSpeakerMatch, summary SummaryData, keywords []Keyword, actions []ActionItem) (*Meeting, error) {
	mt, err := s.GetMeeting(ctx, id)
	if err != nil {
		return nil, err
	}
	if !s.meetingsHasADR0011Cols {
		return s.UpdateSegmentsAndActions(ctx, id, transcriptMD, segments, summary, keywords, actions)
	}
	segsJSON, _ := json.Marshal(normalizeSegments(segments))
	sumJSON, _ := json.Marshal(normalizeSummaryData(summary))
	kwJSON, _ := json.Marshal(keywords)
	actJSON, _ := json.Marshal(normalizeActionItems(actions, mt.ID, mt.Title, mt.SpaceSlug))
	if rawSegments == nil {
		rawSegments = []ASRPluginSegment{}
	}
	if centroids == nil {
		centroids = map[string][]float32{}
	}
	if matches == nil {
		matches = map[string]ASRPluginSpeakerMatch{}
	}
	rawJSON, _ := json.Marshal(rawSegments)
	centJSON, _ := json.Marshal(centroids)
	matchJSON, _ := json.Marshal(matches)
	tokenSrc := BuildMeetingSearchTokenSource(mt.Title, mt.EnhancedMD, mt.UserNotesMD, transcriptMD)
	const q = `
UPDATE app_workspace_meetings.meetings
SET transcript_md=$2, segments_json=$3, summary_json=$4, keywords_json=$5, action_items=$6,
    raw_segments_json=$7, speaker_centroids_json=$8, speaker_matches_json=$9,
    search_tokens=to_tsvector('simple', $10), updated_at=now()
WHERE id=$1::uuid`
	if _, err := s.pool.Exec(ctx, q, mt.ID, transcriptMD, segsJSON, sumJSON, kwJSON, actJSON, rawJSON, centJSON, matchJSON, tokenSrc); err != nil {
		return nil, err
	}
	return s.GetMeeting(ctx, mt.ID)
}

// --- Voiceprints (PGStore) ---

func (s *PGStore) GetVoiceprintPolicy(ctx context.Context, orgID string) (VoiceprintPolicyState, error) {
	orgID = strings.TrimSpace(orgID)
	def := VoiceprintPolicyState{OrgID: orgID, Policy: VoiceprintPolicyDisabled}
	if !suitekit.IsUUID(orgID) {
		return def, nil
	}
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	var policy string
	var updatedBy *string
	var updatedAt time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT policy, updated_by::text, updated_at
		FROM app_workspace_meetings.org_voiceprint_policies
		WHERE org_id = $1::uuid
	`, orgID).Scan(&policy, &updatedBy, &updatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return def, nil
		}
		return def, err
	}
	st := VoiceprintPolicyState{OrgID: orgID, Policy: policy, UpdatedAt: &updatedAt}
	if updatedBy != nil {
		st.UpdatedBy = *updatedBy
	}
	return st, nil
}

func (s *PGStore) SetVoiceprintPolicy(ctx context.Context, orgID, policy, actorUserID string, now time.Time) (VoiceprintPolicyState, error) {
	orgID = strings.TrimSpace(orgID)
	if !suitekit.IsUUID(orgID) {
		return VoiceprintPolicyState{}, fmt.Errorf("%w: invalid org_id %q", ErrInvalidInput, orgID)
	}
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	var savedPolicy string
	var savedBy *string
	var savedAt time.Time
	err := s.pool.QueryRow(ctx, `
		INSERT INTO app_workspace_meetings.org_voiceprint_policies (org_id, policy, updated_by, updated_at)
		VALUES ($1::uuid, $2, $3::uuid, $4)
		ON CONFLICT (org_id) DO UPDATE SET
			policy = EXCLUDED.policy,
			updated_by = EXCLUDED.updated_by,
			updated_at = EXCLUDED.updated_at
		RETURNING policy, updated_by::text, updated_at
	`, orgID, policy, pgNullableUUID(actorUserID), now.UTC()).Scan(&savedPolicy, &savedBy, &savedAt)
	if err != nil {
		return VoiceprintPolicyState{}, err
	}
	st := VoiceprintPolicyState{OrgID: orgID, Policy: savedPolicy, UpdatedAt: &savedAt}
	if savedBy != nil {
		st.UpdatedBy = *savedBy
	}
	return st, nil
}

func scanPGVoiceprintRow(row rowScanner) (SpeakerVoiceprint, error) {
	var vp SpeakerVoiceprint
	var ownerPtr, linkedPtr *string
	var rawAliases, rawCentroid []byte
	if err := row.Scan(
		&vp.ID, &vp.OrgID, &ownerPtr, &linkedPtr,
		&vp.DisplayName, &vp.Role, &rawAliases, &vp.EmbeddingModelID, &rawCentroid,
		&vp.AutoUpdate, &vp.ConsentSource, &vp.CreatedAt, &vp.UpdatedAt, &vp.PrototypeCount,
	); err != nil {
		return SpeakerVoiceprint{}, err
	}
	if ownerPtr != nil {
		vp.OwnerUserID = *ownerPtr
	}
	if linkedPtr != nil {
		vp.LinkedUserID = *linkedPtr
	}
	_ = json.Unmarshal(rawAliases, &vp.Aliases)
	if vp.Aliases == nil {
		vp.Aliases = []string{}
	}
	vp.Centroid = decodeFloat32Vec(rawCentroid)
	vp.CentroidDim = len(vp.Centroid)
	return vp, nil
}

func (s *PGStore) ListVoiceprints(ctx context.Context, orgID, ownerUserID string) ([]SpeakerVoiceprint, error) {
	orgID = strings.TrimSpace(orgID)
	if !suitekit.IsUUID(orgID) {
		return []SpeakerVoiceprint{}, nil
	}
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	var (
		rows pgx.Rows
		err  error
	)
	if ownerUserID != "" {
		if !suitekit.IsUUID(ownerUserID) {
			return []SpeakerVoiceprint{}, nil
		}
		rows, err = s.pool.Query(ctx, `
			SELECT sv.id::text, sv.org_id::text, sv.owner_user_id::text, sv.linked_user_id::text,
			       sv.display_name, sv.role, sv.aliases, sv.embedding_model_id, sv.centroid_vec,
			       sv.auto_update, sv.consent_source, sv.created_at, sv.updated_at,
			       (SELECT COUNT(*)::int FROM app_workspace_meetings.voiceprint_prototypes vp WHERE vp.voiceprint_id = sv.id) AS proto_count
			FROM app_workspace_meetings.speaker_voiceprints sv
			WHERE sv.org_id = $1::uuid AND sv.owner_user_id = $2::uuid
			ORDER BY sv.updated_at DESC, sv.id DESC
		`, orgID, ownerUserID)
	} else {
		rows, err = s.pool.Query(ctx, `
			SELECT sv.id::text, sv.org_id::text, sv.owner_user_id::text, sv.linked_user_id::text,
			       sv.display_name, sv.role, sv.aliases, sv.embedding_model_id, sv.centroid_vec,
			       sv.auto_update, sv.consent_source, sv.created_at, sv.updated_at,
			       (SELECT COUNT(*)::int FROM app_workspace_meetings.voiceprint_prototypes vp WHERE vp.voiceprint_id = sv.id) AS proto_count
			FROM app_workspace_meetings.speaker_voiceprints sv
			WHERE sv.org_id = $1::uuid
			ORDER BY sv.updated_at DESC, sv.id DESC
		`, orgID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]SpeakerVoiceprint, 0)
	for rows.Next() {
		vp, scanErr := scanPGVoiceprintRow(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, vp)
	}
	return out, rows.Err()
}

func (s *PGStore) ListVoiceprintsWithPrototypes(ctx context.Context, orgID, ownerUserID string) ([]SpeakerVoiceprint, error) {
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	items, err := s.ListVoiceprints(ctx, orgID, ownerUserID)
	if err != nil || len(items) == 0 {
		return items, err
	}
	ids := make([]string, len(items))
	byID := make(map[string]int, len(items))
	for i := range items {
		ids[i] = items[i].ID
		byID[items[i].ID] = i
	}
	rows, err := s.pool.Query(ctx, `
		SELECT voiceprint_id::text, proto_vec
		FROM app_workspace_meetings.voiceprint_prototypes
		WHERE org_id = $1::uuid AND voiceprint_id = ANY($2::uuid[])
		ORDER BY created_at ASC
	`, orgID, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var vpID string
		var raw []byte
		if scanErr := rows.Scan(&vpID, &raw); scanErr != nil {
			return nil, scanErr
		}
		if idx, ok := byID[vpID]; ok {
			vec := decodeFloat32Vec(raw)
			if len(vec) > 0 && len(items[idx].Prototypes) < MaxVoiceprintPrototypes {
				items[idx].Prototypes = append(items[idx].Prototypes, vec)
			}
		}
	}
	return items, rows.Err()
}

func (s *PGStore) GetVoiceprint(ctx context.Context, orgID, voiceprintID string) (*SpeakerVoiceprint, error) {
	if !suitekit.IsUUID(orgID) || !suitekit.IsUUID(voiceprintID) {
		return nil, ErrNotFound
	}
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	row := s.pool.QueryRow(ctx, `
		SELECT sv.id::text, sv.org_id::text, sv.owner_user_id::text, sv.linked_user_id::text,
		       sv.display_name, sv.role, sv.aliases, sv.embedding_model_id, sv.centroid_vec,
		       sv.auto_update, sv.consent_source, sv.created_at, sv.updated_at,
		       (SELECT COUNT(*)::int FROM app_workspace_meetings.voiceprint_prototypes vp WHERE vp.voiceprint_id = sv.id) AS proto_count
		FROM app_workspace_meetings.speaker_voiceprints sv
		WHERE sv.id = $1::uuid AND sv.org_id = $2::uuid
	`, voiceprintID, orgID)
	vp, err := scanPGVoiceprintRow(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &vp, nil
}

func (s *PGStore) FindVoiceprintByDisplayName(ctx context.Context, orgID, displayName, ownerUserID string) (*SpeakerVoiceprint, error) {
	if !suitekit.IsUUID(orgID) {
		return nil, nil
	}
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	var row pgx.Row
	if ownerUserID != "" && suitekit.IsUUID(ownerUserID) {
		row = s.pool.QueryRow(ctx, `
			SELECT sv.id::text, sv.org_id::text, sv.owner_user_id::text, sv.linked_user_id::text,
			       sv.display_name, sv.role, sv.aliases, sv.embedding_model_id, sv.centroid_vec,
			       sv.auto_update, sv.consent_source, sv.created_at, sv.updated_at,
			       (SELECT COUNT(*)::int FROM app_workspace_meetings.voiceprint_prototypes vp WHERE vp.voiceprint_id = sv.id) AS proto_count
			FROM app_workspace_meetings.speaker_voiceprints sv
			WHERE sv.org_id = $1::uuid AND sv.owner_user_id = $2::uuid AND LOWER(sv.display_name) = LOWER($3)
			LIMIT 1
		`, orgID, ownerUserID, displayName)
	} else {
		row = s.pool.QueryRow(ctx, `
			SELECT sv.id::text, sv.org_id::text, sv.owner_user_id::text, sv.linked_user_id::text,
			       sv.display_name, sv.role, sv.aliases, sv.embedding_model_id, sv.centroid_vec,
			       sv.auto_update, sv.consent_source, sv.created_at, sv.updated_at,
			       (SELECT COUNT(*)::int FROM app_workspace_meetings.voiceprint_prototypes vp WHERE vp.voiceprint_id = sv.id) AS proto_count
			FROM app_workspace_meetings.speaker_voiceprints sv
			WHERE sv.org_id = $1::uuid AND LOWER(sv.display_name) = LOWER($2)
			LIMIT 1
		`, orgID, displayName)
	}
	vp, err := scanPGVoiceprintRow(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &vp, nil
}

func (s *PGStore) CreateVoiceprint(ctx context.Context, vp SpeakerVoiceprint, sourceTag string) (*SpeakerVoiceprint, error) {
	if !suitekit.IsUUID(vp.OrgID) {
		return nil, fmt.Errorf("%w: org_id must be a valid UUID", ErrInvalidInput)
	}
	ctx = suitekit.WithTenantContextIfMissing(ctx, vp.OrgID, "")
	aliasesJSON, _ := json.Marshal(normalizeUniqueStrings(vp.Aliases))
	encodedVec := encodeFloat32Vec(vp.Centroid)
	now := vp.CreatedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var out SpeakerVoiceprint
	var ownerPtr, linkedPtr *string
	var rawAliases, rawCentroid []byte
	err = tx.QueryRow(ctx, `
		INSERT INTO app_workspace_meetings.speaker_voiceprints (
			org_id, owner_user_id, linked_user_id, display_name, role,
			aliases, embedding_model_id, centroid_vec, auto_update, consent_source,
			created_at, updated_at
		)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6::jsonb, $7, $8, $9, $10, $11, $11)
		RETURNING id::text, org_id::text, owner_user_id::text, linked_user_id::text,
		          display_name, role, aliases, embedding_model_id, centroid_vec,
		          auto_update, consent_source, created_at, updated_at
	`, vp.OrgID, pgNullableUUID(vp.OwnerUserID), pgNullableUUID(vp.LinkedUserID),
		vp.DisplayName, vp.Role, string(aliasesJSON), vp.EmbeddingModelID, encodedVec,
		vp.AutoUpdate, vp.ConsentSource, now).Scan(
		&out.ID, &out.OrgID, &ownerPtr, &linkedPtr,
		&out.DisplayName, &out.Role, &rawAliases, &out.EmbeddingModelID, &rawCentroid,
		&out.AutoUpdate, &out.ConsentSource, &out.CreatedAt, &out.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO app_workspace_meetings.voiceprint_prototypes (voiceprint_id, org_id, source_tag, proto_vec, created_at)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5)
	`, out.ID, vp.OrgID, sourceTag, encodedVec, now); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if ownerPtr != nil {
		out.OwnerUserID = *ownerPtr
	}
	if linkedPtr != nil {
		out.LinkedUserID = *linkedPtr
	}
	_ = json.Unmarshal(rawAliases, &out.Aliases)
	if out.Aliases == nil {
		out.Aliases = []string{}
	}
	out.Centroid = decodeFloat32Vec(rawCentroid)
	out.CentroidDim = len(out.Centroid)
	out.PrototypeCount = 1
	out.Prototypes = [][]float32{out.Centroid}
	return &out, nil
}

func (s *PGStore) AddVoiceprintPrototype(ctx context.Context, orgID, voiceprintID, sourceTag string, vec []float32, emaAlpha float64, now time.Time) (*SpeakerVoiceprint, error) {
	if !suitekit.IsUUID(orgID) || !suitekit.IsUUID(voiceprintID) {
		return nil, ErrNotFound
	}
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var curCentroidRaw []byte
	var autoUpdate bool
	err = tx.QueryRow(ctx, `
		SELECT centroid_vec, auto_update
		FROM app_workspace_meetings.speaker_voiceprints
		WHERE id = $1::uuid AND org_id = $2::uuid
		FOR UPDATE
	`, voiceprintID, orgID).Scan(&curCentroidRaw, &autoUpdate)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}

	type protoRow struct {
		id  string
		vec []float32
	}
	rows, err := tx.Query(ctx, `
		SELECT id::text, proto_vec
		FROM app_workspace_meetings.voiceprint_prototypes
		WHERE voiceprint_id = $1::uuid AND org_id = $2::uuid
		ORDER BY created_at ASC, id ASC
	`, voiceprintID, orgID)
	if err != nil {
		return nil, err
	}
	var existing []protoRow
	for rows.Next() {
		var r protoRow
		var raw []byte
		if scanErr := rows.Scan(&r.id, &raw); scanErr != nil {
			rows.Close()
			return nil, scanErr
		}
		r.vec = decodeFloat32Vec(raw)
		existing = append(existing, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var newID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO app_workspace_meetings.voiceprint_prototypes (voiceprint_id, org_id, source_tag, proto_vec, created_at)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5)
		RETURNING id::text
	`, voiceprintID, orgID, sourceTag, encodeFloat32Vec(vec), now.UTC()).Scan(&newID); err != nil {
		return nil, err
	}
	existing = append(existing, protoRow{id: newID, vec: vec})

	for len(existing) > MaxVoiceprintPrototypes {
		vecs := make([][]float32, len(existing))
		for i, it := range existing {
			vecs[i] = it.vec
		}
		dropIdx := findMostRedundantOlderIndex(vecs)
		if _, err := tx.Exec(ctx, `DELETE FROM app_workspace_meetings.voiceprint_prototypes WHERE id = $1::uuid`, existing[dropIdx].id); err != nil {
			return nil, err
		}
		existing = append(existing[:dropIdx], existing[dropIdx+1:]...)
	}

	curCentroid := decodeFloat32Vec(curCentroidRaw)
	updatedCentroid := curCentroid
	if autoUpdate || len(curCentroid) != len(vec) {
		updatedCentroid = emaUpdateCentroid(curCentroid, vec, emaAlpha)
	}

	var vp SpeakerVoiceprint
	var ownerPtr, linkedPtr *string
	var rawAliases, rawCentroid []byte
	err = tx.QueryRow(ctx, `
		UPDATE app_workspace_meetings.speaker_voiceprints
		SET centroid_vec = $3, updated_at = $4
		WHERE id = $1::uuid AND org_id = $2::uuid
		RETURNING id::text, org_id::text, owner_user_id::text, linked_user_id::text,
		          display_name, role, aliases, embedding_model_id, centroid_vec,
		          auto_update, consent_source, created_at, updated_at
	`, voiceprintID, orgID, encodeFloat32Vec(updatedCentroid), now.UTC()).Scan(
		&vp.ID, &vp.OrgID, &ownerPtr, &linkedPtr,
		&vp.DisplayName, &vp.Role, &rawAliases, &vp.EmbeddingModelID, &rawCentroid,
		&vp.AutoUpdate, &vp.ConsentSource, &vp.CreatedAt, &vp.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if ownerPtr != nil {
		vp.OwnerUserID = *ownerPtr
	}
	if linkedPtr != nil {
		vp.LinkedUserID = *linkedPtr
	}
	_ = json.Unmarshal(rawAliases, &vp.Aliases)
	if vp.Aliases == nil {
		vp.Aliases = []string{}
	}
	vp.Centroid = decodeFloat32Vec(rawCentroid)
	vp.CentroidDim = len(vp.Centroid)
	vp.PrototypeCount = len(existing)
	return &vp, nil
}

func (s *PGStore) DeleteVoiceprint(ctx context.Context, orgID, voiceprintID string) error {
	if !suitekit.IsUUID(orgID) || !suitekit.IsUUID(voiceprintID) {
		return ErrNotFound
	}
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `DELETE FROM app_workspace_meetings.voiceprint_prototypes WHERE voiceprint_id = $1::uuid AND org_id = $2::uuid`, voiceprintID, orgID); err != nil {
		return err
	}
	ct, err := tx.Exec(ctx, `DELETE FROM app_workspace_meetings.speaker_voiceprints WHERE id = $1::uuid AND org_id = $2::uuid`, voiceprintID, orgID)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return tx.Commit(ctx)
}

// --- Glossary & Evolution (PGStore) ---

func (s *PGStore) ListGlossaryTerms(ctx context.Context, orgID, spaceID, spaceSlug, kind string) ([]GlossaryTerm, error) {
	orgID = strings.TrimSpace(orgID)
	if !suitekit.IsUUID(orgID) {
		return []GlossaryTerm{}, nil
	}
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	slugExpr := "''::text"
	if s.glossaryHasSpaceSlug {
		slugExpr = "space_slug"
	}
	var (
		rows pgx.Rows
		err  error
	)
	if s.glossaryHasSpaceSlug {
		q := fmt.Sprintf(`
			SELECT id::text, org_id::text, space_id::text, %s, kind, term, wrong_pattern, right_text,
			       match_mode, weight, hits, enabled, created_by::text, created_at, updated_at
			FROM app_workspace_meetings.asr_glossary_terms
			WHERE org_id = $1::uuid
			  AND ($2::uuid IS NULL OR space_id IS NULL OR space_id = $2::uuid)
			  AND ($3 = '' OR space_slug = '' OR space_slug = $3)
			  AND ($4 = '' OR kind = $4)
			ORDER BY weight DESC, hits DESC, updated_at DESC
		`, slugExpr)
		rows, err = s.pool.Query(ctx, q, orgID, pgNullableUUID(spaceID), strings.TrimSpace(spaceSlug), strings.ToLower(strings.TrimSpace(kind)))
	} else {
		q := fmt.Sprintf(`
			SELECT id::text, org_id::text, space_id::text, %s, kind, term, wrong_pattern, right_text,
			       match_mode, weight, hits, enabled, created_by::text, created_at, updated_at
			FROM app_workspace_meetings.asr_glossary_terms
			WHERE org_id = $1::uuid
			  AND ($2::uuid IS NULL OR space_id IS NULL OR space_id = $2::uuid)
			  AND ($3 = '' OR kind = $3)
			ORDER BY weight DESC, hits DESC, updated_at DESC
		`, slugExpr)
		rows, err = s.pool.Query(ctx, q, orgID, pgNullableUUID(spaceID), strings.ToLower(strings.TrimSpace(kind)))
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]GlossaryTerm, 0)
	for rows.Next() {
		var g GlossaryTerm
		var spPtr, cbPtr *string
		if err := rows.Scan(
			&g.ID, &g.OrgID, &spPtr, &g.SpaceSlug, &g.Kind, &g.Term, &g.WrongPattern, &g.RightText,
			&g.MatchMode, &g.Weight, &g.Hits, &g.Enabled, &cbPtr, &g.CreatedAt, &g.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if spPtr != nil {
			g.SpaceID = *spPtr
		}
		if cbPtr != nil {
			g.CreatedBy = *cbPtr
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *PGStore) GetGlossaryTerm(ctx context.Context, orgID, termID string) (*GlossaryTerm, error) {
	if !suitekit.IsUUID(orgID) || !suitekit.IsUUID(termID) {
		return nil, ErrNotFound
	}
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	slugExpr := "''::text"
	if s.glossaryHasSpaceSlug {
		slugExpr = "space_slug"
	}
	q := fmt.Sprintf(`
		SELECT id::text, org_id::text, space_id::text, %s, kind, term, wrong_pattern, right_text,
		       match_mode, weight, hits, enabled, created_by::text, created_at, updated_at
		FROM app_workspace_meetings.asr_glossary_terms
		WHERE id = $1::uuid AND org_id = $2::uuid
	`, slugExpr)
	var g GlossaryTerm
	var spPtr, cbPtr *string
	err := s.pool.QueryRow(ctx, q, termID, orgID).Scan(
		&g.ID, &g.OrgID, &spPtr, &g.SpaceSlug, &g.Kind, &g.Term, &g.WrongPattern, &g.RightText,
		&g.MatchMode, &g.Weight, &g.Hits, &g.Enabled, &cbPtr, &g.CreatedAt, &g.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if spPtr != nil {
		g.SpaceID = *spPtr
	}
	if cbPtr != nil {
		g.CreatedBy = *cbPtr
	}
	return &g, nil
}

func (s *PGStore) CreateGlossaryTerm(ctx context.Context, term GlossaryTerm) (*GlossaryTerm, error) {
	if !suitekit.IsUUID(term.OrgID) {
		return nil, fmt.Errorf("%w: org_id must be a valid UUID", ErrInvalidInput)
	}
	ctx = suitekit.WithTenantContextIfMissing(ctx, term.OrgID, "")
	now := time.Now().UTC()
	var g GlossaryTerm
	var spPtr, cbPtr *string
	var err error
	if s.glossaryHasSpaceSlug {
		err = s.pool.QueryRow(ctx, `
			INSERT INTO app_workspace_meetings.asr_glossary_terms (
				org_id, space_id, space_slug, kind, term, wrong_pattern, right_text,
				match_mode, weight, hits, enabled, created_by, created_at, updated_at
			)
			VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, $9, 0, $10, $11::uuid, $12, $12)
			RETURNING id::text, org_id::text, space_id::text, space_slug, kind, term, wrong_pattern, right_text,
			          match_mode, weight, hits, enabled, created_by::text, created_at, updated_at
		`, term.OrgID, pgNullableUUID(term.SpaceID), term.SpaceSlug, term.Kind, term.Term, term.WrongPattern, term.RightText,
			term.MatchMode, term.Weight, term.Enabled, pgNullableUUID(term.CreatedBy), now).Scan(
			&g.ID, &g.OrgID, &spPtr, &g.SpaceSlug, &g.Kind, &g.Term, &g.WrongPattern, &g.RightText,
			&g.MatchMode, &g.Weight, &g.Hits, &g.Enabled, &cbPtr, &g.CreatedAt, &g.UpdatedAt,
		)
	} else {
		err = s.pool.QueryRow(ctx, `
			INSERT INTO app_workspace_meetings.asr_glossary_terms (
				org_id, space_id, kind, term, wrong_pattern, right_text,
				match_mode, weight, hits, enabled, created_by, created_at, updated_at
			)
			VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, 0, $9, $10::uuid, $11, $11)
			RETURNING id::text, org_id::text, space_id::text, ''::text, kind, term, wrong_pattern, right_text,
			          match_mode, weight, hits, enabled, created_by::text, created_at, updated_at
		`, term.OrgID, pgNullableUUID(term.SpaceID), term.Kind, term.Term, term.WrongPattern, term.RightText,
			term.MatchMode, term.Weight, term.Enabled, pgNullableUUID(term.CreatedBy), now).Scan(
			&g.ID, &g.OrgID, &spPtr, &g.SpaceSlug, &g.Kind, &g.Term, &g.WrongPattern, &g.RightText,
			&g.MatchMode, &g.Weight, &g.Hits, &g.Enabled, &cbPtr, &g.CreatedAt, &g.UpdatedAt,
		)
	}
	if err != nil {
		return nil, err
	}
	if spPtr != nil {
		g.SpaceID = *spPtr
	}
	if cbPtr != nil {
		g.CreatedBy = *cbPtr
	}
	return &g, nil
}

func (s *PGStore) DeleteGlossaryTerm(ctx context.Context, orgID, termID string) error {
	if !suitekit.IsUUID(orgID) || !suitekit.IsUUID(termID) {
		return ErrNotFound
	}
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	ct, err := s.pool.Exec(ctx, `DELETE FROM app_workspace_meetings.asr_glossary_terms WHERE id = $1::uuid AND org_id = $2::uuid`, termID, orgID)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PGStore) ListEvolutionCandidates(ctx context.Context, orgID, status string) ([]EvolutionCandidate, error) {
	orgID = strings.TrimSpace(orgID)
	if !suitekit.IsUUID(orgID) {
		return []EvolutionCandidate{}, nil
	}
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	slugExpr := "''::text"
	if s.evolutionHasSpaceSlug {
		slugExpr = "space_slug"
	}
	q := fmt.Sprintf(`
		SELECT id::text, org_id::text, space_id::text, %s, meeting_id::text,
		       wrong_text, right_text, occurrences, pinyin_match, pinyin_near,
		       status, reviewed_by::text, created_at, updated_at
		FROM app_workspace_meetings.asr_evolution_candidates
		WHERE org_id = $1::uuid
		  AND ($2 = '' OR status = $2)
		ORDER BY updated_at DESC, id DESC
		LIMIT 200
	`, slugExpr)
	rows, err := s.pool.Query(ctx, q, orgID, strings.ToLower(strings.TrimSpace(status)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]EvolutionCandidate, 0)
	for rows.Next() {
		var c EvolutionCandidate
		var spPtr, mPtr, rbPtr *string
		if err := rows.Scan(
			&c.ID, &c.OrgID, &spPtr, &c.SpaceSlug, &mPtr,
			&c.WrongText, &c.RightText, &c.Occurrences, &c.PinyinMatch, &c.PinyinNear,
			&c.Status, &rbPtr, &c.CreatedAt, &c.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if spPtr != nil {
			c.SpaceID = *spPtr
		}
		if mPtr != nil {
			c.MeetingID = *mPtr
		}
		if rbPtr != nil {
			c.ReviewedBy = *rbPtr
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *PGStore) UpsertEvolutionCandidate(ctx context.Context, orgID, spaceID, spaceSlug, meetingID string, item ASRPluginDiffCandidate, now time.Time) (*EvolutionCandidate, error) {
	if !suitekit.IsUUID(orgID) {
		return nil, fmt.Errorf("%w: org_id must be a valid UUID", ErrInvalidInput)
	}
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	slugExpr := "''::text"
	if s.evolutionHasSpaceSlug {
		slugExpr = "space_slug"
	}
	var existingID string
	err := s.pool.QueryRow(ctx, `
		SELECT id::text
		FROM app_workspace_meetings.asr_evolution_candidates
		WHERE org_id = $1::uuid
		  AND (space_id IS NOT DISTINCT FROM $2::uuid)
		  AND wrong_text = $3
		  AND right_text = $4
		  AND status = 'pending'
		ORDER BY updated_at DESC
		LIMIT 1
	`, orgID, pgNullableUUID(spaceID), item.Wrong, item.Right).Scan(&existingID)

	var c EvolutionCandidate
	var spPtr, mPtr, rbPtr *string
	if err == nil && existingID != "" {
		q := fmt.Sprintf(`
			UPDATE app_workspace_meetings.asr_evolution_candidates
			SET occurrences = occurrences + $2,
			    meeting_id = COALESCE($3::uuid, meeting_id),
			    pinyin_match = pinyin_match OR $4,
			    pinyin_near = pinyin_near OR $5,
			    updated_at = $6
			WHERE id = $1::uuid
			RETURNING id::text, org_id::text, space_id::text, %s, meeting_id::text,
			          wrong_text, right_text, occurrences, pinyin_match, pinyin_near,
			          status, reviewed_by::text, created_at, updated_at
		`, slugExpr)
		err = s.pool.QueryRow(ctx, q, existingID, item.Occurrences, pgNullableUUID(meetingID), item.PinyinMatch, item.PinyinNear, now.UTC()).Scan(
			&c.ID, &c.OrgID, &spPtr, &c.SpaceSlug, &mPtr,
			&c.WrongText, &c.RightText, &c.Occurrences, &c.PinyinMatch, &c.PinyinNear,
			&c.Status, &rbPtr, &c.CreatedAt, &c.UpdatedAt,
		)
	} else if errors.Is(err, pgx.ErrNoRows) {
		if s.evolutionHasSpaceSlug {
			err = s.pool.QueryRow(ctx, `
				INSERT INTO app_workspace_meetings.asr_evolution_candidates (
					org_id, space_id, space_slug, meeting_id,
					wrong_text, right_text, occurrences,
					pinyin_match, pinyin_near, status, created_at, updated_at
				)
				VALUES ($1::uuid, $2::uuid, $3, $4::uuid, $5, $6, $7, $8, $9, 'pending', $10, $10)
				RETURNING id::text, org_id::text, space_id::text, space_slug, meeting_id::text,
				          wrong_text, right_text, occurrences, pinyin_match, pinyin_near,
				          status, reviewed_by::text, created_at, updated_at
			`, orgID, pgNullableUUID(spaceID), spaceSlug, pgNullableUUID(meetingID),
				item.Wrong, item.Right, item.Occurrences, item.PinyinMatch, item.PinyinNear, now.UTC()).Scan(
				&c.ID, &c.OrgID, &spPtr, &c.SpaceSlug, &mPtr,
				&c.WrongText, &c.RightText, &c.Occurrences, &c.PinyinMatch, &c.PinyinNear,
				&c.Status, &rbPtr, &c.CreatedAt, &c.UpdatedAt,
			)
		} else {
			err = s.pool.QueryRow(ctx, `
				INSERT INTO app_workspace_meetings.asr_evolution_candidates (
					org_id, space_id, meeting_id,
					wrong_text, right_text, occurrences,
					pinyin_match, pinyin_near, status, created_at, updated_at
				)
				VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $7, $8, 'pending', $9, $9)
				RETURNING id::text, org_id::text, space_id::text, ''::text, meeting_id::text,
				          wrong_text, right_text, occurrences, pinyin_match, pinyin_near,
				          status, reviewed_by::text, created_at, updated_at
			`, orgID, pgNullableUUID(spaceID), pgNullableUUID(meetingID),
				item.Wrong, item.Right, item.Occurrences, item.PinyinMatch, item.PinyinNear, now.UTC()).Scan(
				&c.ID, &c.OrgID, &spPtr, &c.SpaceSlug, &mPtr,
				&c.WrongText, &c.RightText, &c.Occurrences, &c.PinyinMatch, &c.PinyinNear,
				&c.Status, &rbPtr, &c.CreatedAt, &c.UpdatedAt,
			)
		}
	}
	if err != nil {
		return nil, err
	}
	if spPtr != nil {
		c.SpaceID = *spPtr
	}
	if mPtr != nil {
		c.MeetingID = *mPtr
	}
	if rbPtr != nil {
		c.ReviewedBy = *rbPtr
	}
	return &c, nil
}

func (s *PGStore) UpdateEvolutionCandidateStatus(ctx context.Context, orgID, candidateID, status, reviewedBy string, now time.Time) (*EvolutionCandidate, error) {
	if !suitekit.IsUUID(orgID) || !suitekit.IsUUID(candidateID) {
		return nil, fmt.Errorf("%w: evolution candidate %q", ErrNotFound, candidateID)
	}
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	slugExpr := "''::text"
	if s.evolutionHasSpaceSlug {
		slugExpr = "space_slug"
	}
	q := fmt.Sprintf(`
		UPDATE app_workspace_meetings.asr_evolution_candidates
		SET status = $3, reviewed_by = $4::uuid, updated_at = $5
		WHERE id = $1::uuid AND org_id = $2::uuid
		RETURNING id::text, org_id::text, space_id::text, %s, meeting_id::text,
		          wrong_text, right_text, occurrences, pinyin_match, pinyin_near,
		          status, reviewed_by::text, created_at, updated_at
	`, slugExpr)
	var c EvolutionCandidate
	var spPtr, mPtr, rbPtr *string
	err := s.pool.QueryRow(ctx, q, candidateID, orgID, status, pgNullableUUID(reviewedBy), now.UTC()).Scan(
		&c.ID, &c.OrgID, &spPtr, &c.SpaceSlug, &mPtr,
		&c.WrongText, &c.RightText, &c.Occurrences, &c.PinyinMatch, &c.PinyinNear,
		&c.Status, &rbPtr, &c.CreatedAt, &c.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: evolution candidate %q", ErrNotFound, candidateID)
	}
	if err != nil {
		return nil, err
	}
	if spPtr != nil {
		c.SpaceID = *spPtr
	}
	if mPtr != nil {
		c.MeetingID = *mPtr
	}
	if rbPtr != nil {
		c.ReviewedBy = *rbPtr
	}
	return &c, nil
}

// --- Capture Sessions & Audio Segments (PGStore) ---

func (s *PGStore) captureSelectCols(prefix string) string {
	slugExpr := "''::text"
	if s.captureHasSpaceSlug {
		slugExpr = prefix + "space_slug"
	}
	gapsExpr := "'[]'::jsonb"
	if s.captureHasCoverageGaps {
		gapsExpr = fmt.Sprintf("COALESCE(%scoverage_gaps, '[]'::jsonb)", prefix)
	}
	return fmt.Sprintf(`
		%sid::text, %sorg_id::text, %sspace_id::text, %s,
		%suser_id::text, %sdevice_id, %ssource_type, %schannel_layout,
		%sstarted_at, %sended_at, %sstatus,
		%smeeting_id::text, %sdedup_group_id::text, %sprimary_session_id::text,
		%squality_score, %s, COALESCE(%smetadata_json, '{}'::jsonb),
		%screated_at, %supdated_at`,
		prefix, prefix, prefix, slugExpr,
		prefix, prefix, prefix, prefix,
		prefix, prefix, prefix,
		prefix, prefix, prefix,
		prefix, gapsExpr, prefix,
		prefix, prefix,
	)
}

func scanPGCaptureSession(row rowScanner) (CaptureSession, error) {
	var cs CaptureSession
	var userPtr, meetingPtr, groupPtr, primaryPtr *string
	var gapsRaw, metaRaw []byte
	if err := row.Scan(
		&cs.ID, &cs.OrgID, &cs.SpaceID, &cs.SpaceSlug,
		&userPtr, &cs.DeviceID, &cs.SourceType, &cs.ChannelLayout,
		&cs.StartedAt, &cs.EndedAt, &cs.Status,
		&meetingPtr, &groupPtr, &primaryPtr,
		&cs.QualityScore, &gapsRaw, &metaRaw,
		&cs.CreatedAt, &cs.UpdatedAt,
	); err != nil {
		return CaptureSession{}, err
	}
	if len(gapsRaw) > 0 {
		_ = json.Unmarshal(gapsRaw, &cs.CoverageGaps)
		cs.CoverageGaps = normalizeCoverageGaps(cs.CoverageGaps)
	}
	if userPtr != nil {
		cs.UserID = *userPtr
	}
	if meetingPtr != nil {
		cs.MeetingID = *meetingPtr
	}
	if groupPtr != nil {
		cs.DedupGroupID = *groupPtr
	}
	if primaryPtr != nil {
		cs.PrimarySessionID = *primaryPtr
	}
	cs.IsPrimary = cs.Status != CaptureStatusMerged && (cs.PrimarySessionID == "" || cs.PrimarySessionID == cs.ID)
	if len(metaRaw) > 0 {
		_ = json.Unmarshal(metaRaw, &cs.Metadata)
	}
	if cs.Metadata == nil {
		cs.Metadata = map[string]any{}
	}
	return cs, nil
}

const pgAudioSegmentSelectCols = `
	id::text, session_id::text, org_id::text, seq_no,
	start_ms, end_ms, sha256, audio_fingerprint,
	vfs_file_id::text, duration_ms, size_bytes,
	dedup_status, duplicate_of_segment_id::text, created_at`

func scanPGAudioSegment(row rowScanner) (AudioSegment, error) {
	var seg AudioSegment
	var vfsPtr, dupPtr *string
	if err := row.Scan(
		&seg.ID, &seg.SessionID, &seg.OrgID, &seg.SeqNo,
		&seg.StartMS, &seg.EndMS, &seg.SHA256, &seg.AudioFingerprint,
		&vfsPtr, &seg.DurationMS, &seg.SizeBytes,
		&seg.DedupStatus, &dupPtr, &seg.CreatedAt,
	); err != nil {
		return AudioSegment{}, err
	}
	if vfsPtr != nil {
		seg.VFSFileID = *vfsPtr
	}
	if dupPtr != nil {
		seg.DuplicateOfSegmentID = *dupPtr
	}
	seg.IsDuplicate = seg.DedupStatus == SegmentDedupExact
	return seg, nil
}

func (s *PGStore) CreateCaptureSession(ctx context.Context, cs CaptureSession) (*CaptureSession, error) {
	if !suitekit.IsUUID(cs.OrgID) || !suitekit.IsUUID(cs.SpaceID) {
		return nil, fmt.Errorf("%w: org_id and space_id must be valid UUIDs", ErrInvalidInput)
	}
	ctx = suitekit.WithTenantContextIfMissing(ctx, cs.OrgID, "")
	metaBytes, _ := json.Marshal(cloneMetadataMap(cs.Metadata))
	gapsBytes, _ := json.Marshal(normalizeCoverageGaps(cs.CoverageGaps))
	now := cs.CreatedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}

	cols := []string{"org_id", "space_id"}
	vals := []string{"$1::uuid", "$2::uuid"}
	args := []any{cs.OrgID, cs.SpaceID}
	addArg := func(col, cast string, v any) {
		cols = append(cols, col)
		args = append(args, v)
		idx := len(args)
		if cast == "" {
			vals = append(vals, fmt.Sprintf("$%d", idx))
		} else {
			vals = append(vals, fmt.Sprintf("$%d%s", idx, cast))
		}
	}
	if s.captureHasSpaceSlug {
		addArg("space_slug", "", cs.SpaceSlug)
	}
	addArg("user_id", "::uuid", pgNullableUUID(cs.UserID))
	addArg("device_id", "", cs.DeviceID)
	addArg("source_type", "", cs.SourceType)
	addArg("channel_layout", "", cs.ChannelLayout)
	addArg("started_at", "", cs.StartedAt.UTC())
	addArg("status", "", CaptureStatusRecording)
	addArg("quality_score", "", cs.QualityScore)
	if s.captureHasCoverageGaps {
		addArg("coverage_gaps", "::jsonb", string(gapsBytes))
	}
	addArg("metadata_json", "::jsonb", string(metaBytes))
	addArg("created_at", "", now)
	addArg("updated_at", "", now)

	q := fmt.Sprintf("INSERT INTO app_workspace_meetings.capture_sessions (%s) VALUES (%s) RETURNING %s",
		strings.Join(cols, ", "), strings.Join(vals, ", "), s.captureSelectCols(""))
	out, err := scanPGCaptureSession(s.pool.QueryRow(ctx, q, args...))
	if err != nil {
		return nil, err
	}
	return &out, nil
}

type pgQueryExec interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (s *PGStore) listPGCaptureSegments(ctx context.Context, q pgQueryExec, sessionID string) ([]AudioSegment, error) {
	rows, err := q.Query(ctx, `
		SELECT `+pgAudioSegmentSelectCols+`
		FROM app_workspace_meetings.audio_segments
		WHERE session_id = $1::uuid
		ORDER BY seq_no ASC, created_at ASC
	`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AudioSegment, 0)
	for rows.Next() {
		seg, err := scanPGAudioSegment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, seg)
	}
	return out, rows.Err()
}

func (s *PGStore) GetCaptureSession(ctx context.Context, sessionID string) (*CaptureSessionDetail, error) {
	if !suitekit.IsUUID(sessionID) {
		return nil, fmt.Errorf("%w: capture session %q", ErrNotFound, sessionID)
	}
	q := fmt.Sprintf("SELECT %s FROM app_workspace_meetings.capture_sessions WHERE id = $1::uuid", s.captureSelectCols(""))
	cs, err := scanPGCaptureSession(s.pool.QueryRow(ctx, q, sessionID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: capture session %q", ErrNotFound, sessionID)
	}
	if err != nil {
		return nil, err
	}
	segs, err := s.listPGCaptureSegments(ctx, s.pool, cs.ID)
	if err != nil {
		return nil, err
	}
	return &CaptureSessionDetail{CaptureSession: cs, Segments: segs}, nil
}

func (s *PGStore) ListCaptureSessions(ctx context.Context, orgID, spaceSlug string, limit int) ([]CaptureSession, error) {
	orgID = strings.TrimSpace(orgID)
	if !suitekit.IsUUID(orgID) {
		return []CaptureSession{}, nil
	}
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	if limit <= 0 {
		limit = 50
	}
	var (
		rows pgx.Rows
		err  error
	)
	if s.captureHasSpaceSlug {
		q := fmt.Sprintf(`
			SELECT %s FROM app_workspace_meetings.capture_sessions
			WHERE org_id = $1::uuid AND ($2 = '' OR space_slug = $2)
			ORDER BY started_at DESC LIMIT $3
		`, s.captureSelectCols(""))
		rows, err = s.pool.Query(ctx, q, orgID, strings.TrimSpace(spaceSlug), limit)
	} else {
		q := fmt.Sprintf(`
			SELECT %s FROM app_workspace_meetings.capture_sessions
			WHERE org_id = $1::uuid
			ORDER BY started_at DESC LIMIT $2
		`, s.captureSelectCols(""))
		rows, err = s.pool.Query(ctx, q, orgID, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]CaptureSession, 0)
	for rows.Next() {
		cs, scanErr := scanPGCaptureSession(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, cs)
	}
	return out, rows.Err()
}

func (s *PGStore) AddCaptureSegment(ctx context.Context, spaceID string, seg AudioSegment, transcriptEntry *segmentTranscriptEntry) (*AudioSegment, error) {
	if !suitekit.IsUUID(seg.SessionID) || !suitekit.IsUUID(seg.OrgID) || !suitekit.IsUUID(spaceID) {
		return nil, fmt.Errorf("%w: invalid capture segment identifiers", ErrInvalidInput)
	}

	// L1 Check 1: idempotent retry on same (session_id, seq_no).
	existing, err := scanPGAudioSegment(s.pool.QueryRow(ctx, `
		SELECT `+pgAudioSegmentSelectCols+`
		FROM app_workspace_meetings.audio_segments
		WHERE session_id = $1::uuid AND seq_no = $2
	`, seg.SessionID, seg.SeqNo))
	if err == nil {
		origID := existing.ID
		if existing.DuplicateOfSegmentID != "" {
			origID = existing.DuplicateOfSegmentID
		}
		existing.DedupStatus = SegmentDedupExact
		existing.DuplicateOfSegmentID = origID
		existing.IsDuplicate = true
		return &existing, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}

	// L1 Check 2: exact SHA-256 match within same (org_id, space_id).
	var existingUniqueID string
	err = s.pool.QueryRow(ctx, `
		SELECT seg.id::text
		FROM app_workspace_meetings.audio_segments seg
		JOIN app_workspace_meetings.capture_sessions cs ON cs.id = seg.session_id
		WHERE cs.org_id = $1::uuid
		  AND cs.space_id = $2::uuid
		  AND seg.sha256 = $3
		  AND seg.dedup_status = 'unique'
		ORDER BY seg.created_at ASC, seg.id ASC
		LIMIT 1
	`, seg.OrgID, spaceID, seg.SHA256).Scan(&existingUniqueID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}

	dedupStatus := SegmentDedupUnique
	var dupOfArg any
	vfsArg := pgNullableUUID(seg.VFSFileID)
	if existingUniqueID != "" {
		dedupStatus = SegmentDedupExact
		dupOfArg = existingUniqueID
		vfsArg = nil
	}

	out, err := scanPGAudioSegment(s.pool.QueryRow(ctx, `
		INSERT INTO app_workspace_meetings.audio_segments (
			session_id, org_id, seq_no, start_ms, end_ms,
			sha256, audio_fingerprint, vfs_file_id,
			duration_ms, size_bytes, dedup_status, duplicate_of_segment_id, created_at
		)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8::uuid, $9, $10, $11, $12::uuid, $13)
		ON CONFLICT (session_id, seq_no) DO NOTHING
		RETURNING `+pgAudioSegmentSelectCols,
		seg.SessionID, seg.OrgID, seg.SeqNo, seg.StartMS, seg.EndMS,
		seg.SHA256, seg.AudioFingerprint, vfsArg,
		seg.DurationMS, seg.SizeBytes, dedupStatus, dupOfArg, seg.CreatedAt.UTC(),
	))
	if errors.Is(err, pgx.ErrNoRows) {
		retryExisting, rErr := scanPGAudioSegment(s.pool.QueryRow(ctx, `
			SELECT `+pgAudioSegmentSelectCols+`
			FROM app_workspace_meetings.audio_segments
			WHERE session_id = $1::uuid AND seq_no = $2
		`, seg.SessionID, seg.SeqNo))
		if rErr != nil {
			return nil, rErr
		}
		origID := retryExisting.ID
		if retryExisting.DuplicateOfSegmentID != "" {
			origID = retryExisting.DuplicateOfSegmentID
		}
		retryExisting.DedupStatus = SegmentDedupExact
		retryExisting.DuplicateOfSegmentID = origID
		retryExisting.IsDuplicate = true
		return &retryExisting, nil
	}
	if err != nil {
		return nil, err
	}

	if out.DedupStatus == SegmentDedupUnique && transcriptEntry != nil {
		rawEntry, _ := json.Marshal([]segmentTranscriptEntry{*transcriptEntry})
		_, _ = s.pool.Exec(ctx, `
			UPDATE app_workspace_meetings.capture_sessions
			SET metadata_json = jsonb_set(
				COALESCE(metadata_json, '{}'::jsonb),
				'{segment_transcripts}',
				COALESCE(metadata_json->'segment_transcripts', '[]'::jsonb) || $2::jsonb,
				true
			), updated_at = $3
			WHERE id = $1::uuid
		`, seg.SessionID, string(rawEntry), time.Now().UTC())
	}
	return &out, nil
}

func (s *PGStore) FinalizeCaptureSession(ctx context.Context, sessionID, actorUserID string, in FinalizeCaptureSessionInput, now time.Time) (*FinalizeCaptureSessionResult, error) {
	if !suitekit.IsUUID(sessionID) {
		return nil, fmt.Errorf("%w: capture session %q", ErrNotFound, sessionID)
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	qLock := fmt.Sprintf("SELECT %s FROM app_workspace_meetings.capture_sessions WHERE id = $1::uuid FOR UPDATE", s.captureSelectCols(""))
	sess, err := scanPGCaptureSession(tx.QueryRow(ctx, qLock, sessionID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: capture session %q", ErrNotFound, sessionID)
	}
	if err != nil {
		return nil, err
	}
	if sess.Status == CaptureStatusCancelled {
		return nil, fmt.Errorf("%w: cannot finalize cancelled capture session", ErrInvalidInput)
	}
	if sess.Status == CaptureStatusFinalized || sess.Status == CaptureStatusMerged {
		decision := DedupDecisionPrimary
		if sess.Status == CaptureStatusMerged || !sess.IsPrimary {
			decision = DedupDecisionSecondaryMerged
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return &FinalizeCaptureSessionResult{
			CaptureSession:        sess,
			TranscriptionEnqueued: false,
			DedupDecision:         decision,
		}, nil
	}

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "fdbase_ws_capture:"+sess.OrgID+":"+sess.SpaceID); err != nil {
		return nil, err
	}

	segs, err := s.listPGCaptureSegments(ctx, tx, sess.ID)
	if err != nil {
		return nil, err
	}

	endedAt := resolveSessionEndedAt(sess.StartedAt, in.EndedAt, in.TotalDurationMS, segs, now)
	if endedAt.Before(sess.StartedAt) {
		return nil, fmt.Errorf("%w: ended_at must be >= started_at", ErrInvalidInput)
	}
	sess.EndedAt = &endedAt
	if in.QualityScore != nil {
		sess.QualityScore = *in.QualityScore
	}

	meta := cloneMetadataMap(sess.Metadata)
	for k, v := range in.Metadata {
		meta[k] = v
	}
	if title := strings.TrimSpace(in.Title); title != "" {
		meta["title"] = title
	}
	if summary := strings.TrimSpace(in.Summary); summary != "" {
		meta["summary"] = summary
	}
	if fp := strings.TrimSpace(in.AudioFingerprint); fp != "" {
		meta["audio_fingerprint"] = fp
	}
	if in.TotalSegments > 0 {
		meta["total_segments"] = in.TotalSegments
	}
	if in.TotalDurationMS > 0 {
		meta["total_duration_ms"] = in.TotalDurationMS
	}
	sess.Metadata = meta
	if len(in.CoverageGaps) > 0 {
		sess.CoverageGaps = normalizeCoverageGaps(append(append([]CoverageGap(nil), sess.CoverageGaps...), in.CoverageGaps...))
	}
	gapsBytes, _ := json.Marshal(normalizeCoverageGaps(sess.CoverageGaps))
	metaBytes, _ := json.Marshal(sess.Metadata)

	sessFP := extractSessionFingerprint(sess.Metadata, segs)
	windowStart := sess.StartedAt.Add(-CaptureOverlapMaxOffset)
	windowEnd := endedAt.Add(CaptureOverlapMaxOffset)

	qCand := fmt.Sprintf(`
		SELECT %s FROM app_workspace_meetings.capture_sessions
		WHERE org_id = $1::uuid AND space_id = $2::uuid AND id != $3::uuid
		  AND status IN ('finalized', 'merged') AND ended_at IS NOT NULL
		  AND started_at <= $4 AND ended_at >= $5
		ORDER BY started_at ASC, id ASC
	`, s.captureSelectCols(""))
	candRows, err := tx.Query(ctx, qCand, sess.OrgID, sess.SpaceID, sess.ID, windowEnd, windowStart)
	if err != nil {
		return nil, err
	}
	var candidates []CaptureSession
	for candRows.Next() {
		c, scanErr := scanPGCaptureSession(candRows)
		if scanErr != nil {
			candRows.Close()
			return nil, scanErr
		}
		candidates = append(candidates, c)
	}
	candRows.Close()
	if err := candRows.Err(); err != nil {
		return nil, err
	}

	candSegsByID := make(map[string][]AudioSegment, len(candidates))
	for _, c := range candidates {
		cSegs, cErr := s.listPGCaptureSegments(ctx, tx, c.ID)
		if cErr != nil {
			return nil, cErr
		}
		candSegsByID[c.ID] = cSegs
	}

	matchedGroupID, matchedPrimary, groupMembers, matchedSim, rejectionReason, rejectionSim :=
		evaluateCaptureOverlapAndDedup(sess, endedAt, sessFP, candidates, candSegsByID)

	updateSessRow := func(status, meetingID, dedupGroupID, primaryID string) error {
		if s.captureHasCoverageGaps {
			_, err := tx.Exec(ctx, `
				UPDATE app_workspace_meetings.capture_sessions
				SET ended_at=$2, status=$3, meeting_id=$4::uuid, dedup_group_id=$5::uuid,
				    primary_session_id=$6::uuid, quality_score=$7, coverage_gaps=$8::jsonb,
				    metadata_json=$9::jsonb, updated_at=$10
				WHERE id=$1::uuid
			`, sess.ID, endedAt, status, pgNullableUUID(meetingID), pgNullableUUID(dedupGroupID),
				pgNullableUUID(primaryID), sess.QualityScore, string(gapsBytes), string(metaBytes), now.UTC())
			return err
		}
		_, err := tx.Exec(ctx, `
			UPDATE app_workspace_meetings.capture_sessions
			SET ended_at=$2, status=$3, meeting_id=$4::uuid, dedup_group_id=$5::uuid,
			    primary_session_id=$6::uuid, quality_score=$7,
			    metadata_json=$8::jsonb, updated_at=$9
			WHERE id=$1::uuid
		`, sess.ID, endedAt, status, pgNullableUUID(meetingID), pgNullableUUID(dedupGroupID),
			pgNullableUUID(primaryID), sess.QualityScore, string(metaBytes), now.UTC())
		return err
	}

	var (
		dedupDecision  string
		mergedIDs      []string
		primaryAudioID = firstUniqueSegmentVFSFileID(segs)
		transcriptRaw  = resolveCaptureTranscriptRaw(in.TranscriptRaw, sess.Metadata)
		meetingTitle   = resolveCaptureMeetingTitle(in.Title, sess.Metadata, sess.StartedAt)
		durationSec    = int(math.Round(endedAt.Sub(sess.StartedAt).Seconds()))
	)
	if durationSec < 0 {
		durationSec = 0
	}

	if matchedGroupID != "" {
		sess.DedupGroupID = matchedGroupID
		for _, gm := range groupMembers[matchedGroupID] {
			mergedIDs = append(mergedIDs, gm.ID)
		}
		if sessionOutranks(sess, matchedPrimary) {
			sess.PrimarySessionID = sess.ID
			sess.Status = CaptureStatusFinalized
			sess.IsPrimary = true
			sess.MeetingID = matchedPrimary.MeetingID
			dedupDecision = DedupDecisionPrimary

			if err := updateSessRow(CaptureStatusFinalized, sess.MeetingID, matchedGroupID, sess.ID); err != nil {
				return nil, err
			}
			if _, err := tx.Exec(ctx, `
				UPDATE app_workspace_meetings.capture_sessions
				SET status = 'merged', primary_session_id = $1::uuid, updated_at = $3
				WHERE dedup_group_id = $2::uuid AND id != $1::uuid
			`, sess.ID, matchedGroupID, now.UTC()); err != nil {
				return nil, err
			}
			if sess.MeetingID != "" {
				if s.meetingsHasPromoteCols {
					_, err = tx.Exec(ctx, `
						UPDATE app_workspace_meetings.meetings
						SET capture_session_id = $2::uuid, source = $3,
						    audio_file_id = COALESCE($4::uuid, audio_file_id), updated_at = $5
						WHERE id = $1::uuid
					`, sess.MeetingID, sess.ID, mapCaptureSourceToMeetingSource(sess.SourceType), pgNullableUUID(primaryAudioID), now.UTC())
				} else {
					_, err = tx.Exec(ctx, `
						UPDATE app_workspace_meetings.meetings
						SET source = $2, audio_file_id = COALESCE($3::uuid, audio_file_id), updated_at = $4
						WHERE id = $1::uuid
					`, sess.MeetingID, mapCaptureSourceToMeetingSource(sess.SourceType), pgNullableUUID(primaryAudioID), now.UTC())
				}
				if err != nil {
					return nil, err
				}
			}
		} else {
			sess.PrimarySessionID = matchedPrimary.ID
			sess.Status = CaptureStatusMerged
			sess.IsPrimary = false
			sess.MeetingID = matchedPrimary.MeetingID
			dedupDecision = DedupDecisionSecondaryMerged
			if err := updateSessRow(CaptureStatusMerged, sess.MeetingID, matchedGroupID, matchedPrimary.ID); err != nil {
				return nil, err
			}
		}
	} else {
		newGroupID := suitekit.NewUUID()
		sess.DedupGroupID = newGroupID
		sess.PrimarySessionID = sess.ID
		sess.Status = CaptureStatusFinalized
		sess.IsPrimary = true
		if rejectionReason != "" {
			dedupDecision = rejectionReason
			matchedSim = rejectionSim
		} else {
			dedupDecision = DedupDecisionPrimary
		}

		draft, err := buildMeetingDraftForCapture(sess, meetingTitle, transcriptRaw, primaryAudioID, durationSec, actorUserID, in, now)
		if err != nil {
			return nil, err
		}
		prepared, err := prepareMeetingForCreate(draft, true)
		if err != nil {
			return nil, err
		}
		if err := s.insertMeetingInTx(ctx, tx, prepared); err != nil {
			return nil, err
		}
		sess.MeetingID = prepared.ID

		if err := updateSessRow(CaptureStatusFinalized, sess.MeetingID, newGroupID, sess.ID); err != nil {
			return nil, err
		}
	}

	sess.UpdatedAt = now.UTC()
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return &FinalizeCaptureSessionResult{
		CaptureSession:        sess,
		TranscriptionEnqueued: false,
		DedupDecision:         dedupDecision,
		FingerprintSimilarity: matchedSim,
		MergedSessionIDs:      mergedIDs,
	}, nil
}

func (s *PGStore) insertMeetingInTx(ctx context.Context, tx pgx.Tx, mt Meeting) error {
	if !s.meetingsAllowExtendedSources && (mt.Source == SourceTencentMeeting || mt.Source == SourceExternalSync) {
		mt.Source = SourceUpload
	}
	summaryJSON, _ := json.Marshal(mt.SummaryJSON)
	itemsJSON, _ := json.Marshal(mt.ActionItems)
	segsJSON, _ := json.Marshal(mt.Segments)
	chapsJSON, _ := json.Marshal(mt.Chapters)
	kwsJSON, _ := json.Marshal(mt.Keywords)
	tokenSrc := BuildMeetingSearchTokenSource(mt.Title, mt.EnhancedMD, mt.UserNotesMD, mt.TranscriptMD)

	cols := []string{"id", "org_id", "space_id"}
	vals := []string{"$1::uuid", "$2::uuid", "$3::uuid"}
	args := []any{mt.ID, mt.OrgID, mt.SpaceID}
	addArg := func(col, exprFmt string, v any) {
		cols = append(cols, col)
		args = append(args, v)
		idx := len(args)
		if exprFmt == "" {
			vals = append(vals, fmt.Sprintf("$%d", idx))
		} else {
			vals = append(vals, fmt.Sprintf(exprFmt, idx))
		}
	}
	if s.meetingsHasSpaceSlug {
		addArg("space_slug", "", mt.SpaceSlug)
	}
	addArg("title", "", mt.Title)
	addArg("source", "", mt.Source)
	addArg("status", "", mt.Status)
	addArg("progress_pct", "", mt.ProgressPct)
	addArg("stage_message", "", mt.StageMessage)
	addArg("error_message", "", mt.ErrorMessage)
	addArg("asr_model", "", mt.ASRModel)
	addArg("audio_file_id", "NULLIF($%d,'')::uuid", mt.AudioFileID)
	addArg("transcript_md", "", mt.TranscriptMD)
	addArg("summary_json", "", summaryJSON)
	addArg("action_items", "", itemsJSON)
	addArg("segments_json", "", segsJSON)
	addArg("chapters_json", "", chapsJSON)
	addArg("keywords_json", "", kwsJSON)
	if s.meetingsHasADR0011Cols {
		addArg("search_tokens", "to_tsvector('simple', $%d)", tokenSrc)
		addArg("raw_segments_json", "", "[]")
		addArg("speaker_centroids_json", "", "{}")
		addArg("speaker_matches_json", "", "{}")
	}
	addArg("template_key", "", mt.TemplateKey)
	addArg("consent_mode", "", mt.ConsentMode)
	addArg("consent_ack_at", "", mt.ConsentAckAt)
	addArg("retention_policy", "", mt.RetentionPolicy)
	addArg("purge_raw_at", "", mt.PurgeRawAt)
	addArg("duration_sec", "", mt.DurationSec)
	addArg("created_by", "NULLIF($%d,'')::uuid", mt.CreatedBy)
	if s.meetingsHasPromoteCols {
		addArg("capture_session_id", "NULLIF($%d,'')::uuid", mt.CaptureSessionID)
	}
	q := fmt.Sprintf("INSERT INTO app_workspace_meetings.meetings (%s) VALUES (%s)", strings.Join(cols, ", "), strings.Join(vals, ", "))
	_, err := tx.Exec(ctx, q, args...)
	return err
}

// --- Honest Retrieval Helpers (PGStore) ---

func (s *PGStore) QueryHonestCandidates(ctx context.Context, orgID string, spaceIDs []string, spaceSlug, query, speaker string, fromMS, toMS int64, hasWindow bool, limit int) ([]Meeting, error) {
	if !suitekit.IsUUID(orgID) {
		return []Meeting{}, nil
	}
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	validSpaceIDs := make([]string, 0, len(spaceIDs))
	for _, sid := range spaceIDs {
		if suitekit.IsUUID(sid) {
			validSpaceIDs = append(validSpaceIDs, sid)
		}
	}

	var conds []string
	args := []any{orgID}
	addArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	conds = append(conds, "org_id = $1::uuid")
	if len(validSpaceIDs) > 0 {
		conds = append(conds, fmt.Sprintf("space_id = ANY(%s::uuid[])", addArg(validSpaceIDs)))
	}
	if s.meetingsHasSpaceSlug && strings.TrimSpace(spaceSlug) != "" {
		conds = append(conds, fmt.Sprintf("space_slug = %s", addArg(strings.TrimSpace(spaceSlug))))
	}
	if hasWindow {
		fromTS := time.UnixMilli(fromMS).UTC()
		toTS := time.UnixMilli(toMS).UTC()
		pTo := addArg(toTS)
		pFrom := addArg(fromTS)
		conds = append(conds, fmt.Sprintf(`(
			(created_at <= %s AND (created_at + make_interval(secs => GREATEST(duration_sec, 60))) >= %s)
			OR EXISTS (
				SELECT 1 FROM app_workspace_meetings.capture_sessions cs
				WHERE cs.meeting_id = app_workspace_meetings.meetings.id
				  AND cs.status != 'cancelled'
				  AND cs.started_at <= %s
				  AND COALESCE(cs.ended_at, cs.updated_at) >= %s
			)
		)`, pTo, pFrom, pTo, pFrom))
	}
	if qStr := strings.TrimSpace(query); qStr != "" {
		likePat := "%" + escapeLikePattern(qStr) + "%"
		pLike := addArg(likePat)
		tsq := BuildMeetingSearchQuery(qStr)
		if s.meetingsHasADR0011Cols && tsq != "" {
			pTSQ := addArg(tsq)
			conds = append(conds, fmt.Sprintf(`((search_tokens IS NOT NULL AND search_tokens @@ plainto_tsquery('simple', %s)) OR title ILIKE %s ESCAPE '\' OR transcript_md ILIKE %s ESCAPE '\' OR enhanced_md ILIKE %s ESCAPE '\' OR user_notes_md ILIKE %s ESCAPE '\')`, pTSQ, pLike, pLike, pLike, pLike))
		} else {
			conds = append(conds, fmt.Sprintf(`(title ILIKE %s ESCAPE '\' OR transcript_md ILIKE %s ESCAPE '\' OR enhanced_md ILIKE %s ESCAPE '\' OR user_notes_md ILIKE %s ESCAPE '\')`, pLike, pLike, pLike, pLike))
		}
	}
	if spk := strings.TrimSpace(speaker); spk != "" {
		pSpk := addArg("%" + escapeLikePattern(spk) + "%")
		conds = append(conds, fmt.Sprintf(`(summary_json::text ILIKE %s ESCAPE '\' OR segments_json::text ILIKE %s ESCAPE '\')`, pSpk, pSpk))
	}
	if limit <= 0 || limit > 150 {
		limit = 50
	}
	pLim := addArg(limit)
	q := fmt.Sprintf("SELECT %s FROM app_workspace_meetings.meetings WHERE %s ORDER BY created_at DESC, id DESC LIMIT %s",
		s.meetingSelectColumns(), strings.Join(conds, " AND "), pLim)
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMeetings(rows)
}

func (s *PGStore) ListCoverageSessions(ctx context.Context, orgID string, spaceIDs []string, spaceSlug string, fromMS, toMS int64) ([]CaptureSession, error) {
	if !suitekit.IsUUID(orgID) {
		return []CaptureSession{}, nil
	}
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	validSpaceIDs := make([]string, 0, len(spaceIDs))
	for _, sid := range spaceIDs {
		if suitekit.IsUUID(sid) {
			validSpaceIDs = append(validSpaceIDs, sid)
		}
	}
	fromTS := time.UnixMilli(fromMS).UTC()
	toTS := time.UnixMilli(toMS).UTC()
	args := []any{orgID, fromTS, toTS}
	conds := []string{
		"org_id = $1::uuid",
		"status != 'cancelled'",
		"started_at <= $3",
		"COALESCE(ended_at, updated_at) >= $2",
	}
	if len(validSpaceIDs) > 0 {
		args = append(args, validSpaceIDs)
		conds = append(conds, fmt.Sprintf("space_id = ANY($%d::uuid[])", len(args)))
	}
	if s.captureHasSpaceSlug && strings.TrimSpace(spaceSlug) != "" {
		args = append(args, strings.TrimSpace(spaceSlug))
		conds = append(conds, fmt.Sprintf("space_slug = $%d", len(args)))
	}
	q := fmt.Sprintf("SELECT %s FROM app_workspace_meetings.capture_sessions WHERE %s", s.captureSelectCols(""), strings.Join(conds, " AND "))
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]CaptureSession, 0)
	for rows.Next() {
		cs, scanErr := scanPGCaptureSession(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, cs)
	}
	return out, rows.Err()
}

func (s *PGStore) ListCoverageMeetings(ctx context.Context, orgID string, spaceIDs []string, spaceSlug string, fromMS, toMS int64) ([]Meeting, error) {
	if !suitekit.IsUUID(orgID) {
		return []Meeting{}, nil
	}
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	validSpaceIDs := make([]string, 0, len(spaceIDs))
	for _, sid := range spaceIDs {
		if suitekit.IsUUID(sid) {
			validSpaceIDs = append(validSpaceIDs, sid)
		}
	}
	fromTS := time.UnixMilli(fromMS).UTC()
	toTS := time.UnixMilli(toMS).UTC()
	args := []any{orgID, fromTS, toTS}
	conds := []string{
		"org_id = $1::uuid",
		"raw_purged_at IS NULL",
		"created_at <= $3",
		"(created_at + make_interval(secs => GREATEST(duration_sec, 60))) >= $2",
	}
	if s.meetingsHasPromoteCols {
		conds = append(conds, "capture_session_id IS NULL")
	}
	if len(validSpaceIDs) > 0 {
		args = append(args, validSpaceIDs)
		conds = append(conds, fmt.Sprintf("space_id = ANY($%d::uuid[])", len(args)))
	}
	if s.meetingsHasSpaceSlug && strings.TrimSpace(spaceSlug) != "" {
		args = append(args, strings.TrimSpace(spaceSlug))
		conds = append(conds, fmt.Sprintf("space_slug = $%d", len(args)))
	}
	q := fmt.Sprintf("SELECT %s FROM app_workspace_meetings.meetings WHERE %s", s.meetingSelectColumns(), strings.Join(conds, " AND "))
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMeetings(rows)
}

func (s *PGStore) HasUnpromotedPersonalMatch(ctx context.Context, orgID, actorUserID string, searchedSpaceIDs []string, searchedSpaceSlug, query string) (bool, error) {
	if !s.meetingsHasSpaceSlug || !suitekit.IsUUID(orgID) || !suitekit.IsUUID(actorUserID) || strings.TrimSpace(query) == "" {
		return false, nil
	}
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	validSearched := make([]string, 0, len(searchedSpaceIDs))
	for _, sid := range searchedSpaceIDs {
		if suitekit.IsUUID(sid) {
			validSearched = append(validSearched, sid)
		}
	}
	likePat := "%" + escapeLikePattern(strings.TrimSpace(query)) + "%"
	tsq := BuildMeetingSearchQuery(query)

	args := []any{orgID, actorUserID, likePat}
	conds := []string{
		"m.org_id = $1::uuid",
		"m.created_by = $2::uuid",
		"m.space_slug LIKE 'personal-%'",
	}
	if len(validSearched) > 0 {
		args = append(args, validSearched)
		conds = append(conds, fmt.Sprintf("NOT (m.space_id = ANY($%d::uuid[]))", len(args)))
	}
	if strings.TrimSpace(searchedSpaceSlug) != "" {
		args = append(args, strings.TrimSpace(searchedSpaceSlug))
		conds = append(conds, fmt.Sprintf("m.space_slug <> $%d", len(args)))
	}
	if s.meetingsHasADR0011Cols && tsq != "" {
		args = append(args, tsq)
		conds = append(conds, fmt.Sprintf(`((m.search_tokens IS NOT NULL AND m.search_tokens @@ plainto_tsquery('simple', $%d)) OR m.title ILIKE $3 ESCAPE '\' OR m.transcript_md ILIKE $3 ESCAPE '\' OR m.enhanced_md ILIKE $3 ESCAPE '\')`, len(args)))
	} else {
		conds = append(conds, `(m.title ILIKE $3 ESCAPE '\' OR m.transcript_md ILIKE $3 ESCAPE '\' OR m.enhanced_md ILIKE $3 ESCAPE '\')`)
	}
	if s.meetingsHasPromoteCols && len(validSearched) > 0 {
		args = append(args, validSearched)
		conds = append(conds, fmt.Sprintf(`NOT EXISTS (SELECT 1 FROM app_workspace_meetings.meetings pm WHERE pm.promoted_from_meeting_id = m.id AND pm.space_id = ANY($%d::uuid[]))`, len(args)))
	}

	q := fmt.Sprintf("SELECT 1 FROM app_workspace_meetings.meetings m WHERE %s LIMIT 1", strings.Join(conds, " AND "))
	var exists int
	err := s.pool.QueryRow(ctx, q, args...).Scan(&exists)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return exists == 1, nil
}

// --- Action Proposals (PGStore) ---

func (s *PGStore) proposalSelectCols() string {
	slugExpr := "''::text"
	if s.proposalsHasSpaceSlug {
		slugExpr = "space_slug"
	}
	return fmt.Sprintf(`
		id::text, org_id::text, space_id::text, %s, meeting_id::text, created_by::text, decided_by::text,
		title, summary,
		evidence_uri, evidence_start_ms, evidence_end_ms,
		playback_start_ms, playback_end_ms,
		action_uri, risk_level,
		COALESCE(payload_json, '{}'::jsonb), COALESCE(tone_card_json, '{}'::jsonb),
		approval_id::text, status,
		COALESCE(execution_result_json, '{}'::jsonb), error_message,
		decided_at, executed_at, created_at, updated_at`, slugExpr)
}

func scanPGActionProposal(row rowScanner, fallbackSpaceSlug string) (MeetingActionProposal, error) {
	var (
		p                                  MeetingActionProposal
		createdByPtr, decidedByPtr, apvPtr *string
		payloadRaw, cardRaw, execResultRaw []byte
	)
	if err := row.Scan(
		&p.ID, &p.OrgID, &p.SpaceID, &p.SpaceSlug, &p.MeetingID, &createdByPtr, &decidedByPtr,
		&p.Title, &p.Summary,
		&p.EvidenceURI, &p.EvidenceStartMS, &p.EvidenceEndMS,
		&p.PlaybackStartMS, &p.PlaybackEndMS,
		&p.ActionURI, &p.RiskLevel,
		&payloadRaw, &cardRaw,
		&apvPtr, &p.Status,
		&execResultRaw, &p.ErrorMessage,
		&p.DecidedAt, &p.ExecutedAt, &p.CreatedAt, &p.UpdatedAt,
	); err != nil {
		return MeetingActionProposal{}, err
	}
	if p.SpaceSlug == "" {
		p.SpaceSlug = fallbackSpaceSlug
	}
	if createdByPtr != nil {
		p.CreatedBy = *createdByPtr
	}
	if decidedByPtr != nil {
		p.DecidedBy = *decidedByPtr
	}
	if apvPtr != nil {
		p.ApprovalID = *apvPtr
	}
	_ = json.Unmarshal(payloadRaw, &p.Payload)
	if len(cardRaw) > 0 && string(cardRaw) != "{}" {
		_ = json.Unmarshal(cardRaw, &p.ToneCard)
	}
	if len(execResultRaw) > 0 && string(execResultRaw) != "{}" {
		_ = json.Unmarshal(execResultRaw, &p.ExecutionResult)
	}
	hydrateActionProposalDerived(&p)
	return p, nil
}

func (s *PGStore) CreateActionProposal(ctx context.Context, prop MeetingActionProposal) (*MeetingActionProposal, error) {
	if !suitekit.IsUUID(prop.OrgID) || !suitekit.IsUUID(prop.SpaceID) || !suitekit.IsUUID(prop.MeetingID) {
		return nil, fmt.Errorf("%w: invalid proposal tenant/meeting UUIDs", ErrInvalidInput)
	}
	ctx = suitekit.WithTenantContextIfMissing(ctx, prop.OrgID, "")
	if prop.ID == "" {
		prop.ID = suitekit.NewUUID()
	}
	payloadBytes, _ := json.Marshal(prop.Payload)
	cardBytes, _ := json.Marshal(prop.ToneCard)
	if len(cardBytes) == 0 || string(cardBytes) == "null" {
		cardBytes = []byte("{}")
	}
	now := prop.CreatedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}

	var row pgx.Row
	if s.proposalsHasSpaceSlug {
		q := fmt.Sprintf(`
			INSERT INTO app_workspace_meetings.meeting_action_proposals (
				id, org_id, space_id, space_slug, meeting_id, created_by,
				title, summary,
				evidence_uri, evidence_start_ms, evidence_end_ms,
				playback_start_ms, playback_end_ms,
				action_uri, risk_level, payload_json, tone_card_json,
				approval_id, status, created_at, updated_at
			)
			VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5::uuid, $6::uuid,
			        $7, $8, $9, $10, $11, $12, $13, $14, $15, $16::jsonb, $17::jsonb,
			        $18::uuid, $19, $20, $20)
			RETURNING %s`, s.proposalSelectCols())
		row = s.pool.QueryRow(ctx, q,
			prop.ID, prop.OrgID, prop.SpaceID, prop.SpaceSlug, prop.MeetingID, pgNullableUUID(prop.CreatedBy),
			prop.Title, prop.Summary,
			prop.EvidenceURI, prop.EvidenceStartMS, prop.EvidenceEndMS,
			prop.PlaybackStartMS, prop.PlaybackEndMS,
			prop.ActionURI, prop.RiskLevel, string(payloadBytes), string(cardBytes),
			pgNullableUUID(prop.ApprovalID), prop.Status, now,
		)
	} else {
		q := fmt.Sprintf(`
			INSERT INTO app_workspace_meetings.meeting_action_proposals (
				id, org_id, space_id, meeting_id, created_by,
				title, summary,
				evidence_uri, evidence_start_ms, evidence_end_ms,
				playback_start_ms, playback_end_ms,
				action_uri, risk_level, payload_json, tone_card_json,
				approval_id, status, created_at, updated_at
			)
			VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, $5::uuid,
			        $6, $7, $8, $9, $10, $11, $12, $13, $14, $15::jsonb, $16::jsonb,
			        $17::uuid, $18, $19, $19)
			RETURNING %s`, s.proposalSelectCols())
		row = s.pool.QueryRow(ctx, q,
			prop.ID, prop.OrgID, prop.SpaceID, prop.MeetingID, pgNullableUUID(prop.CreatedBy),
			prop.Title, prop.Summary,
			prop.EvidenceURI, prop.EvidenceStartMS, prop.EvidenceEndMS,
			prop.PlaybackStartMS, prop.PlaybackEndMS,
			prop.ActionURI, prop.RiskLevel, string(payloadBytes), string(cardBytes),
			pgNullableUUID(prop.ApprovalID), prop.Status, now,
		)
	}
	out, err := scanPGActionProposal(row, prop.SpaceSlug)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *PGStore) GetActionProposal(ctx context.Context, proposalID string) (*MeetingActionProposal, error) {
	if !suitekit.IsUUID(proposalID) {
		return nil, fmt.Errorf("%w: action proposal %q", ErrNotFound, proposalID)
	}
	q := fmt.Sprintf("SELECT %s FROM app_workspace_meetings.meeting_action_proposals WHERE id = $1::uuid", s.proposalSelectCols())
	out, err := scanPGActionProposal(s.pool.QueryRow(ctx, q, proposalID), "")
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: action proposal %q", ErrNotFound, proposalID)
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *PGStore) ListActionProposals(ctx context.Context, meetingID, spaceSlug string) ([]MeetingActionProposal, error) {
	if !suitekit.IsUUID(meetingID) {
		return []MeetingActionProposal{}, nil
	}
	q := fmt.Sprintf(`
		SELECT %s FROM app_workspace_meetings.meeting_action_proposals
		WHERE meeting_id = $1::uuid
		ORDER BY created_at DESC, id DESC LIMIT 200
	`, s.proposalSelectCols())
	rows, err := s.pool.Query(ctx, q, meetingID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]MeetingActionProposal, 0)
	for rows.Next() {
		p, scanErr := scanPGActionProposal(rows, spaceSlug)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *PGStore) ClaimPendingProposalByApproval(ctx context.Context, approvalID, spaceID, targetStatus, actorID, errMsg string, decidedAt time.Time) (*MeetingActionProposal, bool, error) {
	if !suitekit.IsUUID(approvalID) {
		return nil, false, nil
	}
	q := fmt.Sprintf(`
		UPDATE app_workspace_meetings.meeting_action_proposals
		SET status = $2,
		    decided_by = $3::uuid,
		    decided_at = $4,
		    error_message = CASE WHEN $2 = 'rejected' THEN $5 ELSE error_message END,
		    updated_at = $4
		WHERE approval_id = $1::uuid
		  AND ($6::uuid IS NULL OR space_id = $6::uuid)
		  AND status = 'pending_approval'
		RETURNING %s
	`, s.proposalSelectCols())
	out, err := scanPGActionProposal(s.pool.QueryRow(ctx, q, approvalID, targetStatus, pgNullableUUID(actorID), decidedAt.UTC(), errMsg, pgNullableUUID(spaceID)), "")
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return &out, true, nil
}

func (s *PGStore) CompleteActionProposal(ctx context.Context, proposalID, status string, execResult map[string]any, errMsg string, now time.Time) error {
	if !suitekit.IsUUID(proposalID) {
		return ErrNotFound
	}
	resBytes := []byte("{}")
	if execResult != nil {
		if b, err := json.Marshal(execResult); err == nil {
			resBytes = b
		}
	}
	var executedAtArg any
	if status == ProposalStatusExecuted {
		executedAtArg = now.UTC()
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE app_workspace_meetings.meeting_action_proposals
		SET status = $2,
		    execution_result_json = $3::jsonb,
		    error_message = $4,
		    executed_at = $5,
		    updated_at = $6
		WHERE id = $1::uuid
	`, proposalID, status, string(resBytes), strings.TrimSpace(errMsg), executedAtArg, now.UTC())
	return err
}
