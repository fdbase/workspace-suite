package meetings

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

const (
	EvolveDiffSourcePlugin          = "plugin"
	EvolveDiffSourceBuiltinFallback = "builtin_fallback"
)

// EvolveDiffInput configures extracting ASR correction candidates from a meeting's original
// `raw_segments_json` vs. revised transcript (manual edits) and queuing them into `asr_evolution_candidates`.
type EvolveDiffInput struct {
	RawText        string `json:"raw_text,omitempty"`
	EditedText     string `json:"edited_text,omitempty"`
	MinOccurrences int    `json:"min_occurrences,omitempty"`
}

// EvolveDiffResult summarizes candidates extracted and persisted into `asr_evolution_candidates`.
type EvolveDiffResult struct {
	MeetingID   string               `json:"meeting_id"`
	Source      string               `json:"source"` // plugin | builtin_fallback
	PluginSlug  string               `json:"plugin_slug,omitempty"`
	QueuedCount int                  `json:"queued_count"`
	Candidates  []EvolutionCandidate `json:"candidates"`
}

var (
	reSensitiveEmail  = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	reSensitiveSecret = regexp.MustCompile(`(?i)(?:sk-[a-z0-9]{12,}|gh[pousr]_[a-z0-9]{16,}|bearer\s+[a-z0-9._-]{12,}|api[_-]?key)`)
	reSensitivePath   = regexp.MustCompile(`(?:^|[\s])(?:/[A-Za-z0-9._-]+){2,}|[A-Za-z]:\\[^\s]+`)
	reSensitiveDigits = regexp.MustCompile(`\d{7,}`)
)

func isSensitiveDiffToken(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return true
	}
	if reSensitiveEmail.MatchString(trimmed) ||
		reSensitiveSecret.MatchString(trimmed) ||
		reSensitivePath.MatchString(trimmed) ||
		reSensitiveDigits.MatchString(trimmed) {
		return true
	}
	return false
}

// ExtractAndQueueEvolveDiff compares a meeting's original ASR raw segments against its revised
// transcript, preferring `ext/wire` v2 `asr.evolve_diff` when an ASRPluginClient is available
// and falling back to the pure-Go deterministic diff extractor when offline.
func (p *Plugin) ExtractAndQueueEvolveDiff(ctx context.Context, principal extsdk.Principal, meetingID string, in EvolveDiffInput) (*EvolveDiffResult, error) {
	mt, err := p.loadAuthorizedMeeting(ctx, principal, meetingID, accessWrite)
	if err != nil {
		return nil, err
	}

	rawText := strings.TrimSpace(in.RawText)
	if rawText == "" {
		rawText = joinRawSegmentsText(mt.RawSegments)
	}
	editedText := strings.TrimSpace(in.EditedText)
	if editedText == "" {
		editedText = joinTranscriptSegmentsText(mt.Segments)
		if editedText == "" {
			editedText = strings.TrimSpace(mt.TranscriptMD)
		}
	}

	if rawText == "" || editedText == "" || rawText == editedText {
		return &EvolveDiffResult{
			MeetingID:   mt.ID,
			Source:      EvolveDiffSourceBuiltinFallback,
			QueuedCount: 0,
			Candidates:  []EvolutionCandidate{},
		}, nil
	}

	minOcc := in.MinOccurrences
	if minOcc <= 0 {
		minOcc = 1
	}

	source := EvolveDiffSourceBuiltinFallback
	pluginSlug := ""
	var diffItems []ASRPluginDiffCandidate

	if p.asrPlugin != nil {
		if slug, ok := p.asrPlugin.Available(ctx); ok {
			if plugRes, pErr := p.asrPlugin.EvolveDiff(ctx, ASRPluginEvolveDiffRequest{
				RawText:    rawText,
				EditedText: editedText,
			}); pErr == nil && plugRes != nil {
				source = EvolveDiffSourcePlugin
				pluginSlug = slug
				diffItems = plugRes.DiffCandidates
			}
		}
	}
	if source == EvolveDiffSourceBuiltinFallback {
		diffItems = ExtractDeterministicDiffCandidates(rawText, editedText)
	}

	filtered := make([]ASRPluginDiffCandidate, 0, len(diffItems))
	for _, dc := range diffItems {
		w := strings.TrimSpace(dc.Wrong)
		r := strings.TrimSpace(dc.Right)
		if w == "" || r == "" || w == r {
			continue
		}
		if len([]rune(w)) > 40 || len([]rune(r)) > 40 {
			continue
		}
		if isSensitiveDiffToken(w) || isSensitiveDiffToken(r) {
			continue
		}
		occ := dc.Occurrences
		if occ <= 0 {
			occ = 1
		}
		if occ < minOcc {
			continue
		}
		filtered = append(filtered, ASRPluginDiffCandidate{
			Wrong:       w,
			Right:       r,
			Occurrences: occ,
			PinyinMatch: dc.PinyinMatch,
			PinyinNear:  dc.PinyinNear,
		})
	}

	persisted := make([]EvolutionCandidate, 0, len(filtered))
	now := p.now().UTC()
	for _, item := range filtered {
		cand, uErr := p.store.UpsertEvolutionCandidate(ctx, mt.OrgID, mt.SpaceID, mt.SpaceSlug, mt.ID, item, now)
		if uErr != nil {
			return nil, uErr
		}
		persisted = append(persisted, *cand)
	}

	return &EvolveDiffResult{
		MeetingID:   mt.ID,
		Source:      source,
		PluginSlug:  pluginSlug,
		QueuedCount: len(persisted),
		Candidates:  persisted,
	}, nil
}

