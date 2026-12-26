package meetings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/fdbase/workspace-suite/pkg/suitekit"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store defines the persistence contract for workspace-meetings.
type Store interface {
	CreateMeeting(ctx context.Context, mt Meeting) (*Meeting, error)
	GetMeeting(ctx context.Context, id string) (*Meeting, error)
	ListMeetings(ctx context.Context, filter ListMeetingsFilter) ([]Meeting, error)
	UpdateMeeting(ctx context.Context, id string, in UpdateMeetingInput) (*Meeting, error)
	DeleteMeeting(ctx context.Context, id string) error
	UpdateNotes(ctx context.Context, id string, in UpdateNotesInput) (*Meeting, error)
	UpdateTranscriptionState(ctx context.Context, id, status string, progressPct int, stageMsg, errMsg string) (*Meeting, error)
	AttachAudio(ctx context.Context, id, fileID, filename, mimeType string, sizeBytes int64, durationSec int, status, stageMsg string) (*Meeting, error)
	ApplyTranscription(ctx context.Context, id string, transcriptMD string, segments []TranscriptSegment, chapters []Chapter, keywords []Keyword, summary SummaryData, durationSec int, asrModel, templateKey, stageMsg string) (*Meeting, error)
	ApplyPluginTranscription(ctx context.Context, id string, transcriptMD string, segments []TranscriptSegment, rawSegments []ASRPluginSegment, centroids map[string][]float32, matches map[string]ASRPluginSpeakerMatch, chapters []Chapter, keywords []Keyword, summary SummaryData, durationSec int, asrModel, templateKey, stageMsg string) (*Meeting, error)
	ApplyEnhancement(ctx context.Context, id string, out *EnhanceOutput) (*Meeting, error)
	UpdateSegmentsAndActions(ctx context.Context, id string, transcriptMD string, segments []TranscriptSegment, summary SummaryData, keywords []Keyword, actions []ActionItem) (*Meeting, error)
	UpdateSegmentsMatchesAndActions(ctx context.Context, id string, transcriptMD string, segments []TranscriptSegment, rawSegments []ASRPluginSegment, centroids map[string][]float32, matches map[string]ASRPluginSpeakerMatch, summary SummaryData, keywords []Keyword, actions []ActionItem) (*Meeting, error)
	UpsertActionItems(ctx context.Context, id string, items []ActionItem) (*Meeting, error)
	AddAttachment(ctx context.Context, att MeetingAttachment) (*MeetingAttachment, error)
	ListAttachments(ctx context.Context, meetingID string) ([]MeetingAttachment, error)
	DeleteAttachment(ctx context.Context, meetingID, attID string) error
	CreateRule(ctx context.Context, rule MeetingRule) (*MeetingRule, error)
	GetRule(ctx context.Context, id string) (*MeetingRule, error)
	ListRules(ctx context.Context, orgID, spaceSlug, kind string) ([]MeetingRule, error)
	UpdateRule(ctx context.Context, id string, in UpdateRuleInput) (*MeetingRule, error)
	DeleteRule(ctx context.Context, id string) error
	SearchMeetings(ctx context.Context, orgID, query string, spaceSlugs []string, limit int) ([]Meeting, error)
	PurgeExpiredRaw(ctx context.Context, orgID string, now time.Time) (*PurgeResult, error)
	DeleteBySpace(ctx context.Context, spaceID, spaceSlug string) (int, error)

	// ADR-0011 Step 1: Voiceprint governance & ASR glossary/evolution
	GetVoiceprintPolicy(ctx context.Context, orgID string) (VoiceprintPolicyState, error)
	SetVoiceprintPolicy(ctx context.Context, orgID, policy, actorUserID string, now time.Time) (VoiceprintPolicyState, error)
	ListVoiceprints(ctx context.Context, orgID, ownerUserID string) ([]SpeakerVoiceprint, error)
	ListVoiceprintsWithPrototypes(ctx context.Context, orgID, ownerUserID string) ([]SpeakerVoiceprint, error)
	GetVoiceprint(ctx context.Context, orgID, voiceprintID string) (*SpeakerVoiceprint, error)
	FindVoiceprintByDisplayName(ctx context.Context, orgID, displayName, ownerUserID string) (*SpeakerVoiceprint, error)
	CreateVoiceprint(ctx context.Context, vp SpeakerVoiceprint, sourceTag string) (*SpeakerVoiceprint, error)
	AddVoiceprintPrototype(ctx context.Context, orgID, voiceprintID, sourceTag string, vec []float32, emaAlpha float64, now time.Time) (*SpeakerVoiceprint, error)
	DeleteVoiceprint(ctx context.Context, orgID, voiceprintID string) error

	ListGlossaryTerms(ctx context.Context, orgID, spaceID, spaceSlug, kind string) ([]GlossaryTerm, error)
	GetGlossaryTerm(ctx context.Context, orgID, termID string) (*GlossaryTerm, error)
	CreateGlossaryTerm(ctx context.Context, term GlossaryTerm) (*GlossaryTerm, error)
	DeleteGlossaryTerm(ctx context.Context, orgID, termID string) error
	ListEvolutionCandidates(ctx context.Context, orgID, status string) ([]EvolutionCandidate, error)
	UpsertEvolutionCandidate(ctx context.Context, orgID, spaceID, spaceSlug, meetingID string, item ASRPluginDiffCandidate, now time.Time) (*EvolutionCandidate, error)
	UpdateEvolutionCandidateStatus(ctx context.Context, orgID, candidateID, status, reviewedBy string, now time.Time) (*EvolutionCandidate, error)

	// ADR-0011 Step 2: Capture sessions & L1/L2/L3 deduplication
	CreateCaptureSession(ctx context.Context, cs CaptureSession) (*CaptureSession, error)
	GetCaptureSession(ctx context.Context, sessionID string) (*CaptureSessionDetail, error)
	ListCaptureSessions(ctx context.Context, orgID, spaceSlug string, limit int) ([]CaptureSession, error)
	AddCaptureSegment(ctx context.Context, spaceID string, seg AudioSegment, transcriptEntry *segmentTranscriptEntry) (*AudioSegment, error)
	FinalizeCaptureSession(ctx context.Context, sessionID, actorUserID string, in FinalizeCaptureSessionInput, now time.Time) (*FinalizeCaptureSessionResult, error)

	// ADR-0011 Step 3: 7-state honest retrieval & HITL Ontology action proposals
	QueryHonestCandidates(ctx context.Context, orgID string, spaceIDs []string, spaceSlug, query, speaker string, fromMS, toMS int64, hasWindow bool, limit int) ([]Meeting, error)
	ListCoverageSessions(ctx context.Context, orgID string, spaceIDs []string, spaceSlug string, fromMS, toMS int64) ([]CaptureSession, error)
	ListCoverageMeetings(ctx context.Context, orgID string, spaceIDs []string, spaceSlug string, fromMS, toMS int64) ([]Meeting, error)
	HasUnpromotedPersonalMatch(ctx context.Context, orgID, actorUserID string, searchedSpaceIDs []string, searchedSpaceSlug, query string) (bool, error)

	CreateActionProposal(ctx context.Context, prop MeetingActionProposal) (*MeetingActionProposal, error)
	GetActionProposal(ctx context.Context, proposalID string) (*MeetingActionProposal, error)
	ListActionProposals(ctx context.Context, meetingID, spaceSlug string) ([]MeetingActionProposal, error)
	ClaimPendingProposalByApproval(ctx context.Context, approvalID, spaceID, targetStatus, actorID, errMsg string, decidedAt time.Time) (*MeetingActionProposal, bool, error)
	CompleteActionProposal(ctx context.Context, proposalID, status string, execResult map[string]any, errMsg string, now time.Time) error

	CreateEvidenceLink(ctx context.Context, link MeetingEvidenceLink) (*MeetingEvidenceLink, error)
	ListEvidenceLinks(ctx context.Context, meetingID string) ([]MeetingEvidenceLink, error)

	Ping(ctx context.Context) error
	Close()
}

// MemoryStore is a concurrency-safe in-memory Store for unit testing and local execution.
type MemoryStore struct {
	mu                   sync.RWMutex
	meetings             map[string]Meeting
	rules                map[string]MeetingRule
	attachments          map[string][]MeetingAttachment
	voiceprintPolicies   map[string]VoiceprintPolicyState
	voiceprints          map[string]SpeakerVoiceprint
	voiceprintPrototypes map[string][]VoiceprintPrototypeRecord
	glossaryTerms        map[string]GlossaryTerm
	evolutionCandidates  map[string]EvolutionCandidate
	captureSessions      map[string]CaptureSession
	audioSegments        map[string][]AudioSegment
	actionProposals      map[string]MeetingActionProposal
	evidenceLinks        map[string][]MeetingEvidenceLink
}

// NewMemoryStore creates an initialized MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		meetings:             make(map[string]Meeting),
		rules:                make(map[string]MeetingRule),
		attachments:          make(map[string][]MeetingAttachment),
		voiceprintPolicies:   make(map[string]VoiceprintPolicyState),
		voiceprints:          make(map[string]SpeakerVoiceprint),
		voiceprintPrototypes: make(map[string][]VoiceprintPrototypeRecord),
		glossaryTerms:        make(map[string]GlossaryTerm),
		evolutionCandidates:  make(map[string]EvolutionCandidate),
		captureSessions:      make(map[string]CaptureSession),
		audioSegments:        make(map[string][]AudioSegment),
		actionProposals:      make(map[string]MeetingActionProposal),
		evidenceLinks:        make(map[string][]MeetingEvidenceLink),
	}
}

