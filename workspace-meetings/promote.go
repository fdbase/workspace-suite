package meetings

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

// PromoteMeetingInput configures explicit promotion of a meeting (typically from a `personal-*` space)
// into a target team/shared space with optional raw-audio stripping, speaker redaction, PII redaction,
// and tenant voiceprint policy gating.
type PromoteMeetingInput struct {
	TargetSpaceID            string `json:"target_space_id,omitempty"`
	TargetSpaceSlug          string `json:"target_space_slug,omitempty"`
	StripRawAudio            bool   `json:"strip_raw_audio,omitempty"`
	RedactSpeakers           bool   `json:"redact_speakers,omitempty"`
	RedactPII                bool   `json:"redact_pii,omitempty"`
	IncludeVoiceprintMatches bool   `json:"include_voiceprint_matches,omitempty"`
	Note                     string `json:"note,omitempty"`
}

var (
	rePIIEmail = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	rePIIPhone = regexp.MustCompile(`(?:\+?\d{1,3}[-.\s]?)?(?:\(?\d{3}\)?[-.\s]?)?\d{3,4}[-.\s]?\d{4}`)
	rePIICNId  = regexp.MustCompile(`\b\d{17}[\dXx]\b`)
	rePIIToken = regexp.MustCompile(`(?i)\b(?:sk-[a-z0-9]{12,}|gh[pousr]_[a-z0-9]{16,})\b`)
)

func redactPIIText(raw string) (string, int) {
	if strings.TrimSpace(raw) == "" {
		return raw, 0
	}
	count := 0
	replaceAll := func(s string, re *regexp.Regexp, mask string) string {
		return re.ReplaceAllStringFunc(s, func(_ string) string {
			count++
			return mask
		})
	}
	out := replaceAll(raw, rePIIToken, "[REDACTED_SECRET]")
	out = replaceAll(out, rePIIEmail, "[REDACTED_EMAIL]")
	out = replaceAll(out, rePIICNId, "[REDACTED_ID]")
	out = replaceAll(out, rePIIPhone, "[REDACTED_PHONE]")
	return out, count
}