func joinRawSegmentsText(segs []ASRPluginSegment) string {
	lines := make([]string, 0, len(segs))
	for _, seg := range segs {
		if t := strings.TrimSpace(seg.Text); t != "" {
			lines = append(lines, t)
		}
	}
	return strings.Join(lines, "\n")
}

func joinTranscriptSegmentsText(segs []TranscriptSegment) string {
	lines := make([]string, 0, len(segs))
	for _, seg := range segs {
		if t := strings.TrimSpace(seg.Text); t != "" {
			lines = append(lines, t)
		}
	}
	return strings.Join(lines, "\n")
}

// ExtractDeterministicDiffCandidates is the pure-Go zero-GPU fallback diff extractor used
// when `ext-local-asr` is not connected. It aligns lines/sentences, extracts minimal wrong->right
// substitution spans across CJK & Latin tokens, expands single-Han substitutions by 1 adjacent
// context character to prevent over-broad global rules, filters sensitive patterns, and aggregates counts.
func ExtractDeterministicDiffCandidates(rawText, editedText string) []ASRPluginDiffCandidate {
	rawLines := splitNormalizedLines(rawText)
	editLines := splitNormalizedLines(editedText)
	if len(rawLines) == 0 || len(editLines) == 0 {
		return []ASRPluginDiffCandidate{}
	}

	type pairKey struct {
		wrong string
		right string
	}
	counts := make(map[pairKey]int)

	pairCount := len(rawLines)
	if len(editLines) < pairCount {
		pairCount = len(editLines)
	}
	for i := 0; i < pairCount; i++ {
		if rawLines[i] == editLines[i] {
			continue
		}
		for _, p := range extractLineDiffPairs(rawLines[i], editLines[i]) {
			w := strings.TrimSpace(p.Wrong)
			r := strings.TrimSpace(p.Right)
			if w == "" || r == "" || w == r {
				continue
			}
			if isSensitiveDiffToken(w) || isSensitiveDiffToken(r) {
				continue
			}
			counts[pairKey{wrong: w, right: r}]++
		}
	}

	out := make([]ASRPluginDiffCandidate, 0, len(counts))
	for k, cnt := range counts {
		out = append(out, ASRPluginDiffCandidate{
			Wrong:       k.wrong,
			Right:       k.right,
			Occurrences: cnt,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Occurrences != out[j].Occurrences {
			return out[i].Occurrences > out[j].Occurrences
		}
		if out[i].Wrong != out[j].Wrong {
			return out[i].Wrong < out[j].Wrong
		}
		return out[i].Right < out[j].Right
	})
	return out
}

func splitNormalizedLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	raw := strings.Split(s, "\n")
	out := make([]string, 0, len(raw))
	for _, line := range raw {
		t := strings.TrimSpace(line)
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}

type diffUnit struct {
	text  string
	isHan bool
	isSep bool
}

func tokenizeForDiff(s string) []diffUnit {
	var units []diffUnit
	var latin strings.Builder
	flushLatin := func() {
		if latin.Len() > 0 {
			units = append(units, diffUnit{text: latin.String()})
			latin.Reset()
		}
	}
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Han, r):
			flushLatin()
			units = append(units, diffUnit{text: string(r), isHan: true})
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-':
			latin.WriteRune(r)
		default:
			flushLatin()
			units = append(units, diffUnit{text: string(r), isSep: true})
		}
	}
	flushLatin()
	return units
}