func prepareMeetingForCreate(mt Meeting, requireUUIDs bool) (Meeting, error) {
	mt.Title = strings.TrimSpace(mt.Title)
	if mt.Title == "" {
		return Meeting{}, fmt.Errorf("%w: meeting title is required", ErrInvalidInput)
	}
	mt.OrgID = strings.TrimSpace(mt.OrgID)
	mt.SpaceID = strings.TrimSpace(mt.SpaceID)
	mt.SpaceSlug = strings.TrimSpace(mt.SpaceSlug)
	if mt.OrgID == "" {
		return Meeting{}, fmt.Errorf("%w: org_id is required", ErrInvalidInput)
	}
	if mt.SpaceID == "" {
		return Meeting{}, fmt.Errorf("%w: space_id is required", ErrInvalidInput)
	}
	if requireUUIDs {
		if !suitekit.IsUUID(mt.OrgID) {
			return Meeting{}, fmt.Errorf("%w: org_id must be a valid UUID", ErrInvalidInput)
		}
		if !suitekit.IsUUID(mt.SpaceID) {
			return Meeting{}, fmt.Errorf("%w: space_id must be a valid UUID", ErrInvalidInput)
		}
		if mt.ProjectID != "" && !suitekit.IsUUID(mt.ProjectID) {
			return Meeting{}, fmt.Errorf("%w: invalid project_id %q", ErrInvalidInput, mt.ProjectID)
		}
		if mt.AudioFileID != "" && !suitekit.IsUUID(mt.AudioFileID) {
			return Meeting{}, fmt.Errorf("%w: invalid audio_file_id %q", ErrInvalidInput, mt.AudioFileID)
		}
		if mt.CreatedBy != "" && !suitekit.IsUUID(mt.CreatedBy) {
			mt.CreatedBy = ""
		}
		if mt.PromotedFromMeetingID != "" && !suitekit.IsUUID(mt.PromotedFromMeetingID) {
			return Meeting{}, fmt.Errorf("%w: invalid promoted_from_meeting_id %q", ErrInvalidInput, mt.PromotedFromMeetingID)
		}
		if mt.PromotedBy != "" && !suitekit.IsUUID(mt.PromotedBy) {
			mt.PromotedBy = ""
		}
		if mt.CaptureSessionID != "" && !suitekit.IsUUID(mt.CaptureSessionID) {
			return Meeting{}, fmt.Errorf("%w: invalid capture_session_id %q", ErrInvalidInput, mt.CaptureSessionID)
		}
	}

	if mt.ID == "" {
		mt.ID = suitekit.NewUUID()
	} else if requireUUIDs && !suitekit.IsUUID(mt.ID) {
		return Meeting{}, fmt.Errorf("%w: id must be a valid UUID", ErrInvalidInput)
	}
	if mt.Source == "" {
		mt.Source = SourceUpload
	}
	if !isValidSource(mt.Source) {
		return Meeting{}, fmt.Errorf("%w: unsupported source %q", ErrInvalidInput, mt.Source)
	}
	if mt.Status == "" {
		mt.Status = StatusReady
	}
	if !isValidStatus(mt.Status) {
		return Meeting{}, fmt.Errorf("%w: unsupported status %q", ErrInvalidInput, mt.Status)
	}
	if mt.ProgressPct == 0 && mt.Status == StatusReady {
		mt.ProgressPct = 100
	}
	if mt.ProgressPct < 0 {
		mt.ProgressPct = 0
	}
	if mt.ProgressPct > 100 {
		mt.ProgressPct = 100
	}
	if mt.TemplateKey == "" {
		mt.TemplateKey = TemplateGeneral
	} else {
		mt.TemplateKey = strings.ToLower(strings.TrimSpace(mt.TemplateKey))
		if !IsValidTemplateKey(mt.TemplateKey) {
			return Meeting{}, fmt.Errorf("%w: unsupported template_key %q", ErrInvalidInput, mt.TemplateKey)
		}
	}
	if mt.ConsentMode == "" {
		mt.ConsentMode = ConsentExplicitBanner
	}
	if !isValidConsentMode(mt.ConsentMode) {
		return Meeting{}, fmt.Errorf("%w: unsupported consent_mode %q", ErrInvalidInput, mt.ConsentMode)
	}
	if mt.RetentionPolicy == "" {
		mt.RetentionPolicy = RetentionKeep
	}
	if !isValidRetentionPolicy(mt.RetentionPolicy) {
		return Meeting{}, fmt.Errorf("%w: unsupported retention_policy %q", ErrInvalidInput, mt.RetentionPolicy)
	}

	now := time.Now().UTC()
	if mt.CreatedAt.IsZero() {
		mt.CreatedAt = now
	}
	mt.UpdatedAt = mt.CreatedAt
	if mt.PurgeRawAt == nil {
		mt.PurgeRawAt = ComputePurgeRawAt(mt.RetentionPolicy, mt.CreatedAt)
	}

	mt.ActionItems = normalizeActionItems(mt.ActionItems, mt.ID, mt.Title, mt.SpaceSlug)
	mt.Segments = normalizeSegments(mt.Segments)
	mt.SummaryJSON = normalizeSummaryData(mt.SummaryJSON)
	if len(mt.SummaryJSON.Speakers) == 0 && len(mt.Segments) > 0 {
		mt.SummaryJSON.Speakers = collectSpeakers(mt.Segments)
	}
	if mt.Chapters == nil {
		mt.Chapters = []Chapter{}
	}
	if mt.Keywords == nil {
		mt.Keywords = []Keyword{}
	}
	hydrateMeetingDerived(&mt)
	return mt, nil
}

func cloneMeeting(mt Meeting, atts []MeetingAttachment) *Meeting {
	cp := mt
	cp.ActionItems = append([]ActionItem(nil), mt.ActionItems...)
	cp.Segments = append([]TranscriptSegment(nil), mt.Segments...)
	if len(mt.RawSegments) > 0 {
		cp.RawSegments = append([]ASRPluginSegment(nil), mt.RawSegments...)
	}
	if len(mt.SpeakerCentroids) > 0 {
		cp.SpeakerCentroids = make(map[string][]float32, len(mt.SpeakerCentroids))
		for k, v := range mt.SpeakerCentroids {
			vc := make([]float32, len(v))
			copy(vc, v)
			cp.SpeakerCentroids[k] = vc
		}
	}
	if len(mt.SpeakerMatches) > 0 {
		cp.SpeakerMatches = make(map[string]ASRPluginSpeakerMatch, len(mt.SpeakerMatches))
		for k, v := range mt.SpeakerMatches {
			cp.SpeakerMatches[k] = v
		}
	}
	cp.Chapters = append([]Chapter(nil), mt.Chapters...)
	cp.Keywords = append([]Keyword(nil), mt.Keywords...)
	if atts != nil {
		cp.Attachments = append([]MeetingAttachment(nil), atts...)
	}
	hydrateMeetingDerived(&cp)
	return &cp
}

func (m *MemoryStore) CreateMeeting(_ context.Context, mt Meeting) (*Meeting, error) {
	prepared, err := prepareMeetingForCreate(mt, false)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.meetings[prepared.ID]; exists {
		return nil, fmt.Errorf("%w: meeting %q already exists", ErrConflict, prepared.ID)
	}
	m.meetings[prepared.ID] = prepared
	return cloneMeeting(prepared, nil), nil
}

func (m *MemoryStore) GetMeeting(_ context.Context, id string) (*Meeting, error) {
	m.mu.RLock()
	mt, ok := m.meetings[id]
	atts := append([]MeetingAttachment(nil), m.attachments[id]...)
	m.mu.RUnlock()
	if !ok {
		return nil, ErrNotFound
	}
	return cloneMeeting(mt, atts), nil
}