// PromoteMeeting explicitly copies an authorized source meeting into an authorized target space
// with strict privacy transformations and voiceprint policy guardrails.
func (p *Plugin) PromoteMeeting(ctx context.Context, principal extsdk.Principal, sourceMeetingID string, in PromoteMeetingInput) (*Meeting, error) {
	src, err := p.loadAuthorizedMeeting(ctx, principal, sourceMeetingID, accessRead)
	if err != nil {
		return nil, err
	}

	targetOrgID, targetSpaceID, targetSpaceSlug, err := resolveCreateTenantScope(principal, src.OrgID, in.TargetSpaceID, in.TargetSpaceSlug)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(targetOrgID, src.OrgID) {
		return nil, ErrForbidden
	}
	if strings.EqualFold(targetSpaceID, src.SpaceID) || (targetSpaceSlug != "" && src.SpaceSlug != "" && strings.EqualFold(targetSpaceSlug, src.SpaceSlug)) {
		return nil, fmt.Errorf("%w: cannot promote meeting to the same space", ErrInvalidInput)
	}

	vpState, err := p.store.GetVoiceprintPolicy(ctx, targetOrgID)
	if err != nil {
		return nil, err
	}
	stripVoiceprints := vpState.Policy == VoiceprintPolicyDisabled || !in.IncludeVoiceprintMatches || in.RedactSpeakers

	segments := cloneTranscriptSegments(src.Segments)
	rawSegments := cloneASRPluginSegments(src.RawSegments)
	summary := cloneSummaryData(src.SummaryJSON)
	actionItems := cloneActionItems(src.ActionItems)
	chapters := cloneChapters(src.Chapters)
	keywords := cloneKeywords(src.Keywords)

	transcriptMD := src.TranscriptMD
	userNotesMD := src.UserNotesMD
	enhancedMD := src.EnhancedMD
	title := src.Title

	audioFileID := src.AudioFileID
	audioFilename := src.AudioFilename
	audioMimeType := src.AudioMimeType
	audioSizeBytes := src.AudioSizeBytes
	if in.StripRawAudio {
		audioFileID = ""
		audioFilename = ""
		audioMimeType = ""
		audioSizeBytes = 0
		rawSegments = []ASRPluginSegment{}
	}

	if in.RedactSpeakers {
		segments, rawSegments, summary, actionItems, chapters, transcriptMD, userNotesMD, enhancedMD = redactMeetingSpeakers(
			segments, rawSegments, summary, actionItems, chapters, transcriptMD, userNotesMD, enhancedMD,
		)
		keywords = extractKeywordsFromSegments(segments, 12)
	}

	if in.RedactPII {
		scrub := func(v string) string {
			out, _ := redactPIIText(v)
			return out
		}
		title = scrub(title)
		transcriptMD = scrub(transcriptMD)
		userNotesMD = scrub(userNotesMD)
		enhancedMD = scrub(enhancedMD)
		summary.Overview = scrub(summary.Overview)
		for i := range summary.KeyPoints {
			summary.KeyPoints[i] = scrub(summary.KeyPoints[i])
		}
		for i := range summary.Decisions {
			summary.Decisions[i] = scrub(summary.Decisions[i])
		}
		for i := range summary.Risks {
			summary.Risks[i] = scrub(summary.Risks[i])
		}
		for i := range segments {
			segments[i].Text = scrub(segments[i].Text)
			segments[i].BookmarkNote = scrub(segments[i].BookmarkNote)
		}
		for i := range rawSegments {
			rawSegments[i].Text = scrub(rawSegments[i].Text)
		}
		for i := range chapters {
			chapters[i].Title = scrub(chapters[i].Title)
			chapters[i].Summary = scrub(chapters[i].Summary)
		}
		for i := range actionItems {
			actionItems[i].Title = scrub(actionItems[i].Title)
		}
		keywords = extractKeywordsFromSegments(segments, 12)
	}

	speakerMatches := map[string]ASRPluginSpeakerMatch{}
	speakerCentroids := map[string][]float32{}
	if !stripVoiceprints {
		for k, v := range src.SpeakerMatches {
			speakerMatches[k] = v
		}
		for k, v := range src.SpeakerCentroids {
			cp := make([]float32, len(v))
			copy(cp, v)
			speakerCentroids[k] = cp
		}
	}

	// Reset meeting-specific provenance on cloned action items so they link to the new promoted meeting.
	for i := range actionItems {
		actionItems[i].MeetingID = ""
		actionItems[i].SourceURI = ""
	}

	now := p.now().UTC()
	promotedAt := now
	promoted := Meeting{
		OrgID:                 targetOrgID,
		SpaceID:               targetSpaceID,
		SpaceSlug:             targetSpaceSlug,
		Title:                 title,
		Source:                src.Source,
		Status:                src.Status,
		ProgressPct:           src.ProgressPct,
		StageMessage:          src.StageMessage,
		ErrorMessage:          src.ErrorMessage,
		ASRModel:              src.ASRModel,
		AudioFileID:           audioFileID,
		AudioFilename:         audioFilename,
		AudioMimeType:         audioMimeType,
		AudioSizeBytes:        audioSizeBytes,
		TranscriptMD:          transcriptMD,
		UserNotesMD:           userNotesMD,
		EnhancedMD:            enhancedMD,
		SummaryJSON:           normalizeSummaryData(summary),
		ActionItems:           actionItems,
		Segments:              segments,
		RawSegments:           rawSegments,
		SpeakerCentroids:      speakerCentroids,
		SpeakerMatches:        speakerMatches,
		Chapters:              chapters,
		Keywords:              keywords,
		TemplateKey:           firstNonEmpty(src.TemplateKey, TemplateGeneral),
		ConsentMode:           src.ConsentMode,
		ConsentAckAt:          src.ConsentAckAt,
		RetentionPolicy:       src.RetentionPolicy,
		PurgeRawAt:            src.PurgeRawAt,
		RawPurgedAt:           src.RawPurgedAt,
		DurationSec:           src.DurationSec,
		CreatedBy:             firstNonEmpty(principal.UserID, src.CreatedBy),
		PromotedFromMeetingID: src.ID,
		PromotedBy:            principal.UserID,
		PromotedAt:            &promotedAt,
		CreatedAt:             now,
		UpdatedAt:             now,
	}

	return p.store.CreateMeeting(ctx, promoted)
}

