package meetings

import (
	"context"
	"strings"
)

// Standard fdbase.asr/v1 tool names exposed by ext-local-asr and compatible ASR plugins over ext/wire v2.
const (
	ASRToolTranscribe        = "asr.transcribe"
	ASRToolReprocess         = "asr.reprocess"
	ASRToolExtractVoiceprint = "asr.extract_voiceprint"
	ASRToolEvolveDiff        = "asr.evolve_diff"

	DefaultEmbeddingModelID = "campp-192-v1"
	DefaultChannelLayout    = "mono"
	ChannelLayoutDualTrack  = "dual_track_lr"
)

// ASRPluginVoiceprintCandidate matches the cross-repo wire v2 voiceprint input contract.
type ASRPluginVoiceprintCandidate struct {
	ID               string      `json:"id,omitempty"`
	Name             string      `json:"name"`
	Role             string      `json:"role,omitempty"`
	Aliases          []string    `json:"aliases,omitempty"`
	Centroid         []float32   `json:"centroid"`
	Prototypes       [][]float32 `json:"prototypes,omitempty"`
	IsAttendee       bool        `json:"is_attendee,omitempty"`
	EmbeddingModelID string      `json:"embedding_model_id,omitempty"`
}

// ASRPluginCorrectionRule matches the cross-repo wire v2 correction rule contract.
type ASRPluginCorrectionRule struct {
	Wrong string `json:"wrong"`
	Right string `json:"right"`
	Mode  string `json:"mode,omitempty"` // literal | ignorecase | regex
}

// ASRPluginSegment matches an ASR plugin raw/diarized segment.
type ASRPluginSegment struct {
	SpeakerID string  `json:"speaker_id,omitempty"`
	Speaker   string  `json:"speaker,omitempty"`
	Start     float64 `json:"start,omitempty"`
	End       float64 `json:"end,omitempty"`
	StartMS   int64   `json:"start_ms"`
	EndMS     int64   `json:"end_ms"`
	Text      string  `json:"text"`
	Channel   string  `json:"channel,omitempty"`
}

// ASRPluginSpeakerMatch matches speaker diarization/voiceprint identification metadata.
type ASRPluginSpeakerMatch struct {
	Status              string   `json:"status"` // confirmed | candidate | unknown
	Matched             bool     `json:"matched"`
	VoiceprintID        string   `json:"voiceprint_id,omitempty"`
	Name                string   `json:"name,omitempty"`
	Similarity          *float64 `json:"similarity,omitempty"`
	CandidateVoiceprint string   `json:"candidate_voiceprint_id,omitempty"`
	CandidateName       string   `json:"candidate_name,omitempty"`
	CandidateSimilarity *float64 `json:"candidate_similarity,omitempty"`
	Role                string   `json:"role,omitempty"`
	SpeakingSec         float64  `json:"speaking_sec,omitempty"`
	Source              string   `json:"source,omitempty"` // voiceprint | dual_track_left | override | none
}

// ASRPluginCorrectionHit describes a glossary/pinyin correction applied during ASR/reprocess.
type ASRPluginCorrectionHit struct {
	Type  string `json:"type"` // rule | pinyin_fuzzy | pinyin_near
	Wrong string `json:"wrong"`
	Right string `json:"right"`
	Count int    `json:"count"`
}

// ASRPluginTranscribeRequest is the wire v2 payload for `asr.transcribe`.
type ASRPluginTranscribeRequest struct {
	AudioTicketURL       string                         `json:"audio_ticket_url"`
	Filename             string                         `json:"filename,omitempty"`
	MimeType             string                         `json:"mime_type,omitempty"`
	Language             string                         `json:"language,omitempty"`
	ChannelLayout        string                         `json:"channel_layout,omitempty"`
	LocalUserName        string                         `json:"local_user_name,omitempty"`
	Hotwords             []string                       `json:"hotwords,omitempty"`
	Voiceprints          []ASRPluginVoiceprintCandidate `json:"voiceprints,omitempty"`
	VoiceprintCandidates []ASRPluginVoiceprintCandidate `json:"voiceprint_candidates,omitempty"`
	Corrections          []ASRPluginCorrectionRule      `json:"corrections,omitempty"`
	CorrectionRules      []ASRPluginCorrectionRule      `json:"correction_rules,omitempty"`
	ChineseEntities      []string                       `json:"chinese_entities,omitempty"`
	SpeakersHint         int                            `json:"speakers_hint,omitempty"`
}