func (m *MemoryStore) ListMeetings(_ context.Context, filter ListMeetingsFilter) ([]Meeting, error) {
	orgID := strings.TrimSpace(filter.OrgID)
	if orgID == "" {
		return []Meeting{}, nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	q := strings.ToLower(strings.TrimSpace(filter.Query))
	status := strings.ToLower(strings.TrimSpace(filter.Status))
	speaker := strings.ToLower(strings.TrimSpace(filter.Speaker))
	slug := strings.TrimSpace(filter.SpaceSlug)
	allowedSlugs := make(map[string]struct{}, len(filter.SpaceSlugs))
	for _, s := range filter.SpaceSlugs {
		if t := strings.TrimSpace(s); t != "" {
			allowedSlugs[t] = struct{}{}
		}
	}

	out := make([]Meeting, 0, len(m.meetings))
	for _, mt := range m.meetings {
		if !strings.EqualFold(mt.OrgID, orgID) {
			continue
		}
		if slug != "" && mt.SpaceSlug != slug {
			continue
		}
		if len(allowedSlugs) > 0 {
			if _, ok := allowedSlugs[mt.SpaceSlug]; !ok {
				continue
			}
		}
		if status != "" && !strings.EqualFold(mt.Status, status) {
			continue
		}
		if q != "" && !matchesMeetingText(mt, q) {
			continue
		}
		if speaker != "" && !meetingHasSpeaker(mt, speaker) {
			continue
		}
		out = append(out, *cloneMeeting(mt, nil))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if filter.Offset > 0 {
		if filter.Offset >= len(out) {
			return []Meeting{}, nil
		}
		out = out[filter.Offset:]
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) UpdateMeeting(_ context.Context, id string, in UpdateMeetingInput) (*Meeting, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	mt, ok := m.meetings[id]
	if !ok {
		return nil, ErrNotFound
	}
	if in.Title != nil {
		t := strings.TrimSpace(*in.Title)
		if t == "" {
			return nil, fmt.Errorf("%w: title cannot be empty", ErrInvalidInput)
		}
		mt.Title = t
	}
	if in.RetentionPolicy != nil {
		r := strings.TrimSpace(*in.RetentionPolicy)
		if !isValidRetentionPolicy(r) {
			return nil, fmt.Errorf("%w: unsupported retention_policy %q", ErrInvalidInput, r)
		}
		mt.RetentionPolicy = r
		mt.PurgeRawAt = ComputePurgeRawAt(r, mt.CreatedAt)
	}
	if in.TemplateKey != nil {
		tk := strings.ToLower(strings.TrimSpace(*in.TemplateKey))
		if tk == "" {
			tk = TemplateGeneral
		}
		if !IsValidTemplateKey(tk) {
			return nil, fmt.Errorf("%w: unsupported template_key %q", ErrInvalidInput, *in.TemplateKey)
		}
		mt.TemplateKey = tk
	}
	if in.ProjectID != nil {
		pid := strings.TrimSpace(*in.ProjectID)
		mt.ProjectID = pid
	}
	mt.UpdatedAt = time.Now().UTC()
	m.meetings[id] = mt
	return cloneMeeting(mt, m.attachments[id]), nil
}

func (m *MemoryStore) DeleteMeeting(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.meetings[id]; !ok {
		return ErrNotFound
	}
	delete(m.meetings, id)
	delete(m.attachments, id)
	return nil
}

func (m *MemoryStore) UpdateNotes(_ context.Context, id string, in UpdateNotesInput) (*Meeting, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	mt, ok := m.meetings[id]
	if !ok {
		return nil, ErrNotFound
	}
	if in.TranscriptMD != nil {
		mt.TranscriptMD = *in.TranscriptMD
		if strings.TrimSpace(mt.TranscriptMD) == "" {
			mt.Segments = []TranscriptSegment{}
			mt.Chapters = []Chapter{}
			mt.Keywords = []Keyword{}
			mt.SummaryJSON.Speakers = []string{}
		} else if parsed, err := ParseTranscript(mt.TranscriptMD, FormatAuto); err == nil && len(parsed.Segments) > 0 {
			mt.Segments = parsed.Segments
			mt.SummaryJSON.Speakers = parsed.Speakers
		}
	}
	if in.UserNotesMD != nil {
		mt.UserNotesMD = *in.UserNotesMD
	}
	if in.EnhancedMD != nil {
		mt.EnhancedMD = *in.EnhancedMD
	}
	mt.UpdatedAt = time.Now().UTC()
	m.meetings[id] = mt
	return cloneMeeting(mt, m.attachments[id]), nil
}

func (m *MemoryStore) UpdateTranscriptionState(_ context.Context, id, status string, progressPct int, stageMsg, errMsg string) (*Meeting, error) {
	if !isValidStatus(status) {
		return nil, fmt.Errorf("%w: invalid status %q", ErrInvalidInput, status)
	}
	if progressPct < 0 {
		progressPct = 0
	}
	if progressPct > 100 {
		progressPct = 100
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	mt, ok := m.meetings[id]
	if !ok {
		return nil, ErrNotFound
	}
	mt.Status = status
	mt.ProgressPct = progressPct
	mt.StageMessage = strings.TrimSpace(stageMsg)
	mt.ErrorMessage = strings.TrimSpace(errMsg)
	mt.UpdatedAt = time.Now().UTC()
	m.meetings[id] = mt
	return cloneMeeting(mt, m.attachments[id]), nil
}

func (m *MemoryStore) AttachAudio(_ context.Context, id, fileID, filename, mimeType string, sizeBytes int64, durationSec int, status, stageMsg string) (*Meeting, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	mt, ok := m.meetings[id]
	if !ok {
		return nil, ErrNotFound
	}
	if status != "" {
		if !isValidStatus(status) {
			return nil, fmt.Errorf("%w: invalid status %q", ErrInvalidInput, status)
		}
		mt.Status = status
	}
	if strings.TrimSpace(fileID) != "" {
		mt.AudioFileID = strings.TrimSpace(fileID)
	}
	if strings.TrimSpace(filename) != "" {
		mt.AudioFilename = strings.TrimSpace(filename)
	}
	if strings.TrimSpace(mimeType) != "" {
		mt.AudioMimeType = strings.TrimSpace(mimeType)
	}
	if sizeBytes >= 0 {
		mt.AudioSizeBytes = sizeBytes
	}
	if durationSec > 0 {
		mt.DurationSec = durationSec
	}
	mt.StageMessage = strings.TrimSpace(stageMsg)
	mt.ErrorMessage = ""
	mt.RawPurgedAt = nil
	mt.UpdatedAt = time.Now().UTC()
	m.meetings[id] = mt
	return cloneMeeting(mt, m.attachments[id]), nil
}

func (m *MemoryStore) ApplyTranscription(_ context.Context, id string, transcriptMD string, segments []TranscriptSegment, chapters []Chapter, keywords []Keyword, summary SummaryData, durationSec int, asrModel, templateKey, stageMsg string) (*Meeting, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	mt, ok := m.meetings[id]
	if !ok {
		return nil, ErrNotFound
	}
	mt.TranscriptMD = transcriptMD
	mt.Segments = normalizeSegments(segments)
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

func (m *MemoryStore) ApplyEnhancement(_ context.Context, id string, out *EnhanceOutput) (*Meeting, error) {
	if out == nil {
		return nil, fmt.Errorf("%w: enhancement output is nil", ErrInvalidInput)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	mt, ok := m.meetings[id]
	if !ok {
		return nil, ErrNotFound
	}
	// CRITICAL: user_notes_md is NEVER mutated during enhancement / template switching.
	mt.EnhancedMD = out.EnhancedMD
	mt.SummaryJSON = normalizeSummaryData(out.Summary)
	mt.ActionItems = normalizeActionItems(out.ActionItems, mt.ID, mt.Title, mt.SpaceSlug)
	mt.Chapters = out.Chapters
	mt.Keywords = out.Keywords
	if out.TemplateKey != "" && IsValidTemplateKey(out.TemplateKey) {
		mt.TemplateKey = out.TemplateKey
	}
	mt.UpdatedAt = time.Now().UTC()
	m.meetings[id] = mt
	return cloneMeeting(mt, m.attachments[id]), nil
}

func (m *MemoryStore) UpdateSegmentsAndActions(_ context.Context, id string, transcriptMD string, segments []TranscriptSegment, summary SummaryData, keywords []Keyword, actions []ActionItem) (*Meeting, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	mt, ok := m.meetings[id]
	if !ok {
		return nil, ErrNotFound
	}
	mt.TranscriptMD = transcriptMD
	mt.Segments = normalizeSegments(segments)
	mt.SummaryJSON = normalizeSummaryData(summary)
	mt.Keywords = keywords
	mt.ActionItems = normalizeActionItems(actions, mt.ID, mt.Title, mt.SpaceSlug)
	mt.UpdatedAt = time.Now().UTC()
	m.meetings[id] = mt
	return cloneMeeting(mt, m.attachments[id]), nil
}

func (m *MemoryStore) UpsertActionItems(_ context.Context, id string, items []ActionItem) (*Meeting, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	mt, ok := m.meetings[id]
	if !ok {
		return nil, ErrNotFound
	}
	mt.ActionItems = normalizeActionItems(items, mt.ID, mt.Title, mt.SpaceSlug)
	mt.UpdatedAt = time.Now().UTC()
	m.meetings[id] = mt
	return cloneMeeting(mt, m.attachments[id]), nil
}

func (m *MemoryStore) AddAttachment(_ context.Context, att MeetingAttachment) (*MeetingAttachment, error) {
	att.Filename = strings.TrimSpace(att.Filename)
	if att.MeetingID == "" || att.Filename == "" {
		return nil, fmt.Errorf("%w: meeting_id and filename are required", ErrInvalidInput)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	mt, ok := m.meetings[att.MeetingID]
	if !ok {
		return nil, ErrNotFound
	}
	if att.ID == "" {
		att.ID = suitekit.NewUUID()
	}
	if att.OrgID == "" {
		att.OrgID = mt.OrgID
	}
	if att.SpaceID == "" {
		att.SpaceID = mt.SpaceID
	}
	kind, err := normalizeAttachmentKind(att.Kind, true)
	if err != nil {
		return nil, err
	}
	att.Kind = kind
	if att.ParseStatus == "" {
		att.ParseStatus = AttachmentParseReady
	}
	if !isValidParseStatus(att.ParseStatus) {
		return nil, fmt.Errorf("%w: unsupported parse_status %q", ErrInvalidInput, att.ParseStatus)
	}
	att.CharCount = utf8.RuneCountInString(att.ExtractedText)
	now := time.Now().UTC()
	att.CreatedAt = now
	att.UpdatedAt = now
	m.attachments[att.MeetingID] = append(m.attachments[att.MeetingID], att)
	cp := att
	return &cp, nil
}

func (m *MemoryStore) ListAttachments(_ context.Context, meetingID string) ([]MeetingAttachment, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	list := append([]MeetingAttachment(nil), m.attachments[meetingID]...)
	sort.Slice(list, func(i, j int) bool { return list[i].CreatedAt.After(list[j].CreatedAt) })
	return list, nil
}

func (m *MemoryStore) DeleteAttachment(_ context.Context, meetingID, attID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	atts := m.attachments[meetingID]
	filtered := make([]MeetingAttachment, 0, len(atts))
	removed := false
	for _, a := range atts {
		if a.ID == attID {
			removed = true
			continue
		}
		filtered = append(filtered, a)
	}
	if !removed {
		return ErrNotFound
	}
	m.attachments[meetingID] = filtered
	return nil
}

func (m *MemoryStore) CreateRule(_ context.Context, rule MeetingRule) (*MeetingRule, error) {
	rule.Name = strings.TrimSpace(rule.Name)
	if rule.Name == "" {
		return nil, fmt.Errorf("%w: rule name is required", ErrInvalidInput)
	}
	rule.OrgID = strings.TrimSpace(rule.OrgID)
	rule.SpaceID = strings.TrimSpace(rule.SpaceID)
	rule.SpaceSlug = strings.TrimSpace(rule.SpaceSlug)
	if rule.OrgID == "" || rule.SpaceID == "" {
		return nil, fmt.Errorf("%w: org_id and space_id are required", ErrInvalidInput)
	}
	if rule.Kind == "" {
		rule.Kind = RuleKindTemplate
	}
	if rule.Kind != RuleKindTemplate && rule.Kind != RuleKindRecipe {
		return nil, fmt.Errorf("%w: rule kind must be template or recipe", ErrInvalidInput)
	}
	now := time.Now().UTC()
	if rule.ID == "" {
		rule.ID = suitekit.NewUUID()
	}
	rule.CreatedAt = now
	rule.UpdatedAt = now
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.rules[rule.ID]; exists {
		return nil, fmt.Errorf("%w: rule %q already exists", ErrConflict, rule.ID)
	}
	m.rules[rule.ID] = rule
	cp := rule
	return &cp, nil
}

func (m *MemoryStore) GetRule(_ context.Context, id string) (*MeetingRule, error) {
	m.mu.RLock()
	r, ok := m.rules[id]
	m.mu.RUnlock()
	if !ok {
		return nil, ErrNotFound
	}
	cp := r
	return &cp, nil
}

func (m *MemoryStore) ListRules(_ context.Context, orgID, spaceSlug, kind string) ([]MeetingRule, error) {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return []MeetingRule{}, nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	spaceSlug = strings.TrimSpace(spaceSlug)
	kind = strings.ToLower(strings.TrimSpace(kind))
	out := make([]MeetingRule, 0, len(m.rules))
	for _, r := range m.rules {
		if !strings.EqualFold(r.OrgID, orgID) {
			continue
		}
		if spaceSlug != "" && r.SpaceSlug != spaceSlug {
			continue
		}
		if kind != "" && r.Kind != kind {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (m *MemoryStore) UpdateRule(_ context.Context, id string, in UpdateRuleInput) (*MeetingRule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rules[id]
	if !ok {
		return nil, ErrNotFound
	}
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" {
			return nil, fmt.Errorf("%w: rule name cannot be empty", ErrInvalidInput)
		}
		r.Name = name
	}
	if in.PromptTemplate != nil {
		r.PromptTemplate = *in.PromptTemplate
	}
	if in.TargetTableID != nil {
		r.TargetTableID = strings.TrimSpace(*in.TargetTableID)
	}
	if in.AutoExtract != nil {
		r.AutoExtract = *in.AutoExtract
	}
	if in.Enabled != nil {
		r.Enabled = *in.Enabled
	}
	r.UpdatedAt = time.Now().UTC()
	m.rules[id] = r
	cp := r
	return &cp, nil
}

func (m *MemoryStore) DeleteRule(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.rules[id]; !ok {
		return ErrNotFound
	}
	delete(m.rules, id)
	return nil
}

func (m *MemoryStore) SearchMeetings(ctx context.Context, orgID, query string, spaceSlugs []string, limit int) ([]Meeting, error) {
	if limit <= 0 {
		limit = 20
	}
	return m.ListMeetings(ctx, ListMeetingsFilter{
		OrgID:      orgID,
		SpaceSlugs: spaceSlugs,
		Query:      query,
		Limit:      limit,
	})
}

func (m *MemoryStore) PurgeExpiredRaw(_ context.Context, orgID string, now time.Time) (*PurgeResult, error) {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return &PurgeResult{PurgedMeetingIDs: []string{}}, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	res := &PurgeResult{PurgedMeetingIDs: []string{}}
	for id, mt := range m.meetings {
		if !strings.EqualFold(mt.OrgID, orgID) {
			continue
		}
		if mt.PurgeRawAt == nil || mt.RawPurgedAt != nil {
			continue
		}
		if mt.PurgeRawAt.After(now) {
			continue
		}
		if mt.AudioFileID != "" || mt.AudioFilename != "" {
			res.AudioFilesDeleted++
		}
		mt.TranscriptMD = ""
		mt.Segments = []TranscriptSegment{}
		mt.RawSegments = []ASRPluginSegment{}
		mt.SpeakerCentroids = map[string][]float32{}
		mt.SpeakerMatches = map[string]ASRPluginSpeakerMatch{}
		mt.AudioFileID = ""
		mt.AudioFilename = ""
		mt.AudioMimeType = ""
		mt.AudioSizeBytes = 0
		purgedAt := now
		mt.RawPurgedAt = &purgedAt
		mt.UpdatedAt = now
		m.meetings[id] = mt
		res.PurgedCount++
		res.PurgedMeetingIDs = append(res.PurgedMeetingIDs, id)
	}
	sort.Strings(res.PurgedMeetingIDs)
	return res, nil
}

func (m *MemoryStore) DeleteBySpace(_ context.Context, spaceID, spaceSlug string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	removed := 0
	for id, mt := range m.meetings {
		if (spaceID != "" && mt.SpaceID == spaceID) || (spaceSlug != "" && mt.SpaceSlug == spaceSlug) {
			delete(m.meetings, id)
			delete(m.attachments, id)
			removed++
		}
	}
	for id, rule := range m.rules {
		if (spaceID != "" && rule.SpaceID == spaceID) || (spaceSlug != "" && rule.SpaceSlug == spaceSlug) {
			delete(m.rules, id)
			removed++
		}
	}
	for id, g := range m.glossaryTerms {
		if (spaceID != "" && g.SpaceID == spaceID) || (spaceSlug != "" && g.SpaceSlug == spaceSlug) {
			delete(m.glossaryTerms, id)
		}
	}
	for id, c := range m.evolutionCandidates {
		if (spaceID != "" && c.SpaceID == spaceID) || (spaceSlug != "" && c.SpaceSlug == spaceSlug) {
			delete(m.evolutionCandidates, id)
		}
	}
	for id, cs := range m.captureSessions {
		if (spaceID != "" && cs.SpaceID == spaceID) || (spaceSlug != "" && cs.SpaceSlug == spaceSlug) {
			delete(m.captureSessions, id)
			delete(m.audioSegments, id)
		}
	}
	for id, p := range m.actionProposals {
		if (spaceID != "" && p.SpaceID == spaceID) || (spaceSlug != "" && p.SpaceSlug == spaceSlug) {
			delete(m.actionProposals, id)
		}
	}
	return removed, nil
}

func (m *MemoryStore) Ping(_ context.Context) error { return nil }
func (m *MemoryStore) Close()                       {}

func matchesMeetingText(mt Meeting, q string) bool {
	if strings.Contains(strings.ToLower(mt.Title), q) ||
		strings.Contains(strings.ToLower(mt.TranscriptMD), q) ||
		strings.Contains(strings.ToLower(mt.UserNotesMD), q) ||
		strings.Contains(strings.ToLower(mt.EnhancedMD), q) {
		return true
	}
	for _, seg := range mt.Segments {
		if strings.Contains(strings.ToLower(seg.Text), q) {
			return true
		}
	}
	return false
}

func meetingHasSpeaker(mt Meeting, q string) bool {
	for _, s := range mt.SummaryJSON.Speakers {
		if strings.Contains(strings.ToLower(s), q) {
			return true
		}
	}
	for _, seg := range mt.Segments {
		if strings.Contains(strings.ToLower(firstNonEmpty(seg.SpeakerName, seg.Speaker)), q) {
			return true
		}
	}
	return false
}

func normalizeActionItems(items []ActionItem, meetingID, meetingTitle, spaceSlug string) []ActionItem {
	out := make([]ActionItem, 0, len(items))
	for _, item := range items {
		item.Title = strings.TrimSpace(item.Title)
		if item.Title == "" {
			continue
		}
		if item.ID == "" {
			item.ID = suitekit.NewUUID()
		}
		st := strings.ToLower(strings.TrimSpace(item.Status))
		if st == "done" || item.Done {
			item.Status = "done"
			item.Done = true
		} else {
			item.Status = "open"
			item.Done = false
		}
		if item.Priority == "" {
			item.Priority = "medium"
		}
		if item.MeetingID == "" && meetingID != "" {
			item.MeetingID = meetingID
		}
		if item.MeetingTitle == "" && meetingTitle != "" {
			item.MeetingTitle = meetingTitle
		}
		if item.SourceURI == "" && meetingID != "" {
			item.SourceURI = MeetingURIWithAnchor(spaceSlug, meetingID, item.StartMS, item.Timestamp)
		}
		out = append(out, item)
	}
	return out
}

func normalizeAttachmentKind(kind string, allowAudio bool) (string, error) {
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "" {
		return AttachmentKindDocument, nil
	}
	switch k {
	case AttachmentKindDocument, AttachmentKindTranscript, AttachmentKindSlides, AttachmentKindNotes:
		return k, nil
	case AttachmentKindAudio:
		if allowAudio {
			return AttachmentKindAudio, nil
		}
		return AttachmentKindDocument, nil
	default:
		return "", fmt.Errorf("%w: unsupported attachment kind %q", ErrInvalidInput, kind)
	}
}

// PGStore persists workspace-meetings strictly inside app_workspace_meetings.*.
type PGStore struct {
	pool                         *suitekit.TenantPool
	meetingsHasSpaceSlug         bool
	meetingsHasADR0011Cols       bool
	meetingsHasPromoteCols       bool
	meetingsAllowExtendedSources bool
	rulesHasSpaceSlug            bool
	attachmentsAllowAudio        bool
	glossaryHasSpaceSlug         bool
	evolutionHasSpaceSlug        bool
	captureHasSpaceSlug          bool
	captureHasCoverageGaps       bool
	proposalsHasSpaceSlug        bool
}

// NewPGStore opens a pgxpool.Pool, applies app_workspace_meetings migration SQL (tolerating
// non-owner DDL on tables adopted via migrate-adopt-external), and inspects actual columns
// and CHECK constraints for full fresh + legacy adopted compatibility.
func NewPGStore(ctx context.Context, dsn string) (*PGStore, error) {
	pool, err := suitekit.OpenPGPool(ctx, dsn, SchemaName, combinedMigrationSQL())
	if err != nil {
		return nil, err
	}
	cols, err := suitekit.InspectSchemaColumns(ctx, pool, SchemaName)
	if err != nil {
		pool.Close()
		return nil, err
	}
	allowAudio, err := suitekit.TableCheckConstraintAllows(ctx, pool, SchemaName, "meeting_attachments", "kind", "audio")
	if err != nil {
		pool.Close()
		return nil, err
	}
	allowExtSources, err := suitekit.TableCheckConstraintAllows(ctx, pool, SchemaName, "meetings", "source", SourceTencentMeeting)
	if err != nil {
		pool.Close()
		return nil, err
	}
	return newPGStoreWithMetadataExt(pool, cols, allowAudio, allowExtSources), nil
}

func newPGStoreWithMetadata(pool *pgxpool.Pool, cols suitekit.SchemaColumns, allowAudio bool) *PGStore {
	return newPGStoreWithMetadataExt(pool, cols, allowAudio, true)
}

func newPGStoreWithMetadataExt(pool *pgxpool.Pool, cols suitekit.SchemaColumns, allowAudio, allowExtSources bool) *PGStore {
	return &PGStore{
		pool:                         suitekit.NewTenantPool(pool),
		meetingsHasSpaceSlug:         cols.Has("meetings", "space_slug"),
		meetingsHasADR0011Cols:       cols.Has("meetings", "search_tokens") && cols.Has("meetings", "raw_segments_json") && cols.Has("meetings", "speaker_centroids_json") && cols.Has("meetings", "speaker_matches_json"),
		meetingsHasPromoteCols:       cols.Has("meetings", "promoted_from_meeting_id") && cols.Has("meetings", "promoted_by") && cols.Has("meetings", "promoted_at") && cols.Has("meetings", "capture_session_id"),
		meetingsAllowExtendedSources: allowExtSources,
		rulesHasSpaceSlug:            cols.Has("meeting_rules", "space_slug"),
		attachmentsAllowAudio:        allowAudio,
		glossaryHasSpaceSlug:         cols.Has("asr_glossary_terms", "space_slug"),
		evolutionHasSpaceSlug:        cols.Has("asr_evolution_candidates", "space_slug"),
		captureHasSpaceSlug:          cols.Has("capture_sessions", "space_slug"),
		captureHasCoverageGaps:       cols.Has("capture_sessions", "coverage_gaps"),
		proposalsHasSpaceSlug:        cols.Has("meeting_action_proposals", "space_slug"),
	}
}

func (s *PGStore) meetingSpaceSlugExpr() string {
	if s.meetingsHasSpaceSlug {
		return "space_slug"
	}
	return "''::text"
}

func (s *PGStore) meetingADR0011SelectExpr() string {
	if s.meetingsHasADR0011Cols {
		return "COALESCE(raw_segments_json, '[]'::jsonb), COALESCE(speaker_centroids_json, '{}'::jsonb), COALESCE(speaker_matches_json, '{}'::jsonb)"
	}
	return "'[]'::jsonb, '{}'::jsonb, '{}'::jsonb"
}

func (s *PGStore) meetingPromoteSelectExpr() string {
	if s.meetingsHasPromoteCols {
		return "COALESCE(promoted_from_meeting_id::text, ''), COALESCE(promoted_by::text, ''), promoted_at, COALESCE(capture_session_id::text, '')"
	}
	return "''::text, ''::text, NULL::timestamptz, ''::text"
}

func (s *PGStore) meetingSelectColumns() string {
	return fmt.Sprintf(`
id::text, org_id::text, space_id::text, %s, title, source, status,
progress_pct, stage_message, error_message, asr_model,
COALESCE(audio_file_id::text, ''), audio_filename, audio_mime_type, audio_size_bytes,
transcript_md_path, transcript_md, user_notes_md, enhanced_md,
summary_json, action_items, segments_json, chapters_json, keywords_json,
%s,
template_key, COALESCE(project_id::text, ''), consent_mode, consent_ack_at,
retention_policy, purge_raw_at, raw_purged_at, duration_sec,
COALESCE(created_by::text, ''), %s, created_at, updated_at`,
		s.meetingSpaceSlugExpr(),
		s.meetingADR0011SelectExpr(),
		s.meetingPromoteSelectExpr(),
	)
}

func (s *PGStore) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }
func (s *PGStore) Close()                         { s.pool.Close() }

func (s *PGStore) CreateMeeting(ctx context.Context, mt Meeting) (*Meeting, error) {
	ctx = suitekit.WithTenantContextIfMissing(ctx, mt.OrgID, "")
	prepared, err := prepareMeetingForCreate(mt, true)
	if err != nil {
		return nil, err
	}
	mt = prepared
	if !s.meetingsAllowExtendedSources && (mt.Source == SourceTencentMeeting || mt.Source == SourceExternalSync) {
		mt.Source = SourceUpload
	}

	summaryJSON, _ := json.Marshal(mt.SummaryJSON)
	itemsJSON, _ := json.Marshal(mt.ActionItems)
	segsJSON, _ := json.Marshal(mt.Segments)
	chapsJSON, _ := json.Marshal(mt.Chapters)
	kwsJSON, _ := json.Marshal(mt.Keywords)
	rawSegs := mt.RawSegments
	if rawSegs == nil {
		rawSegs = []ASRPluginSegment{}
	}
	rawSegsJSON, _ := json.Marshal(rawSegs)
	centroids := mt.SpeakerCentroids
	if centroids == nil {
		centroids = map[string][]float32{}
	}
	centroidsJSON, _ := json.Marshal(centroids)
	matches := mt.SpeakerMatches
	if matches == nil {
		matches = map[string]ASRPluginSpeakerMatch{}
	}
	matchesJSON, _ := json.Marshal(matches)
	tokenSrc := BuildMeetingSearchTokenSource(mt.Title, mt.EnhancedMD, mt.UserNotesMD, mt.TranscriptMD)

	cols := []string{
		"id", "org_id", "space_id",
	}
	vals := []string{"$1", "$2", "$3"}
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
	addArg("audio_filename", "", mt.AudioFilename)
	addArg("audio_mime_type", "", mt.AudioMimeType)
	addArg("audio_size_bytes", "", mt.AudioSizeBytes)
	addArg("transcript_md_path", "", mt.TranscriptMDPath)
	addArg("transcript_md", "", mt.TranscriptMD)
	addArg("user_notes_md", "", mt.UserNotesMD)
	addArg("enhanced_md", "", mt.EnhancedMD)
	addArg("summary_json", "", summaryJSON)
	addArg("action_items", "", itemsJSON)
	addArg("segments_json", "", segsJSON)
	addArg("chapters_json", "", chapsJSON)
	addArg("keywords_json", "", kwsJSON)
	if s.meetingsHasADR0011Cols {
		addArg("search_tokens", "to_tsvector('simple', $%d)", tokenSrc)
		addArg("raw_segments_json", "", rawSegsJSON)
		addArg("speaker_centroids_json", "", centroidsJSON)
		addArg("speaker_matches_json", "", matchesJSON)
	}
	addArg("template_key", "", mt.TemplateKey)
	addArg("project_id", "NULLIF($%d,'')::uuid", mt.ProjectID)
	addArg("consent_mode", "", mt.ConsentMode)
	addArg("consent_ack_at", "", mt.ConsentAckAt)
	addArg("retention_policy", "", mt.RetentionPolicy)
	addArg("purge_raw_at", "", mt.PurgeRawAt)
	addArg("raw_purged_at", "", mt.RawPurgedAt)
	addArg("duration_sec", "", mt.DurationSec)
	addArg("created_by", "NULLIF($%d,'')::uuid", mt.CreatedBy)
	if s.meetingsHasPromoteCols {
		addArg("promoted_from_meeting_id", "NULLIF($%d,'')::uuid", mt.PromotedFromMeetingID)
		addArg("promoted_by", "NULLIF($%d,'')::uuid", mt.PromotedBy)
		addArg("promoted_at", "", mt.PromotedAt)
		addArg("capture_session_id", "NULLIF($%d,'')::uuid", mt.CaptureSessionID)
	}

	q := fmt.Sprintf(
		"INSERT INTO app_workspace_meetings.meetings (%s) VALUES (%s) RETURNING created_at, updated_at",
		strings.Join(cols, ", "),
		strings.Join(vals, ", "),
	)
	err = s.pool.QueryRow(ctx, q, args...).Scan(&mt.CreatedAt, &mt.UpdatedAt)
	if err != nil {
		if strings.Contains(err.Error(), "23505") {
			return nil, fmt.Errorf("%w: meeting %q already exists", ErrConflict, mt.ID)
		}
		return nil, fmt.Errorf("insert meeting: %w", err)
	}
	hydrateMeetingDerived(&mt)
	return &mt, nil
}

func (s *PGStore) GetMeeting(ctx context.Context, id string) (*Meeting, error) {
	if !suitekit.IsUUID(id) {
		return nil, ErrNotFound
	}
	q := fmt.Sprintf(`SELECT %s FROM app_workspace_meetings.meetings WHERE id = $1::uuid`, s.meetingSelectColumns())
	row := s.pool.QueryRow(ctx, q, id)
	mt, err := scanSingleMeeting(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	atts, err := s.ListAttachments(ctx, mt.ID)
	if err == nil {
		mt.Attachments = atts
	}
	hydrateMeetingDerived(mt)
	return mt, nil
}

func escapeLikePattern(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(q)
}

func (s *PGStore) ListMeetings(ctx context.Context, filter ListMeetingsFilter) ([]Meeting, error) {
	ctx = suitekit.WithTenantContextIfMissing(ctx, filter.OrgID, "")
	orgID := strings.TrimSpace(filter.OrgID)
	if !suitekit.IsUUID(orgID) {
		return []Meeting{}, nil
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	slug := strings.TrimSpace(filter.SpaceSlug)
	slugs := filter.SpaceSlugs
	if slugs == nil {
		slugs = []string{}
	}
	status := strings.TrimSpace(filter.Status)
	query := strings.TrimSpace(filter.Query)
	likePat := ""
	tsQuery := ""
	if query != "" {
		likePat = "%" + escapeLikePattern(query) + "%"
		tsQuery = BuildMeetingSearchQuery(query)
	}

	var (
		rows pgx.Rows
		err  error
	)
	ftsClause := func(qArg, likeArg, tsqArg string) string {
		if s.meetingsHasADR0011Cols {
			return fmt.Sprintf(`(
       (%s <> '' AND search_tokens IS NOT NULL AND search_tokens @@ plainto_tsquery('simple', %s))
       OR to_tsvector('simple', coalesce(title,'') || ' ' || coalesce(transcript_md,'') || ' ' || coalesce(user_notes_md,'') || ' ' || coalesce(enhanced_md,'')) @@ plainto_tsquery('simple', %s)
       OR title ILIKE %s ESCAPE '\' OR transcript_md ILIKE %s ESCAPE '\' OR user_notes_md ILIKE %s ESCAPE '\' OR enhanced_md ILIKE %s ESCAPE '\'
  )`, tsqArg, tsqArg, qArg, likeArg, likeArg, likeArg, likeArg)
		}
		return fmt.Sprintf(`(
       to_tsvector('simple', coalesce(title,'') || ' ' || coalesce(transcript_md,'') || ' ' || coalesce(user_notes_md,'') || ' ' || coalesce(enhanced_md,'')) @@ plainto_tsquery('simple', %s)
       OR title ILIKE %s ESCAPE '\' OR transcript_md ILIKE %s ESCAPE '\' OR user_notes_md ILIKE %s ESCAPE '\' OR enhanced_md ILIKE %s ESCAPE '\'
  )`, qArg, likeArg, likeArg, likeArg, likeArg)
	}

	if s.meetingsHasSpaceSlug {
		if s.meetingsHasADR0011Cols {
			q := fmt.Sprintf(`
SELECT %s
FROM app_workspace_meetings.meetings
WHERE org_id = $1::uuid
  AND ($2 = '' OR space_slug = $2)
  AND (COALESCE(cardinality($3::text[]), 0) = 0 OR space_slug = ANY($3::text[]))
  AND ($4 = '' OR status = $4)
  AND ($5 = '' OR %s)
ORDER BY created_at DESC
LIMIT $8 OFFSET $9`, s.meetingSelectColumns(), ftsClause("$5", "$6", "$7"))
			rows, err = s.pool.Query(ctx, q, orgID, slug, slugs, status, query, likePat, tsQuery, limit, offset)
		} else {
			q := fmt.Sprintf(`
SELECT %s
FROM app_workspace_meetings.meetings
WHERE org_id = $1::uuid
  AND ($2 = '' OR space_slug = $2)
  AND (COALESCE(cardinality($3::text[]), 0) = 0 OR space_slug = ANY($3::text[]))
  AND ($4 = '' OR status = $4)
  AND ($5 = '' OR %s)
ORDER BY created_at DESC
LIMIT $7 OFFSET $8`, s.meetingSelectColumns(), ftsClause("$5", "$6", ""))
			rows, err = s.pool.Query(ctx, q, orgID, slug, slugs, status, query, likePat, limit, offset)
		}
	} else {
		if s.meetingsHasADR0011Cols {
			q := fmt.Sprintf(`
SELECT %s
FROM app_workspace_meetings.meetings
WHERE org_id = $1::uuid
  AND ($2 = '' OR status = $2)
  AND ($3 = '' OR %s)
ORDER BY created_at DESC
LIMIT $6 OFFSET $7`, s.meetingSelectColumns(), ftsClause("$3", "$4", "$5"))
			rows, err = s.pool.Query(ctx, q, orgID, status, query, likePat, tsQuery, limit, offset)
		} else {
			q := fmt.Sprintf(`
SELECT %s
FROM app_workspace_meetings.meetings
WHERE org_id = $1::uuid
  AND ($2 = '' OR status = $2)
  AND ($3 = '' OR %s)
ORDER BY created_at DESC
LIMIT $5 OFFSET $6`, s.meetingSelectColumns(), ftsClause("$3", "$4", ""))
			rows, err = s.pool.Query(ctx, q, orgID, status, query, likePat, limit, offset)
		}
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	mts, err := scanMeetings(rows)
	if err != nil {
		return nil, err
	}
	if spk := strings.ToLower(strings.TrimSpace(filter.Speaker)); spk != "" {
		filtered := make([]Meeting, 0, len(mts))
		for _, mt := range mts {
			if meetingHasSpeaker(mt, spk) {
				filtered = append(filtered, mt)
			}
		}
		mts = filtered
	}
	return mts, nil
}

func (s *PGStore) UpdateMeeting(ctx context.Context, id string, in UpdateMeetingInput) (*Meeting, error) {
	mt, err := s.GetMeeting(ctx, id)
	if err != nil {
		return nil, err
	}
	if in.Title != nil {
		t := strings.TrimSpace(*in.Title)
		if t == "" {
			return nil, fmt.Errorf("%w: title cannot be empty", ErrInvalidInput)
		}
		mt.Title = t
	}
	if in.RetentionPolicy != nil {
		r := strings.TrimSpace(*in.RetentionPolicy)
		if !isValidRetentionPolicy(r) {
			return nil, fmt.Errorf("%w: unsupported retention_policy %q", ErrInvalidInput, r)
		}
		mt.RetentionPolicy = r
		mt.PurgeRawAt = ComputePurgeRawAt(r, mt.CreatedAt)
	}
	if in.TemplateKey != nil {
		tk := strings.ToLower(strings.TrimSpace(*in.TemplateKey))
		if tk == "" {
			tk = TemplateGeneral
		}
		if !IsValidTemplateKey(tk) {
			return nil, fmt.Errorf("%w: unsupported template_key %q", ErrInvalidInput, *in.TemplateKey)
		}
		mt.TemplateKey = tk
	}
	if in.ProjectID != nil {
		pid := strings.TrimSpace(*in.ProjectID)
		if pid != "" && !suitekit.IsUUID(pid) {
			return nil, fmt.Errorf("%w: invalid project_id %q", ErrInvalidInput, pid)
		}
		mt.ProjectID = pid
	}
	const q = `
UPDATE app_workspace_meetings.meetings
SET title=$2, retention_policy=$3, purge_raw_at=$4, template_key=$5, project_id=NULLIF($6,'')::uuid, updated_at=now()
WHERE id=$1::uuid
RETURNING updated_at`
	if err := s.pool.QueryRow(ctx, q, mt.ID, mt.Title, mt.RetentionPolicy, mt.PurgeRawAt, mt.TemplateKey, mt.ProjectID).Scan(&mt.UpdatedAt); err != nil {
		return nil, err
	}
	hydrateMeetingDerived(mt)
	return mt, nil
}

func (s *PGStore) DeleteMeeting(ctx context.Context, id string) error {
	if !suitekit.IsUUID(id) {
		return ErrNotFound
	}
	ct, err := s.pool.Exec(ctx, `DELETE FROM app_workspace_meetings.meetings WHERE id=$1::uuid`, id)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	// Logical cascade cleanup for tables that omit physical FKs to meetings(id)
	// so non-owner 0001..0003 adopted upgrades remain 100% SQLSTATE-42501 safe.
	_, _ = s.pool.Exec(ctx, `DELETE FROM app_workspace_meetings.meeting_action_proposals WHERE meeting_id=$1::uuid`, id)
	_, _ = s.pool.Exec(ctx, `UPDATE app_workspace_meetings.capture_sessions SET meeting_id=NULL, updated_at=now() WHERE meeting_id=$1::uuid`, id)
	_, _ = s.pool.Exec(ctx, `UPDATE app_workspace_meetings.asr_evolution_candidates SET meeting_id=NULL, updated_at=now() WHERE meeting_id=$1::uuid`, id)
	return nil
}

func (s *PGStore) UpdateNotes(ctx context.Context, id string, in UpdateNotesInput) (*Meeting, error) {
	mt, err := s.GetMeeting(ctx, id)
	if err != nil {
		return nil, err
	}
	segsChanged := false
	if in.TranscriptMD != nil {
		mt.TranscriptMD = *in.TranscriptMD
		segsChanged = true
		if strings.TrimSpace(mt.TranscriptMD) == "" {
			mt.Segments = []TranscriptSegment{}
			mt.Chapters = []Chapter{}
			mt.Keywords = []Keyword{}
			mt.SummaryJSON.Speakers = []string{}
		} else if parsed, pErr := ParseTranscript(mt.TranscriptMD, FormatAuto); pErr == nil && len(parsed.Segments) > 0 {
			mt.Segments = parsed.Segments
			mt.SummaryJSON.Speakers = parsed.Speakers
		}
	}
	if in.UserNotesMD != nil {
		mt.UserNotesMD = *in.UserNotesMD
	}
	if in.EnhancedMD != nil {
		mt.EnhancedMD = *in.EnhancedMD
	}
	tokenSrc := BuildMeetingSearchTokenSource(mt.Title, mt.EnhancedMD, mt.UserNotesMD, mt.TranscriptMD)
	if segsChanged {
		segsJSON, _ := json.Marshal(mt.Segments)
		chapsJSON, _ := json.Marshal(mt.Chapters)
		kwsJSON, _ := json.Marshal(mt.Keywords)
		sumJSON, _ := json.Marshal(normalizeSummaryData(mt.SummaryJSON))
		if s.meetingsHasADR0011Cols {
			const q = `
UPDATE app_workspace_meetings.meetings
SET transcript_md=$2, user_notes_md=$3, enhanced_md=$4,
    segments_json=$5, chapters_json=$6, keywords_json=$7, summary_json=$8,
    search_tokens=to_tsvector('simple', $9),
    updated_at=now()
WHERE id=$1::uuid
RETURNING updated_at`
			if err := s.pool.QueryRow(ctx, q, mt.ID, mt.TranscriptMD, mt.UserNotesMD, mt.EnhancedMD, segsJSON, chapsJSON, kwsJSON, sumJSON, tokenSrc).Scan(&mt.UpdatedAt); err != nil {
				return nil, err
			}
		} else {
			const q = `
UPDATE app_workspace_meetings.meetings
SET transcript_md=$2, user_notes_md=$3, enhanced_md=$4,
    segments_json=$5, chapters_json=$6, keywords_json=$7, summary_json=$8,
    updated_at=now()
WHERE id=$1::uuid
RETURNING updated_at`
			if err := s.pool.QueryRow(ctx, q, mt.ID, mt.TranscriptMD, mt.UserNotesMD, mt.EnhancedMD, segsJSON, chapsJSON, kwsJSON, sumJSON).Scan(&mt.UpdatedAt); err != nil {
				return nil, err
			}
		}
	} else {
		if s.meetingsHasADR0011Cols {
			const q = `
UPDATE app_workspace_meetings.meetings
SET transcript_md=$2, user_notes_md=$3, enhanced_md=$4,
    search_tokens=to_tsvector('simple', $5), updated_at=now()
WHERE id=$1::uuid
RETURNING updated_at`
			if err := s.pool.QueryRow(ctx, q, mt.ID, mt.TranscriptMD, mt.UserNotesMD, mt.EnhancedMD, tokenSrc).Scan(&mt.UpdatedAt); err != nil {
				return nil, err
			}
		} else {
			const q = `
UPDATE app_workspace_meetings.meetings
SET transcript_md=$2, user_notes_md=$3, enhanced_md=$4, updated_at=now()
WHERE id=$1::uuid
RETURNING updated_at`
			if err := s.pool.QueryRow(ctx, q, mt.ID, mt.TranscriptMD, mt.UserNotesMD, mt.EnhancedMD).Scan(&mt.UpdatedAt); err != nil {
				return nil, err
			}
		}
	}
	hydrateMeetingDerived(mt)
	return mt, nil
}

func (s *PGStore) UpdateTranscriptionState(ctx context.Context, id, status string, progressPct int, stageMsg, errMsg string) (*Meeting, error) {
	if !suitekit.IsUUID(id) {
		return nil, ErrNotFound
	}
	if !isValidStatus(status) {
		return nil, fmt.Errorf("%w: invalid status %q", ErrInvalidInput, status)
	}
	if progressPct < 0 {
		progressPct = 0
	}
	if progressPct > 100 {
		progressPct = 100
	}
	ct, err := s.pool.Exec(ctx, `
UPDATE app_workspace_meetings.meetings
SET status=$2, progress_pct=$3, stage_message=$4, error_message=$5, updated_at=now()
WHERE id=$1::uuid`, id, status, progressPct, strings.TrimSpace(stageMsg), strings.TrimSpace(errMsg))
	if err != nil {
		return nil, err
	}
	if ct.RowsAffected() == 0 {
		return nil, ErrNotFound
	}
	return s.GetMeeting(ctx, id)
}

func (s *PGStore) AttachAudio(ctx context.Context, id, fileID, filename, mimeType string, sizeBytes int64, durationSec int, status, stageMsg string) (*Meeting, error) {
	mt, err := s.GetMeeting(ctx, id)
	if err != nil {
		return nil, err
	}
	if fileID != "" && !suitekit.IsUUID(fileID) {
		return nil, fmt.Errorf("%w: invalid audio_file_id %q", ErrInvalidInput, fileID)
	}
	if status == "" {
		status = mt.Status
	}
	if !isValidStatus(status) {
		return nil, fmt.Errorf("%w: invalid status %q", ErrInvalidInput, status)
	}
	if durationSec <= 0 {
		durationSec = mt.DurationSec
	}
	if strings.TrimSpace(filename) == "" {
		filename = mt.AudioFilename
	}
	if strings.TrimSpace(mimeType) == "" {
		mimeType = mt.AudioMimeType
	}
	if sizeBytes < 0 {
		sizeBytes = mt.AudioSizeBytes
	}
	const q = `
UPDATE app_workspace_meetings.meetings
SET audio_file_id=NULLIF($2,'')::uuid, audio_filename=$3, audio_mime_type=$4, audio_size_bytes=$5,
    duration_sec=$6, status=$7, stage_message=$8, error_message='', raw_purged_at=NULL, updated_at=now()
WHERE id=$1::uuid`
	if _, err := s.pool.Exec(ctx, q, mt.ID, fileID, strings.TrimSpace(filename), strings.TrimSpace(mimeType), sizeBytes, durationSec, status, strings.TrimSpace(stageMsg)); err != nil {
		return nil, err
	}
	return s.GetMeeting(ctx, mt.ID)
}

func (s *PGStore) ApplyTranscription(ctx context.Context, id string, transcriptMD string, segments []TranscriptSegment, chapters []Chapter, keywords []Keyword, summary SummaryData, durationSec int, asrModel, templateKey, stageMsg string) (*Meeting, error) {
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
	tokenSrc := BuildMeetingSearchTokenSource(mt.Title, mt.EnhancedMD, mt.UserNotesMD, transcriptMD)
	if s.meetingsHasADR0011Cols {
		const q = `
UPDATE app_workspace_meetings.meetings
SET transcript_md=$2, segments_json=$3, chapters_json=$4, keywords_json=$5, summary_json=$6,
    duration_sec=$7, asr_model=$8, template_key=$9, status='ready', progress_pct=100,
    stage_message=$10, error_message='', search_tokens=to_tsvector('simple', $11), updated_at=now()
WHERE id=$1::uuid`
		if _, err := s.pool.Exec(ctx, q, mt.ID, transcriptMD, segsJSON, chapsJSON, kwsJSON, sumJSON, durationSec, strings.TrimSpace(asrModel), templateKey, strings.TrimSpace(stageMsg), tokenSrc); err != nil {
			return nil, err
		}
	} else {
		const q = `
UPDATE app_workspace_meetings.meetings
SET transcript_md=$2, segments_json=$3, chapters_json=$4, keywords_json=$5, summary_json=$6,
    duration_sec=$7, asr_model=$8, template_key=$9, status='ready', progress_pct=100,
    stage_message=$10, error_message='', updated_at=now()
WHERE id=$1::uuid`
		if _, err := s.pool.Exec(ctx, q, mt.ID, transcriptMD, segsJSON, chapsJSON, kwsJSON, sumJSON, durationSec, strings.TrimSpace(asrModel), templateKey, strings.TrimSpace(stageMsg)); err != nil {
			return nil, err
		}
	}
	return s.GetMeeting(ctx, mt.ID)
}

func (s *PGStore) ApplyEnhancement(ctx context.Context, id string, out *EnhanceOutput) (*Meeting, error) {
	if out == nil {
		return nil, fmt.Errorf("%w: enhancement output is nil", ErrInvalidInput)
	}
	mt, err := s.GetMeeting(ctx, id)
	if err != nil {
		return nil, err
	}
	tk := out.TemplateKey
	if tk == "" || !IsValidTemplateKey(tk) {
		tk = mt.TemplateKey
	}
	actions := normalizeActionItems(out.ActionItems, mt.ID, mt.Title, mt.SpaceSlug)
	sumJSON, _ := json.Marshal(normalizeSummaryData(out.Summary))
	actJSON, _ := json.Marshal(actions)
	chapJSON, _ := json.Marshal(out.Chapters)
	kwJSON, _ := json.Marshal(out.Keywords)
	// CRITICAL: user_notes_md is intentionally NOT in the SET clause.
	tokenSrc := BuildMeetingSearchTokenSource(mt.Title, out.EnhancedMD, mt.UserNotesMD, mt.TranscriptMD)
	if s.meetingsHasADR0011Cols {
		const q = `
UPDATE app_workspace_meetings.meetings
SET enhanced_md=$2, summary_json=$3, action_items=$4, chapters_json=$5, keywords_json=$6, template_key=$7,
    search_tokens=to_tsvector('simple', $8), updated_at=now()
WHERE id=$1::uuid`
		if _, err := s.pool.Exec(ctx, q, mt.ID, out.EnhancedMD, sumJSON, actJSON, chapJSON, kwJSON, tk, tokenSrc); err != nil {
			return nil, err
		}
	} else {
		const q = `
UPDATE app_workspace_meetings.meetings
SET enhanced_md=$2, summary_json=$3, action_items=$4, chapters_json=$5, keywords_json=$6, template_key=$7, updated_at=now()
WHERE id=$1::uuid`
		if _, err := s.pool.Exec(ctx, q, mt.ID, out.EnhancedMD, sumJSON, actJSON, chapJSON, kwJSON, tk); err != nil {
			return nil, err
		}
	}
	return s.GetMeeting(ctx, mt.ID)
}

func (s *PGStore) UpdateSegmentsAndActions(ctx context.Context, id string, transcriptMD string, segments []TranscriptSegment, summary SummaryData, keywords []Keyword, actions []ActionItem) (*Meeting, error) {
	mt, err := s.GetMeeting(ctx, id)
	if err != nil {
		return nil, err
	}
	segsJSON, _ := json.Marshal(normalizeSegments(segments))
	sumJSON, _ := json.Marshal(normalizeSummaryData(summary))
	kwJSON, _ := json.Marshal(keywords)
	actJSON, _ := json.Marshal(normalizeActionItems(actions, mt.ID, mt.Title, mt.SpaceSlug))
	tokenSrc := BuildMeetingSearchTokenSource(mt.Title, mt.EnhancedMD, mt.UserNotesMD, transcriptMD)
	if s.meetingsHasADR0011Cols {
		const q = `
UPDATE app_workspace_meetings.meetings
SET transcript_md=$2, segments_json=$3, summary_json=$4, keywords_json=$5, action_items=$6,
    search_tokens=to_tsvector('simple', $7), updated_at=now()
WHERE id=$1::uuid`
		if _, err := s.pool.Exec(ctx, q, mt.ID, transcriptMD, segsJSON, sumJSON, kwJSON, actJSON, tokenSrc); err != nil {
			return nil, err
		}
	} else {
		const q = `
UPDATE app_workspace_meetings.meetings
SET transcript_md=$2, segments_json=$3, summary_json=$4, keywords_json=$5, action_items=$6, updated_at=now()
WHERE id=$1::uuid`
		if _, err := s.pool.Exec(ctx, q, mt.ID, transcriptMD, segsJSON, sumJSON, kwJSON, actJSON); err != nil {
			return nil, err
		}
	}
	return s.GetMeeting(ctx, mt.ID)
}

func (s *PGStore) UpsertActionItems(ctx context.Context, id string, items []ActionItem) (*Meeting, error) {
	mt, err := s.GetMeeting(ctx, id)
	if err != nil {
		return nil, err
	}
	mt.ActionItems = normalizeActionItems(items, mt.ID, mt.Title, mt.SpaceSlug)
	raw, _ := json.Marshal(mt.ActionItems)
	const q = `UPDATE app_workspace_meetings.meetings SET action_items=$2, updated_at=now() WHERE id=$1::uuid RETURNING updated_at`
	if err := s.pool.QueryRow(ctx, q, mt.ID, raw).Scan(&mt.UpdatedAt); err != nil {
		return nil, err
	}
	hydrateMeetingDerived(mt)
	return mt, nil
}

func (s *PGStore) AddAttachment(ctx context.Context, att MeetingAttachment) (*MeetingAttachment, error) {
	ctx = suitekit.WithTenantContextIfMissing(ctx, att.OrgID, "")
	att.Filename = strings.TrimSpace(att.Filename)
	if att.MeetingID == "" || att.Filename == "" {
		return nil, fmt.Errorf("%w: meeting_id and filename are required", ErrInvalidInput)
	}
	kind, err := normalizeAttachmentKind(att.Kind, s.attachmentsAllowAudio)
	if err != nil {
		return nil, err
	}
	att.Kind = kind
	if att.ParseStatus == "" {
		att.ParseStatus = AttachmentParseReady
	}
	if !isValidParseStatus(att.ParseStatus) {
		return nil, fmt.Errorf("%w: unsupported parse_status %q", ErrInvalidInput, att.ParseStatus)
	}
	if att.FileID != "" && !suitekit.IsUUID(att.FileID) {
		return nil, fmt.Errorf("%w: invalid file_id %q", ErrInvalidInput, att.FileID)
	}
	mt, err := s.GetMeeting(ctx, att.MeetingID)
	if err != nil {
		return nil, err
	}
	if att.ID == "" {
		att.ID = suitekit.NewUUID()
	}
	if att.OrgID == "" {
		att.OrgID = mt.OrgID
	}
	if att.SpaceID == "" {
		att.SpaceID = mt.SpaceID
	}
	if att.CreatedBy != "" && !suitekit.IsUUID(att.CreatedBy) {
		att.CreatedBy = ""
	}
	att.CharCount = utf8.RuneCountInString(att.ExtractedText)
	const q = `
INSERT INTO app_workspace_meetings.meeting_attachments
  (id, meeting_id, org_id, space_id, file_id, filename, mime_type, size_bytes, kind, parse_status, parse_error, extracted_text, char_count, created_by)
VALUES ($1,$2,$3,$4,NULLIF($5,'')::uuid,$6,$7,$8,$9,$10,$11,$12,$13,NULLIF($14,'')::uuid)
RETURNING created_at, updated_at`
	if err := s.pool.QueryRow(ctx, q,
		att.ID, att.MeetingID, att.OrgID, att.SpaceID, att.FileID, att.Filename, att.MimeType, att.SizeBytes,
		att.Kind, att.ParseStatus, att.ParseError, att.ExtractedText, att.CharCount, att.CreatedBy,
	).Scan(&att.CreatedAt, &att.UpdatedAt); err != nil {
		return nil, err
	}
	return &att, nil
}

func (s *PGStore) ListAttachments(ctx context.Context, meetingID string) ([]MeetingAttachment, error) {
	if !suitekit.IsUUID(meetingID) {
		return []MeetingAttachment{}, nil
	}
	const q = `
SELECT id::text, meeting_id::text, org_id::text, space_id::text, COALESCE(file_id::text, ''),
       filename, mime_type, size_bytes, kind, parse_status, parse_error, extracted_text, char_count,
       COALESCE(created_by::text, ''), created_at, updated_at
FROM app_workspace_meetings.meeting_attachments
WHERE meeting_id = $1::uuid
ORDER BY created_at DESC`
	rows, err := s.pool.Query(ctx, q, meetingID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]MeetingAttachment, 0)
	for rows.Next() {
		var a MeetingAttachment
		if err := rows.Scan(
			&a.ID, &a.MeetingID, &a.OrgID, &a.SpaceID, &a.FileID,
			&a.Filename, &a.MimeType, &a.SizeBytes, &a.Kind, &a.ParseStatus, &a.ParseError, &a.ExtractedText, &a.CharCount,
			&a.CreatedBy, &a.CreatedAt, &a.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *PGStore) DeleteAttachment(ctx context.Context, meetingID, attID string) error {
	if !suitekit.IsUUID(meetingID) || !suitekit.IsUUID(attID) {
		return ErrNotFound
	}
	ct, err := s.pool.Exec(ctx, `DELETE FROM app_workspace_meetings.meeting_attachments WHERE id=$1::uuid AND meeting_id=$2::uuid`, attID, meetingID)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PGStore) CreateRule(ctx context.Context, rule MeetingRule) (*MeetingRule, error) {
	ctx = suitekit.WithTenantContextIfMissing(ctx, rule.OrgID, "")
	rule.Name = strings.TrimSpace(rule.Name)
	if rule.Name == "" {
		return nil, fmt.Errorf("%w: rule name is required", ErrInvalidInput)
	}
	rule.OrgID = strings.TrimSpace(rule.OrgID)
	rule.SpaceID = strings.TrimSpace(rule.SpaceID)
	if !suitekit.IsUUID(rule.OrgID) {
		return nil, fmt.Errorf("%w: org_id must be a valid UUID", ErrInvalidInput)
	}
	if !suitekit.IsUUID(rule.SpaceID) {
		return nil, fmt.Errorf("%w: space_id must be a valid UUID", ErrInvalidInput)
	}
	if rule.TargetTableID != "" && !suitekit.IsUUID(rule.TargetTableID) {
		return nil, fmt.Errorf("%w: invalid target_table_id %q", ErrInvalidInput, rule.TargetTableID)
	}
	if rule.ID == "" {
		rule.ID = suitekit.NewUUID()
	} else if !suitekit.IsUUID(rule.ID) {
		return nil, fmt.Errorf("%w: id must be a valid UUID", ErrInvalidInput)
	}
	if rule.Kind == "" {
		rule.Kind = RuleKindTemplate
	}
	if rule.Kind != RuleKindTemplate && rule.Kind != RuleKindRecipe {
		return nil, fmt.Errorf("%w: rule kind must be template or recipe", ErrInvalidInput)
	}

	var err error
	if s.rulesHasSpaceSlug {
		const q = `
INSERT INTO app_workspace_meetings.meeting_rules
  (id, org_id, space_id, space_slug, kind, name, prompt_template, target_table_id, auto_extract, enabled)
VALUES ($1,$2,$3,$4,$5,$6,$7,NULLIF($8,'')::uuid,$9,$10)
RETURNING created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			rule.ID, rule.OrgID, rule.SpaceID, rule.SpaceSlug, rule.Kind, rule.Name, rule.PromptTemplate, rule.TargetTableID, rule.AutoExtract, rule.Enabled,
		).Scan(&rule.CreatedAt, &rule.UpdatedAt)
	} else {
		const q = `
INSERT INTO app_workspace_meetings.meeting_rules
  (id, org_id, space_id, kind, name, prompt_template, target_table_id, auto_extract, enabled)
VALUES ($1,$2,$3,$4,$5,$6,NULLIF($7,'')::uuid,$8,$9)
RETURNING created_at, updated_at`
		err = s.pool.QueryRow(ctx, q,
			rule.ID, rule.OrgID, rule.SpaceID, rule.Kind, rule.Name, rule.PromptTemplate, rule.TargetTableID, rule.AutoExtract, rule.Enabled,
		).Scan(&rule.CreatedAt, &rule.UpdatedAt)
	}
	if err != nil {
		if strings.Contains(err.Error(), "23505") {
			return nil, fmt.Errorf("%w: rule %q already exists", ErrConflict, rule.ID)
		}
		return nil, err
	}
	return &rule, nil
}

func (s *PGStore) GetRule(ctx context.Context, id string) (*MeetingRule, error) {
	if !suitekit.IsUUID(id) {
		return nil, ErrNotFound
	}
	slugExpr := "''::text"
	if s.rulesHasSpaceSlug {
		slugExpr = "space_slug"
	}
	q := fmt.Sprintf(`
SELECT id::text, org_id::text, space_id::text, %s, kind, name, prompt_template,
       COALESCE(target_table_id::text, ''), auto_extract, enabled, created_at, updated_at
FROM app_workspace_meetings.meeting_rules
WHERE id = $1::uuid`, slugExpr)
	var r MeetingRule
	err := s.pool.QueryRow(ctx, q, id).Scan(
		&r.ID, &r.OrgID, &r.SpaceID, &r.SpaceSlug, &r.Kind, &r.Name, &r.PromptTemplate,
		&r.TargetTableID, &r.AutoExtract, &r.Enabled, &r.CreatedAt, &r.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *PGStore) ListRules(ctx context.Context, orgID, spaceSlug, kind string) ([]MeetingRule, error) {
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	orgID = strings.TrimSpace(orgID)
	if !suitekit.IsUUID(orgID) {
		return []MeetingRule{}, nil
	}
	spaceSlug = strings.TrimSpace(spaceSlug)
	kind = strings.ToLower(strings.TrimSpace(kind))
	var (
		rows pgx.Rows
		err  error
	)
	if s.rulesHasSpaceSlug {
		const q = `
SELECT id::text, org_id::text, space_id::text, space_slug, kind, name, prompt_template,
       COALESCE(target_table_id::text, ''), auto_extract, enabled, created_at, updated_at
FROM app_workspace_meetings.meeting_rules
WHERE org_id = $1::uuid
  AND ($2 = '' OR space_slug = $2)
  AND ($3 = '' OR kind = $3)
ORDER BY created_at DESC`
		rows, err = s.pool.Query(ctx, q, orgID, spaceSlug, kind)
	} else {
		const q = `
SELECT id::text, org_id::text, space_id::text, ''::text, kind, name, prompt_template,
       COALESCE(target_table_id::text, ''), auto_extract, enabled, created_at, updated_at
FROM app_workspace_meetings.meeting_rules
WHERE org_id = $1::uuid
  AND ($2 = '' OR kind = $2)
ORDER BY created_at DESC`
		rows, err = s.pool.Query(ctx, q, orgID, kind)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]MeetingRule, 0)
	for rows.Next() {
		var r MeetingRule
		if err := rows.Scan(&r.ID, &r.OrgID, &r.SpaceID, &r.SpaceSlug, &r.Kind, &r.Name, &r.PromptTemplate, &r.TargetTableID, &r.AutoExtract, &r.Enabled, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *PGStore) UpdateRule(ctx context.Context, id string, in UpdateRuleInput) (*MeetingRule, error) {
	r, err := s.GetRule(ctx, id)
	if err != nil {
		return nil, err
	}
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" {
			return nil, fmt.Errorf("%w: rule name cannot be empty", ErrInvalidInput)
		}
		r.Name = name
	}
	if in.PromptTemplate != nil {
		r.PromptTemplate = *in.PromptTemplate
	}
	if in.TargetTableID != nil {
		tid := strings.TrimSpace(*in.TargetTableID)
		if tid != "" && !suitekit.IsUUID(tid) {
			return nil, fmt.Errorf("%w: invalid target_table_id %q", ErrInvalidInput, tid)
		}
		r.TargetTableID = tid
	}
	if in.AutoExtract != nil {
		r.AutoExtract = *in.AutoExtract
	}
	if in.Enabled != nil {
		r.Enabled = *in.Enabled
	}
	const q = `
UPDATE app_workspace_meetings.meeting_rules
SET name=$2, prompt_template=$3, target_table_id=NULLIF($4,'')::uuid, auto_extract=$5, enabled=$6, updated_at=now()
WHERE id=$1::uuid
RETURNING updated_at`
	if err := s.pool.QueryRow(ctx, q, r.ID, r.Name, r.PromptTemplate, r.TargetTableID, r.AutoExtract, r.Enabled).Scan(&r.UpdatedAt); err != nil {
		return nil, err
	}
	return r, nil
}

func (s *PGStore) DeleteRule(ctx context.Context, id string) error {
	if !suitekit.IsUUID(id) {
		return ErrNotFound
	}
	ct, err := s.pool.Exec(ctx, `DELETE FROM app_workspace_meetings.meeting_rules WHERE id=$1::uuid`, id)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PGStore) SearchMeetings(ctx context.Context, orgID, query string, spaceSlugs []string, limit int) ([]Meeting, error) {
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	if limit <= 0 {
		limit = 20
	}
	return s.ListMeetings(ctx, ListMeetingsFilter{
		OrgID:      orgID,
		SpaceSlugs: spaceSlugs,
		Query:      query,
		Limit:      limit,
	})
}

func (s *PGStore) PurgeExpiredRaw(ctx context.Context, orgID string, now time.Time) (*PurgeResult, error) {
	ctx = suitekit.WithTenantContextIfMissing(ctx, orgID, "")
	orgID = strings.TrimSpace(orgID)
	if !suitekit.IsUUID(orgID) {
		return &PurgeResult{PurgedMeetingIDs: []string{}}, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	rows, err := tx.Query(ctx, `
SELECT id::text, (audio_file_id IS NOT NULL OR audio_filename <> ''), title, enhanced_md, user_notes_md
FROM app_workspace_meetings.meetings
WHERE org_id = $1::uuid
  AND purge_raw_at IS NOT NULL
  AND purge_raw_at <= $2
  AND raw_purged_at IS NULL
ORDER BY purge_raw_at ASC, id ASC
FOR UPDATE SKIP LOCKED`, orgID, now)
	if err != nil {
		return nil, err
	}
	type cand struct {
		id         string
		hasAudio   bool
		title      string
		enhancedMD string
		userNotes  string
	}
	var cands []cand
	for rows.Next() {
		var c cand
		if err := rows.Scan(&c.id, &c.hasAudio, &c.title, &c.enhancedMD, &c.userNotes); err != nil {
			rows.Close()
			return nil, err
		}
		cands = append(cands, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	res := &PurgeResult{PurgedMeetingIDs: make([]string, 0, len(cands))}
	for _, c := range cands {
		if s.meetingsHasADR0011Cols {
			reindexed := BuildMeetingSearchTokenSource(c.title, c.enhancedMD, c.userNotes, "")
			if _, err := tx.Exec(ctx, `
UPDATE app_workspace_meetings.meetings
SET transcript_md = '',
    segments_json = '[]'::jsonb,
    raw_segments_json = '[]'::jsonb,
    speaker_centroids_json = '{}'::jsonb,
    speaker_matches_json = '{}'::jsonb,
    search_tokens = to_tsvector('simple', $3),
    audio_file_id = NULL,
    audio_filename = '',
    audio_mime_type = '',
    audio_size_bytes = 0,
    raw_purged_at = $2,
    updated_at = $2
WHERE id = $1::uuid AND raw_purged_at IS NULL`, c.id, now, reindexed); err != nil {
				return nil, err
			}
		} else {
			if _, err := tx.Exec(ctx, `
UPDATE app_workspace_meetings.meetings
SET transcript_md = '',
    segments_json = '[]'::jsonb,
    audio_file_id = NULL,
    audio_filename = '',
    audio_mime_type = '',
    audio_size_bytes = 0,
    raw_purged_at = $2,
    updated_at = $2
WHERE id = $1::uuid AND raw_purged_at IS NULL`, c.id, now); err != nil {
				return nil, err
			}
		}
		res.PurgedCount++
		if c.hasAudio {
			res.AudioFilesDeleted++
		}
		res.PurgedMeetingIDs = append(res.PurgedMeetingIDs, c.id)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return res, nil
}

func (s *PGStore) DeleteBySpace(ctx context.Context, spaceID, spaceSlug string) (int, error) {
	if !suitekit.IsUUID(spaceID) {
		spaceID = ""
	}
	spaceSlug = strings.TrimSpace(spaceSlug)
	if spaceID == "" && spaceSlug == "" {
		return 0, nil
	}
	var total int64
	if s.meetingsHasSpaceSlug {
		ct1, err := s.pool.Exec(ctx, `DELETE FROM app_workspace_meetings.meetings WHERE ($1 <> '' AND space_id = NULLIF($1, '')::uuid) OR ($2 <> '' AND space_slug = $2)`, spaceID, spaceSlug)
		if err != nil {
			return 0, err
		}
		total += ct1.RowsAffected()
	} else if spaceID != "" {
		ct1, err := s.pool.Exec(ctx, `DELETE FROM app_workspace_meetings.meetings WHERE space_id = $1::uuid`, spaceID)
		if err != nil {
			return 0, err
		}
		total += ct1.RowsAffected()
	}

	if s.rulesHasSpaceSlug {
		ct2, err := s.pool.Exec(ctx, `DELETE FROM app_workspace_meetings.meeting_rules WHERE ($1 <> '' AND space_id = NULLIF($1, '')::uuid) OR ($2 <> '' AND space_slug = $2)`, spaceID, spaceSlug)
		if err != nil {
			return 0, err
		}
		total += ct2.RowsAffected()
	} else if spaceID != "" {
		ct2, err := s.pool.Exec(ctx, `DELETE FROM app_workspace_meetings.meeting_rules WHERE space_id = $1::uuid`, spaceID)
		if err != nil {
			return 0, err
		}
		total += ct2.RowsAffected()
	}

	// Best-effort cleanup of ADR-0011 space-scoped tables (meetings CASCADE removes meeting_action_proposals).
	if s.captureHasSpaceSlug {
		_, _ = s.pool.Exec(ctx, `DELETE FROM app_workspace_meetings.capture_sessions WHERE ($1 <> '' AND space_id = NULLIF($1, '')::uuid) OR ($2 <> '' AND space_slug = $2)`, spaceID, spaceSlug)
	} else if spaceID != "" {
		_, _ = s.pool.Exec(ctx, `DELETE FROM app_workspace_meetings.capture_sessions WHERE space_id = $1::uuid`, spaceID)
	}
	if s.glossaryHasSpaceSlug {
		_, _ = s.pool.Exec(ctx, `DELETE FROM app_workspace_meetings.asr_glossary_terms WHERE ($1 <> '' AND space_id = NULLIF($1, '')::uuid) OR ($2 <> '' AND space_slug = $2)`, spaceID, spaceSlug)
	} else if spaceID != "" {
		_, _ = s.pool.Exec(ctx, `DELETE FROM app_workspace_meetings.asr_glossary_terms WHERE space_id = $1::uuid`, spaceID)
	}
	if s.evolutionHasSpaceSlug {
		_, _ = s.pool.Exec(ctx, `DELETE FROM app_workspace_meetings.asr_evolution_candidates WHERE ($1 <> '' AND space_id = NULLIF($1, '')::uuid) OR ($2 <> '' AND space_slug = $2)`, spaceID, spaceSlug)
	} else if spaceID != "" {
		_, _ = s.pool.Exec(ctx, `DELETE FROM app_workspace_meetings.asr_evolution_candidates WHERE space_id = $1::uuid`, spaceID)
	}
	return int(total), nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanSingleMeeting(sc rowScanner) (*Meeting, error) {
	var mt Meeting
	var sumRaw, itemsRaw, segsRaw, chapsRaw, kwsRaw, rawSegsRaw, centroidsRaw, matchesRaw []byte
	if err := sc.Scan(
		&mt.ID, &mt.OrgID, &mt.SpaceID, &mt.SpaceSlug, &mt.Title, &mt.Source, &mt.Status,
		&mt.ProgressPct, &mt.StageMessage, &mt.ErrorMessage, &mt.ASRModel,
		&mt.AudioFileID, &mt.AudioFilename, &mt.AudioMimeType, &mt.AudioSizeBytes,
		&mt.TranscriptMDPath, &mt.TranscriptMD, &mt.UserNotesMD, &mt.EnhancedMD,
		&sumRaw, &itemsRaw, &segsRaw, &chapsRaw, &kwsRaw,
		&rawSegsRaw, &centroidsRaw, &matchesRaw,
		&mt.TemplateKey, &mt.ProjectID, &mt.ConsentMode, &mt.ConsentAckAt,
		&mt.RetentionPolicy, &mt.PurgeRawAt, &mt.RawPurgedAt, &mt.DurationSec,
		&mt.CreatedBy, &mt.PromotedFromMeetingID, &mt.PromotedBy, &mt.PromotedAt, &mt.CaptureSessionID,
		&mt.CreatedAt, &mt.UpdatedAt,
	); err != nil {
		return nil, err
	}
	_ = json.Unmarshal(sumRaw, &mt.SummaryJSON)
	_ = json.Unmarshal(itemsRaw, &mt.ActionItems)
	_ = json.Unmarshal(segsRaw, &mt.Segments)
	_ = json.Unmarshal(chapsRaw, &mt.Chapters)
	_ = json.Unmarshal(kwsRaw, &mt.Keywords)
	if len(rawSegsRaw) > 0 && string(rawSegsRaw) != "[]" {
		_ = json.Unmarshal(rawSegsRaw, &mt.RawSegments)
	}
	if len(centroidsRaw) > 0 && string(centroidsRaw) != "{}" {
		_ = json.Unmarshal(centroidsRaw, &mt.SpeakerCentroids)
	}
	if len(matchesRaw) > 0 && string(matchesRaw) != "{}" {
		_ = json.Unmarshal(matchesRaw, &mt.SpeakerMatches)
	}
	hydrateMeetingDerived(&mt)
	return &mt, nil
}

func scanMeetings(rows pgx.Rows) ([]Meeting, error) {
	out := make([]Meeting, 0)
	for rows.Next() {
		mt, err := scanSingleMeeting(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *mt)
	}
	return out, rows.Err()
}