// redactMeetingSpeakers deterministically maps every distinct speaker identity into `Speaker 1..N`
// and scrubs original names from segments, raw segments, transcript markdown, notes, summaries, chapters, and action items.
func redactMeetingSpeakers(
	segments []TranscriptSegment,
	rawSegments []ASRPluginSegment,
	summary SummaryData,
	actionItems []ActionItem,
	chapters []Chapter,
	transcriptMD, userNotesMD, enhancedMD string,
) (
	[]TranscriptSegment,
	[]ASRPluginSegment,
	SummaryData,
	[]ActionItem,
	[]Chapter,
	string,
	string,
	string,
) {
	keyToIdx := make(map[string]int)
	aliasToLabel := make(map[string]string)
	nextIdx := 1

	assignSpeaker := func(names ...string) int {
		for _, n := range names {
			trimmed := strings.TrimSpace(n)
			if trimmed == "" {
				continue
			}
			low := strings.ToLower(trimmed)
			if idx, ok := keyToIdx[low]; ok {
				for _, m := range names {
					if mt := strings.TrimSpace(m); mt != "" {
						keyToIdx[strings.ToLower(mt)] = idx
						aliasToLabel[mt] = fmt.Sprintf("Speaker %d", idx)
					}
				}
				return idx
			}
		}
		hasAny := false
		for _, n := range names {
			if strings.TrimSpace(n) != "" {
				hasAny = true
				break
			}
		}
		if !hasAny {
			return 0
		}
		idx := nextIdx
		nextIdx++
		label := fmt.Sprintf("Speaker %d", idx)
		for _, n := range names {
			if nt := strings.TrimSpace(n); nt != "" {
				keyToIdx[strings.ToLower(nt)] = idx
				aliasToLabel[nt] = label
			}
		}
		return idx
	}

	for i := range segments {
		idx := assignSpeaker(segments[i].SpeakerName, segments[i].Speaker, segments[i].SpeakerID)
		if idx > 0 {
			label := fmt.Sprintf("Speaker %d", idx)
			segments[i].SpeakerID = fmt.Sprintf("speaker_%d", idx)
			segments[i].SpeakerName = label
			segments[i].Speaker = label
		}
	}
	for i := range rawSegments {
		idx := assignSpeaker(rawSegments[i].Speaker, rawSegments[i].SpeakerID)
		if idx > 0 {
			label := fmt.Sprintf("Speaker %d", idx)
			rawSegments[i].SpeakerID = fmt.Sprintf("speaker_%d", idx)
			rawSegments[i].Speaker = label
		}
	}
	redactedSummarySpeakers := make([]string, 0, len(summary.Speakers))
	seenSpk := make(map[string]bool)
	for _, spk := range summary.Speakers {
		idx := assignSpeaker(spk)
		if idx > 0 {
			label := fmt.Sprintf("Speaker %d", idx)
			if !seenSpk[label] {
				redactedSummarySpeakers = append(redactedSummarySpeakers, label)
				seenSpk[label] = true
			}
		}
	}
	if len(redactedSummarySpeakers) == 0 && nextIdx > 1 {
		for idx := 1; idx < nextIdx; idx++ {
			redactedSummarySpeakers = append(redactedSummarySpeakers, fmt.Sprintf("Speaker %d", idx))
		}
	}
	summary.Speakers = redactedSummarySpeakers

	for i := range actionItems {
		if strings.TrimSpace(actionItems[i].Owner) != "" {
			idx := assignSpeaker(actionItems[i].Owner)
			if idx > 0 {
				actionItems[i].Owner = fmt.Sprintf("Speaker %d", idx)
			}
		}
	}

	names := make([]string, 0, len(aliasToLabel))
	for orig := range aliasToLabel {
		if strings.HasPrefix(strings.ToLower(orig), "speaker ") {
			continue
		}
		names = append(names, orig)
	}
	sort.Slice(names, func(i, j int) bool {
		if len(names[i]) != len(names[j]) {
			return len(names[i]) > len(names[j])
		}
		return names[i] < names[j]
	})

	pairs := make([]string, 0, len(names)*2)
	for _, orig := range names {
		pairs = append(pairs, orig, aliasToLabel[orig])
	}
	var replacer *strings.Replacer
	if len(pairs) > 0 {
		replacer = strings.NewReplacer(pairs...)
	}
	scrub := func(text string) string {
		if replacer == nil || text == "" {
			return text
		}
		return replacer.Replace(text)
	}

	for i := range segments {
		segments[i].Text = scrub(segments[i].Text)
		segments[i].BookmarkNote = scrub(segments[i].BookmarkNote)
	}
	for i := range rawSegments {
		rawSegments[i].Text = scrub(rawSegments[i].Text)
	}
	if len(segments) > 0 {
		transcriptMD = renderSegmentsMarkdown(segments)
	} else {
		transcriptMD = scrub(transcriptMD)
	}
	userNotesMD = scrub(userNotesMD)
	enhancedMD = scrub(enhancedMD)
	summary.Overview = scrub(summary.Overview)
	for i := range summary.KeyPoints {
		summary.KeyPoints[i] = scrub(summary.KeyPoints[i])
	}
	for i := range summary.Decisions {
		summary.Decisions[i] = scrub(summary.Decisions[i])
	}
	for i := range summary.Risks {
		summary.Risks[i] = scrub(summary.Risks[i])
	}
	for i := range chapters {
		chapters[i].Title = scrub(chapters[i].Title)
		chapters[i].Summary = scrub(chapters[i].Summary)
	}
	for i := range actionItems {
		actionItems[i].Title = scrub(actionItems[i].Title)
	}

	return segments, rawSegments, summary, actionItems, chapters, transcriptMD, userNotesMD, enhancedMD
}