// ASRPluginTranscribeResult is the wire v2 response data for `asr.transcribe`.
type ASRPluginTranscribeResult struct {
	Segments           []ASRPluginSegment               `json:"segments"`
	RawSegments        []ASRPluginSegment               `json:"raw_segments"`
	Text               string                           `json:"text"`
	SpeakerCentroids   map[string][]float32             `json:"speaker_centroids"`
	SpeakerMatches     map[string]ASRPluginSpeakerMatch `json:"speaker_matches"`
	CorrectionsApplied []ASRPluginCorrectionHit         `json:"corrections_applied"`
	EmbeddingModelID   string                           `json:"embedding_model_id"`
	Language           string                           `json:"language"`
	DurationSec        float64                          `json:"duration_sec"`
	ChannelLayout      string                           `json:"channel_layout"`
	HotwordsUsed       []string                         `json:"hotwords_used"`
	ElapsedSec         float64                          `json:"elapsed_sec"`
	BackendMode        string                           `json:"backend_mode,omitempty"`
}

// ASRPluginReprocessRequest is the 0-GPU wire v2 payload for `asr.reprocess`.
type ASRPluginReprocessRequest struct {
	RawSegments          []ASRPluginSegment             `json:"raw_segments"`
	SpeakerCentroids     map[string][]float32           `json:"speaker_centroids,omitempty"`
	Voiceprints          []ASRPluginVoiceprintCandidate `json:"voiceprints,omitempty"`
	VoiceprintCandidates []ASRPluginVoiceprintCandidate `json:"voiceprint_candidates,omitempty"`
	SpeakerOverrides     map[string]string              `json:"speaker_overrides,omitempty"`
	Corrections          []ASRPluginCorrectionRule      `json:"corrections,omitempty"`
	CorrectionRules      []ASRPluginCorrectionRule      `json:"correction_rules,omitempty"`
	ChineseEntities      []string                       `json:"chinese_entities,omitempty"`
}

// ASRPluginReprocessResult is the wire v2 response data for `asr.reprocess`.
type ASRPluginReprocessResult struct {
	Segments           []ASRPluginSegment               `json:"segments"`
	SpeakerCentroids   map[string][]float32             `json:"speaker_centroids,omitempty"`
	SpeakerMatches     map[string]ASRPluginSpeakerMatch `json:"speaker_matches"`
	CorrectionsApplied []ASRPluginCorrectionHit         `json:"corrections_applied"`
	Text               string                           `json:"text"`
	EmbeddingModelID   string                           `json:"embedding_model_id"`
	ElapsedSec         float64                          `json:"elapsed_sec"`
}

// ASRPluginExtractVoiceprintRequest is the wire v2 payload for `asr.extract_voiceprint`.
type ASRPluginExtractVoiceprintRequest struct {
	AudioTicketURL string   `json:"audio_ticket_url"`
	Filename       string   `json:"filename,omitempty"`
	StartSec       *float64 `json:"start_sec,omitempty"`
	EndSec         *float64 `json:"end_sec,omitempty"`
}

// ASRPluginExtractVoiceprintResult is the wire v2 response data for `asr.extract_voiceprint`.
type ASRPluginExtractVoiceprintResult struct {
	Embedding192D     []float32 `json:"embedding_192d"`
	EmbeddingModelID  string    `json:"embedding_model_id"`
	QualityScore      float64   `json:"quality_score"`
	SpeechDurationSec float64   `json:"speech_duration_sec"`
	DetectedSpeakers  int       `json:"detected_speakers"`
	SelectedSpeakerID string    `json:"selected_speaker_id"`
}