func maskSensitiveSpansForDiff(line string) string {
	out := reSensitiveEmail.ReplaceAllString(line, " ")
	out = reSensitiveSecret.ReplaceAllString(out, " ")
	out = reSensitivePath.ReplaceAllString(out, " ")
	out = reSensitiveDigits.ReplaceAllString(out, " ")
	return out
}

func extractLineDiffPairs(rawLine, editedLine string) []ASRPluginDiffCandidate {
	a := tokenizeForDiff(maskSensitiveSpansForDiff(rawLine))
	b := tokenizeForDiff(maskSensitiveSpansForDiff(editedLine))
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	if len(a) > 200 || len(b) > 200 {
		return extractSingleSpanFallback(rawLine, editedLine)
	}

	m, n := len(a), len(b)
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if a[i].text == b[j].text {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}

	var pairs []ASRPluginDiffCandidate
	i, j := 0, 0
	for i < m || j < n {
		if i < m && j < n && a[i].text == b[j].text {
			i++
			j++
			continue
		}
		i0, j0 := i, j
		for i < m || j < n {
			if i < m && j < n && a[i].text == b[j].text {
				break
			}
			if i < m && (j == n || dp[i+1][j] >= dp[i][j+1]) {
				i++
			} else {
				j++
			}
		}
		if i > i0 && j > j0 && (i-i0) <= 12 && (j-j0) <= 12 {
			wStart, wEnd := i0, i
			rStart, rEnd := j0, j

			if isSingleHanSpan(a[wStart:wEnd]) && isSingleHanSpan(b[rStart:rEnd]) {
				if wStart > 0 && rStart > 0 && a[wStart-1].isHan && a[wStart-1].text == b[rStart-1].text {
					wStart--
					rStart--
				}
				if wEnd < m && rEnd < n && a[wEnd].isHan && a[wEnd].text == b[rEnd].text {
					wEnd++
					rEnd++
				}
			}

			wrongStr := strings.TrimSpace(joinDiffUnits(a[wStart:wEnd]))
			rightStr := strings.TrimSpace(joinDiffUnits(b[rStart:rEnd]))
			if wrongStr != "" && rightStr != "" && wrongStr != rightStr && !allSeparators(a[wStart:wEnd]) && !allSeparators(b[rStart:rEnd]) {
				pairs = append(pairs, ASRPluginDiffCandidate{
					Wrong:       wrongStr,
					Right:       rightStr,
					Occurrences: 1,
				})
			}
		}
	}
	return pairs
}

func extractSingleSpanFallback(rawLine, editedLine string) []ASRPluginDiffCandidate {
	ra := []rune(rawLine)
	rb := []rune(editedLine)
	prefix := 0
	for prefix < len(ra) && prefix < len(rb) && ra[prefix] == rb[prefix] {
		prefix++
	}
	sa, sb := len(ra), len(rb)
	for sa > prefix && sb > prefix && ra[sa-1] == rb[sb-1] {
		sa--
		sb--
	}
	if sa <= prefix || sb <= prefix || sa-prefix > 24 || sb-prefix > 24 {
		return nil
	}
	w := strings.TrimSpace(string(ra[prefix:sa]))
	r := strings.TrimSpace(string(rb[prefix:sb]))
	if w == "" || r == "" || w == r {
		return nil
	}
	return []ASRPluginDiffCandidate{{Wrong: w, Right: r, Occurrences: 1}}
}

func isSingleHanSpan(units []diffUnit) bool {
	return len(units) == 1 && units[0].isHan
}

func allSeparators(units []diffUnit) bool {
	for _, u := range units {
		if !u.isSep {
			return false
		}
	}
	return true
}

func joinDiffUnits(units []diffUnit) string {
	var sb strings.Builder
	for _, u := range units {
		sb.WriteString(u.text)
	}
	return sb.String()
}