func cloneTranscriptSegments(in []TranscriptSegment) []TranscriptSegment {
	out := make([]TranscriptSegment, len(in))
	copy(out, in)
	return out
}

func cloneASRPluginSegments(in []ASRPluginSegment) []ASRPluginSegment {
	out := make([]ASRPluginSegment, len(in))
	copy(out, in)
	return out
}

func cloneSummaryData(in SummaryData) SummaryData {
	out := in
	out.KeyPoints = append([]string{}, in.KeyPoints...)
	out.Decisions = append([]string{}, in.Decisions...)
	out.Risks = append([]string{}, in.Risks...)
	out.Speakers = append([]string{}, in.Speakers...)
	return normalizeSummaryData(out)
}

func cloneActionItems(in []ActionItem) []ActionItem {
	out := make([]ActionItem, len(in))
	for i, item := range in {
		cp := item
		cp.PushedTargets = append([]ActionItemPushTarget{}, item.PushedTargets...)
		out[i] = cp
	}
	return out
}

func cloneChapters(in []Chapter) []Chapter {
	out := make([]Chapter, len(in))
	copy(out, in)
	return out
}

func cloneKeywords(in []Keyword) []Keyword {
	out := make([]Keyword, len(in))
	for i, kw := range in {
		cp := kw
		cp.SegmentIDs = append([]string{}, kw.SegmentIDs...)
		cp.TimestampsMS = append([]int64{}, kw.TimestampsMS...)
		out[i] = cp
	}
	return out
}