// ASRPluginEvolveDiffRequest is the 0-GPU wire v2 payload for `asr.evolve_diff`.
type ASRPluginEvolveDiffRequest struct {
	RawText    string `json:"raw_text"`
	EditedText string `json:"edited_text"`
}

// ASRPluginDiffCandidate matches a single item in `asr.evolve_diff` output.
type ASRPluginDiffCandidate struct {
	Wrong       string `json:"wrong"`
	Right       string `json:"right"`
	Occurrences int    `json:"occurrences"`
	PinyinMatch bool   `json:"pinyin_match"`
	PinyinNear  bool   `json:"pinyin_near"`
}

// ASRPluginEvolveDiffResult is the wire v2 response data for `asr.evolve_diff`.
type ASRPluginEvolveDiffResult struct {
	DiffCandidates []ASRPluginDiffCandidate `json:"diff_candidates"`
	Count          int                      `json:"count"`
}

// ASRPluginClient invokes standard `fdbase.asr/v1` plugin tools (`ext-local-asr` or any
// wire v2 compliant ASR plugin) while keeping OpenAICompatibleASRClient 100% parity-compatible.
type ASRPluginClient interface {
	Available(ctx context.Context) (pluginSlug string, ok bool)
	Transcribe(ctx context.Context, req ASRPluginTranscribeRequest) (*ASRPluginTranscribeResult, error)
	Reprocess(ctx context.Context, req ASRPluginReprocessRequest) (*ASRPluginReprocessResult, error)
	ExtractVoiceprint(ctx context.Context, req ASRPluginExtractVoiceprintRequest) (*ASRPluginExtractVoiceprintResult, error)
	EvolveDiff(ctx context.Context, req ASRPluginEvolveDiffRequest) (*ASRPluginEvolveDiffResult, error)
}

func pluginSegmentsToTranscriptSegments(in []ASRPluginSegment) []TranscriptSegment {
	out := make([]TranscriptSegment, 0, len(in))
	for _, seg := range in {
		txt := strings.TrimSpace(seg.Text)
		if txt == "" {
			continue
		}
		startMS := seg.StartMS
		if startMS <= 0 && seg.Start > 0 {
			startMS = int64(seg.Start * 1000)
		}
		endMS := seg.EndMS
		if endMS <= 0 && seg.End > 0 {
			endMS = int64(seg.End * 1000)
		}
		if endMS < startMS {
			endMS = startMS
		}
		startSec := int(startMS / 1000)
		endSec := int((endMS + 500) / 1000)
		spkName := strings.TrimSpace(seg.Speaker)
		spkID := strings.TrimSpace(seg.SpeakerID)
		if spkName == "" {
			spkName = spkID
		}
		out = append(out, TranscriptSegment{
			SpeakerID:   spkID,
			SpeakerName: spkName,
			Speaker:     spkName,
			StartMS:     startMS,
			EndMS:       endMS,
			StartSec:    startSec,
			EndSec:      endSec,
			Timestamp:   FormatTimestamp(startSec),
			Text:        txt,
		})
	}
	return normalizeSegments(out)
}

func transcriptSegmentsToPluginSegments(in []TranscriptSegment) []ASRPluginSegment {
	out := make([]ASRPluginSegment, 0, len(in))
	for _, seg := range in {
		out = append(out, ASRPluginSegment{
			SpeakerID: seg.SpeakerID,
			Speaker:   firstNonEmpty(seg.SpeakerName, seg.Speaker),
			Start:     float64(seg.StartMS) / 1000.0,
			End:       float64(seg.EndMS) / 1000.0,
			StartMS:   seg.StartMS,
			EndMS:     seg.EndMS,
			Text:      seg.Text,
			Channel:   DefaultChannelLayout,
		})
	}
	return out
}
