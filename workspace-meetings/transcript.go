package meetings

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	reAnchorComment = regexp.MustCompile(`<!--\s*anchor:\s*t=([0-9]{1,2}:[0-9]{2}(?::[0-9]{2})?(?:[.,][0-9]{1,3})?|\d+)\s*-->`)
	reBracketTime   = regexp.MustCompile(`^\*{0,2}\[([0-9]{1,2}:[0-9]{2}(?::[0-9]{2})?(?:[.,][0-9]{1,3})?)\]\s*([^:\n*]{0,40}?)\*{0,2}\s*[:：]\s*(.+)$`)
	reBracketOnly   = regexp.MustCompile(`^\*{0,2}\[([0-9]{1,2}:[0-9]{2}(?::[0-9]{2})?(?:[.,][0-9]{1,3})?)\]\*{0,2}\s+(.+)$`)
	reVTTVoiceTag   = regexp.MustCompile(`(?i)<v(?:\.[^>\s]+)?\s+([^>]+)>(.*?)(?:</v>|$)`)
	reHTMLTag       = regexp.MustCompile(`<[^>]+>`)
	reJSONFence     = regexp.MustCompile("(?s)```json\\s*(\\{.*?\\}|\\[.*?\\])\\s*```")
	reSpeakerPrefix = regexp.MustCompile(`^([\p{L}\p{N}_ .-]{1,36}?)\s*[:：]\s+(.+)$`)
	reBracketSpk    = regexp.MustCompile(`^\[([\p{L}\p{N}_ .-]{1,36})\]\s*(.+)$`)
	reLatinWord     = regexp.MustCompile(`[A-Za-z][A-Za-z0-9_-]{2,28}`)
	reCJKPhrase     = regexp.MustCompile(`[\p{Han}]{2,6}`)
)

var keywordStopwords = map[string]struct{}{
	"the": {}, "and": {}, "for": {}, "that": {}, "this": {}, "with": {}, "from": {}, "will": {},
	"have": {}, "are": {}, "was": {}, "were": {}, "been": {}, "you": {}, "your": {}, "our": {},
	"can": {}, "not": {}, "but": {}, "all": {}, "about": {}, "into": {}, "more": {}, "also": {},
	"action": {}, "item": {}, "todo": {}, "please": {}, "confirmed": {}, "today": {}, "friday": {},
	"monday": {}, "speaker": {},
	"我们": {}, "你们": {}, "他们": {}, "这个": {}, "那个": {}, "可以": {}, "需要": {}, "进行": {},
	"一下": {}, "一个": {}, "已经": {}, "目前": {}, "大家": {}, "问题": {}, "然后": {}, "因为": {},
	"所以": {}, "但是": {}, "如果": {}, "没有": {}, "就是": {}, "还是": {}, "非常": {}, "比较": {},
}

// FormatTimestamp formats a non-negative number of seconds as HH:MM:SS.
func FormatTimestamp(sec int) string {
	if sec < 0 {
		sec = 0
	}
	h := sec / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	return fmt.Sprintf("%02d:%02d:%02d", h, m, s)
}

// ParseTimestampMS parses HH:MM:SS(.mmm|,mmm), MM:SS(.mmm|,mmm), or plain seconds(.mmm) into milliseconds.
func ParseTimestampMS(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}

	var fracMS int64
	if idx := strings.IndexAny(s, ",."); idx >= 0 {
		frac := strings.TrimSpace(s[idx+1:])
		s = s[:idx]
		if frac != "" {
			if len(frac) > 3 {
				frac = frac[:3]
			}
			for len(frac) < 3 {
				frac += "0"
			}
			v, err := strconv.ParseInt(frac, 10, 64)
			if err != nil || v < 0 {
				return 0, false
			}
			fracMS = v
		}
	}

	if !strings.Contains(s, ":") {
		v, err := strconv.ParseInt(s, 10, 64)
		if err != nil || v < 0 {
			return 0, false
		}
		return v*1000 + fracMS, true
	}

	parts := strings.Split(s, ":")
	if len(parts) == 2 {
		m, err1 := strconv.ParseInt(parts[0], 10, 64)
		sec, err2 := strconv.ParseInt(parts[1], 10, 64)
		if err1 != nil || err2 != nil || m < 0 || sec < 0 || sec >= 60 {
			return 0, false
		}
		return (m*60+sec)*1000 + fracMS, true
	}
	if len(parts) == 3 {
		h, err1 := strconv.ParseInt(parts[0], 10, 64)
		m, err2 := strconv.ParseInt(parts[1], 10, 64)
		sec, err3 := strconv.ParseInt(parts[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || h < 0 || m < 0 || m >= 60 || sec < 0 || sec >= 60 {
			return 0, false
		}
		return (h*3600+m*60+sec)*1000 + fracMS, true
	}
	return 0, false
}

// ParseAnchorTimeMS parses a URI anchor `t=<value>` where value may be integer milliseconds or HH:MM:SS.
func ParseAnchorTimeMS(raw string) (int64, bool) {
	s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "t="))
	if s == "" {
		return 0, false
	}
	if !strings.Contains(s, ":") && !strings.ContainsAny(s, ".,") {
		v, err := strconv.ParseInt(s, 10, 64)
		if err != nil || v < 0 {
			return 0, false
		}
		return v, true
	}
	return ParseTimestampMS(s)
}

// ComputePurgeRawAt calculates the raw audio/transcript purge deadline for a retention policy.
func ComputePurgeRawAt(policy string, base time.Time) *time.Time {
	b := base.UTC()
	switch policy {
	case RetentionBurn24h:
		t := b.Add(24 * time.Hour)
		return &t
	case RetentionBurn7d:
		t := b.Add(7 * 24 * time.Hour)
		return &t
	default:
		return nil
	}
}

// ValidatePersonalIsolation enforces personal space isolation for wearable/companion audio_ingest.
func ValidatePersonalIsolation(source, spaceSlug string, isPersonalDevice, allowSharedSpace bool) error {
	if source != SourceAudioIngest || !isPersonalDevice {
		return nil
	}
	slug := strings.ToLower(strings.TrimSpace(spaceSlug))
	if strings.HasPrefix(slug, "personal-") || allowSharedSpace {
		return nil
	}
	return fmt.Errorf("%w: target space %q is not a personal-* space", ErrPersonalIsolationRequired, spaceSlug)
}

// ParseSRT normalizes SubRip (.srt) subtitles into canonical Markdown and millisecond segments.
func ParseSRT(raw string) (*ParsedTranscript, error) {
	cleaned := normalizeLineEndings(raw)
	if strings.TrimSpace(cleaned) == "" {
		return nil, fmt.Errorf("%w: srt transcript is empty", ErrInvalidInput)
	}
	blocks := splitBlankLineBlocks(cleaned)
	segments := make([]TranscriptSegment, 0, len(blocks))
	for _, block := range blocks {
		lines := nonEmptyTrimmedLines(block)
		if len(lines) == 0 {
			continue
		}
		timeIdx := -1
		for i, line := range lines {
			if strings.Contains(line, "-->") {
				timeIdx = i
				break
			}
		}
		if timeIdx < 0 || timeIdx+1 >= len(lines) {
			continue
		}
		startMS, endMS, ok := parseCueRangeMS(lines[timeIdx])
		if !ok {
			continue
		}
		body := strings.Join(lines[timeIdx+1:], " ")
		speaker, text := extractSpeakerAndText(body)
		if text == "" {
			continue
		}
		startSec := int(startMS / 1000)
		endSec := int(math.Round(float64(endMS) / 1000.0))
		segments = append(segments, TranscriptSegment{
			StartMS:     startMS,
			EndMS:       endMS,
			StartSec:    startSec,
			EndSec:      endSec,
			Timestamp:   FormatTimestamp(startSec),
			Speaker:     speaker,
			SpeakerName: speaker,
			Text:        text,
		})
	}
	if len(segments) == 0 {
		return nil, fmt.Errorf("%w: no valid SRT cues found", ErrInvalidInput)
	}
	return buildParsedTranscript(FormatSRT, segments), nil
}

// ParseVTT normalizes WebVTT (.vtt) captions into canonical Markdown and millisecond segments.
func ParseVTT(raw string) (*ParsedTranscript, error) {
	cleaned := normalizeLineEndings(raw)
	if strings.TrimSpace(cleaned) == "" {
		return nil, fmt.Errorf("%w: vtt transcript is empty", ErrInvalidInput)
	}
	blocks := splitBlankLineBlocks(cleaned)
	segments := make([]TranscriptSegment, 0, len(blocks))
	for _, block := range blocks {
		lines := nonEmptyTrimmedLines(block)
		if len(lines) == 0 {
			continue
		}
		firstUpper := strings.ToUpper(lines[0])
		if strings.HasPrefix(firstUpper, "WEBVTT") ||
			strings.HasPrefix(firstUpper, "NOTE") ||
			strings.HasPrefix(firstUpper, "STYLE") ||
			strings.HasPrefix(firstUpper, "REGION") {
			continue
		}
		timeIdx := -1
		for i, line := range lines {
			if strings.Contains(line, "-->") {
				timeIdx = i
				break
			}
		}
		if timeIdx < 0 || timeIdx+1 >= len(lines) {
			continue
		}
		startMS, endMS, ok := parseCueRangeMS(lines[timeIdx])
		if !ok {
			continue
		}
		body := strings.Join(lines[timeIdx+1:], " ")
		speaker, text := extractSpeakerAndText(body)
		if text == "" {
			continue
		}
		startSec := int(startMS / 1000)
		endSec := int(math.Round(float64(endMS) / 1000.0))
		segments = append(segments, TranscriptSegment{
			StartMS:     startMS,
			EndMS:       endMS,
			StartSec:    startSec,
			EndSec:      endSec,
			Timestamp:   FormatTimestamp(startSec),
			Speaker:     speaker,
			SpeakerName: speaker,
			Text:        text,
		})
	}
	if len(segments) == 0 {
		return nil, fmt.Errorf("%w: no valid WebVTT cues found", ErrInvalidInput)
	}
	return buildParsedTranscript(FormatVTT, segments), nil
}

type rawStructuredPayload struct {
	Title       string             `json:"title"`
	DurationSec int                `json:"duration_sec"`
	DurationMS  int64              `json:"duration_ms"`
	Markdown    string             `json:"markdown"`
	Segments    []rawStructuredSeg `json:"segments"`
	Bookmarks   []rawStructuredBmk `json:"bookmarks"`
	Utterances  []rawStructuredSeg `json:"utterances"`
	Transcript  []rawStructuredSeg `json:"transcript"`
	Anchors     []rawStructuredBmk `json:"anchors"`
}

type rawStructuredSeg struct {
	ID           string `json:"id"`
	StartMS      *int64 `json:"start_ms"`
	EndMS        *int64 `json:"end_ms"`
	StartSec     *int   `json:"start_sec"`
	EndSec       *int   `json:"end_sec"`
	Start        any    `json:"start"`
	End          any    `json:"end"`
	Timestamp    string `json:"timestamp"`
	Time         string `json:"time"`
	T            string `json:"t"`
	SpeakerID    string `json:"speaker_id"`
	Speaker      string `json:"speaker"`
	SpeakerName  string `json:"speaker_name"`
	Role         string `json:"role"`
	Text         string `json:"text"`
	Content      string `json:"content"`
	Edited       bool   `json:"edited"`
	Bookmarked   bool   `json:"bookmarked"`
	Bookmark     bool   `json:"bookmark"`
	BookmarkNote string `json:"bookmark_note"`
	Note         string `json:"note"`
}

type rawStructuredBmk struct {
	StartMS   *int64 `json:"start_ms"`
	StartSec  *int   `json:"start_sec"`
	Timestamp string `json:"timestamp"`
	Time      string `json:"time"`
	T         string `json:"t"`
	Note      string `json:"note"`
	Label     string `json:"label"`
	Text      string `json:"text"`
}

// ParseTranscript dispatches transcript normalization by explicit format or auto-detection.
func ParseTranscript(raw, format string) (*ParsedTranscript, error) {
	trimmed := strings.TrimSpace(normalizeLineEndings(raw))
	if trimmed == "" {
		return &ParsedTranscript{
			Format:    FormatPlain,
			Markdown:  "",
			Segments:  []TranscriptSegment{},
			Speakers:  []string{},
			Bookmarks: []TranscriptSegment{},
		}, nil
	}

	switch strings.ToLower(strings.TrimSpace(format)) {
	case FormatSRT:
		return ParseSRT(trimmed)
	case FormatVTT:
		return ParseVTT(trimmed)
	case FormatJSON:
		return parseStructuredTranscript(trimmed, true)
	case FormatMarkdown:
		return parseStructuredTranscript(trimmed, false)
	case FormatPlain:
		if mdSegs := parseMarkdownTranscriptSegments(trimmed); len(mdSegs) > 0 {
			return buildParsedTranscript(FormatPlain, mdSegs), nil
		}
		lines := nonEmptyTrimmedLines(trimmed)
		segs := make([]TranscriptSegment, 0, len(lines))
		for _, l := range lines {
			spk, txt := extractSpeakerAndText(l)
			if txt == "" {
				continue
			}
			segs = append(segs, TranscriptSegment{
				StartMS:     0,
				StartSec:    0,
				Timestamp:   FormatTimestamp(0),
				Speaker:     spk,
				SpeakerName: spk,
				Text:        txt,
			})
		}
		return buildParsedTranscript(FormatPlain, segs), nil
	case "", FormatAuto:
		if strings.HasPrefix(strings.ToUpper(trimmed), "WEBVTT") {
			return ParseVTT(trimmed)
		}
		if strings.Contains(trimmed, "-->") {
			if p, err := ParseSRT(trimmed); err == nil {
				return p, nil
			}
			if p, err := ParseVTT(trimmed); err == nil {
				return p, nil
			}
		}
		return parseStructuredTranscript(trimmed, false)
	default:
		return nil, fmt.Errorf("%w: unsupported transcript format %q", ErrInvalidInput, format)
	}
}

func parseStructuredTranscript(raw string, strictJSON bool) (*ParsedTranscript, error) {
	cleaned := normalizeLineEndings(raw)
	trimmed := strings.TrimSpace(cleaned)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: structured transcript is empty", ErrInvalidInput)
	}

	var segments []TranscriptSegment
	var bookmarks []rawStructuredBmk
	var declaredDurationMS int64
	var format string

	parsedAsJSON := false
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		segs, bmks, durMS, extraMD, err := decodeStructuredJSON([]byte(trimmed))
		if err != nil {
			if strictJSON {
				return nil, fmt.Errorf("%w: invalid structured JSON transcript: %v", ErrInvalidInput, err)
			}
		} else {
			segments = append(segments, segs...)
			bookmarks = append(bookmarks, bmks...)
			declaredDurationMS = durMS
			if len(segments) == 0 && strings.TrimSpace(extraMD) != "" {
				segments = append(segments, parseMarkdownTranscriptSegments(extraMD)...)
			}
			format = FormatJSON
			parsedAsJSON = true
		}
	}
	if !parsedAsJSON {
		format = FormatMarkdown
		mdWithoutJSON := cleaned
		if matches := reJSONFence.FindAllStringSubmatch(cleaned, -1); len(matches) > 0 {
			for _, m := range matches {
				if len(m) >= 2 {
					segs, bmks, durMS, _, err := decodeStructuredJSON([]byte(m[1]))
					if err == nil {
						segments = append(segments, segs...)
						bookmarks = append(bookmarks, bmks...)
						if durMS > declaredDurationMS {
							declaredDurationMS = durMS
						}
					}
				}
			}
			mdWithoutJSON = reJSONFence.ReplaceAllString(cleaned, "")
		}
		mdSegs := parseMarkdownTranscriptSegments(mdWithoutJSON)
		if len(segments) == 0 {
			segments = mdSegs
		} else if len(mdSegs) > 0 {
			seen := make(map[string]struct{}, len(segments))
			for _, s := range segments {
				seen[s.Timestamp+"|"+strings.TrimSpace(s.Text)] = struct{}{}
			}
			for _, ms := range mdSegs {
				key := ms.Timestamp + "|" + strings.TrimSpace(ms.Text)
				if _, exists := seen[key]; !exists {
					segments = append(segments, ms)
					seen[key] = struct{}{}
				}
			}
		}
	}

	for _, b := range bookmarks {
		ms := resolveBookmarkMS(b)
		sec := int(ms / 1000)
		note := firstNonEmpty(b.Note, b.Label, b.Text)
		if note == "" {
			note = "Bookmark"
		}
		matched := false
		for i := range segments {
			diff := segments[i].StartMS - ms
			if diff < 0 {
				diff = -diff
			}
			if diff <= 3000 {
				segments[i].Bookmarked = true
				if segments[i].BookmarkNote == "" {
					segments[i].BookmarkNote = note
				}
				matched = true
				break
			}
		}
		if !matched {
			segments = append(segments, TranscriptSegment{
				StartMS:      ms,
				EndMS:        ms,
				StartSec:     sec,
				EndSec:       sec,
				Timestamp:    FormatTimestamp(sec),
				Text:         note,
				Bookmarked:   true,
				BookmarkNote: note,
			})
		}
	}

	if len(segments) == 0 {
		for _, line := range nonEmptyTrimmedLines(cleaned) {
			speaker, text := extractSpeakerAndText(line)
			if text == "" {
				continue
			}
			segments = append(segments, TranscriptSegment{
				StartMS:     0,
				EndMS:       0,
				StartSec:    0,
				Timestamp:   FormatTimestamp(0),
				Speaker:     speaker,
				SpeakerName: speaker,
				Text:        text,
			})
		}
		format = FormatPlain
	}

	if len(segments) == 0 {
		return nil, fmt.Errorf("%w: transcript contained no parseable content", ErrInvalidInput)
	}

	sort.SliceStable(segments, func(i, j int) bool {
		return segments[i].StartMS < segments[j].StartMS
	})

	parsed := buildParsedTranscript(format, segments)
	if declaredDurationMS > parsed.DurationMS {
		parsed.DurationMS = declaredDurationMS
		parsed.DurationSec = int(math.Round(float64(declaredDurationMS) / 1000.0))
	}
	return parsed, nil
}

func decodeStructuredJSON(raw []byte) ([]TranscriptSegment, []rawStructuredBmk, int64, string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "[") {
		var arr []rawStructuredSeg
		if err := json.Unmarshal([]byte(trimmed), &arr); err != nil {
			return nil, nil, 0, "", err
		}
		return convertRawSegments(arr), nil, 0, "", nil
	}
	var payload rawStructuredPayload
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		return nil, nil, 0, "", err
	}
	rawSegs := make([]rawStructuredSeg, 0, len(payload.Segments)+len(payload.Utterances)+len(payload.Transcript))
	rawSegs = append(rawSegs, payload.Segments...)
	rawSegs = append(rawSegs, payload.Utterances...)
	rawSegs = append(rawSegs, payload.Transcript...)
	bmks := make([]rawStructuredBmk, 0, len(payload.Bookmarks)+len(payload.Anchors))
	bmks = append(bmks, payload.Bookmarks...)
	bmks = append(bmks, payload.Anchors...)
	durMS := payload.DurationMS
	if durMS <= 0 && payload.DurationSec > 0 {
		durMS = int64(payload.DurationSec) * 1000
	}
	return convertRawSegments(rawSegs), bmks, durMS, payload.Markdown, nil
}

func convertRawSegments(rawSegs []rawStructuredSeg) []TranscriptSegment {
	out := make([]TranscriptSegment, 0, len(rawSegs))
	for _, rs := range rawSegs {
		text := strings.TrimSpace(firstNonEmpty(rs.Text, rs.Content))
		if text == "" {
			continue
		}
		startMS := resolveSegmentTimeMS(rs.StartMS, rs.StartSec, rs.Start, rs.Timestamp, rs.Time, rs.T)
		endMS := resolveSegmentEndMS(rs.EndMS, rs.EndSec, rs.End, startMS)
		startSec := int(startMS / 1000)
		endSec := int(math.Round(float64(endMS) / 1000.0))

		speaker := strings.TrimSpace(firstNonEmpty(rs.SpeakerName, rs.Speaker, rs.Role))
		if speaker == "" {
			spk, stripped := extractSpeakerAndText(text)
			if spk != "" {
				speaker = spk
				text = stripped
			}
		}
		note := strings.TrimSpace(firstNonEmpty(rs.BookmarkNote, rs.Note))
		bookmarked := rs.Bookmarked || rs.Bookmark || note != ""
		out = append(out, TranscriptSegment{
			ID:           strings.TrimSpace(rs.ID),
			SpeakerID:    strings.TrimSpace(rs.SpeakerID),
			SpeakerName:  speaker,
			Speaker:      speaker,
			StartMS:      startMS,
			EndMS:        endMS,
			StartSec:     startSec,
			EndSec:       endSec,
			Timestamp:    FormatTimestamp(startSec),
			Text:         text,
			Edited:       rs.Edited,
			Bookmarked:   bookmarked,
			BookmarkNote: note,
		})
	}
	return out
}

func resolveSegmentTimeMS(msPtr *int64, secPtr *int, anyVal any, fallbacks ...string) int64 {
	if msPtr != nil && *msPtr >= 0 {
		return *msPtr
	}
	if secPtr != nil && *secPtr >= 0 {
		return int64(*secPtr) * 1000
	}
	switch v := anyVal.(type) {
	case float64:
		if v >= 0 {
			return int64(math.Round(v * 1000.0))
		}
	case string:
		if ms, ok := ParseTimestampMS(v); ok {
			return ms
		}
	}
	for _, f := range fallbacks {
		if ms, ok := ParseTimestampMS(f); ok {
			return ms
		}
	}
	return 0
}

func resolveSegmentEndMS(msPtr *int64, endPtr *int, anyVal any, startMS int64) int64 {
	if msPtr != nil && *msPtr >= startMS {
		return *msPtr
	}
	if endPtr != nil && int64(*endPtr)*1000 >= startMS {
		return int64(*endPtr) * 1000
	}
	switch v := anyVal.(type) {
	case float64:
		cand := int64(math.Round(v * 1000.0))
		if cand >= startMS {
			return cand
		}
	case string:
		if ms, ok := ParseTimestampMS(v); ok && ms >= startMS {
			return ms
		}
	}
	return startMS
}

func resolveBookmarkMS(b rawStructuredBmk) int64 {
	if b.StartMS != nil && *b.StartMS >= 0 {
		return *b.StartMS
	}
	if b.StartSec != nil && *b.StartSec >= 0 {
		return int64(*b.StartSec) * 1000
	}
	for _, f := range []string{b.Timestamp, b.Time, b.T} {
		if ms, ok := ParseTimestampMS(f); ok {
			return ms
		}
	}
	return 0
}

func parseMarkdownTranscriptSegments(md string) []TranscriptSegment {
	lines := strings.Split(normalizeLineEndings(md), "\n")
	segments := make([]TranscriptSegment, 0, len(lines))
	var pendingMS int64 = -1
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if m := reAnchorComment.FindStringSubmatch(line); len(m) == 2 {
			if ms, ok := ParseAnchorTimeMS(m[1]); ok {
				pendingMS = ms
			}
			continue
		}
		bookmarked := strings.Contains(line, "🔖") || strings.Contains(line, "记一下") || strings.Contains(strings.ToLower(line), "[bookmark]")
		cleanLine := strings.TrimSpace(strings.TrimPrefix(line, "- "))
		cleanLine = strings.TrimSpace(strings.TrimPrefix(cleanLine, "* "))

		if m := reBracketTime.FindStringSubmatch(cleanLine); len(m) == 4 {
			ms, _ := ParseTimestampMS(m[1])
			sec := int(ms / 1000)
			spk := strings.TrimSpace(strings.Trim(m[2], "* "))
			txt := strings.TrimSpace(m[3])
			segments = append(segments, TranscriptSegment{
				StartMS:     ms,
				EndMS:       ms,
				StartSec:    sec,
				EndSec:      sec,
				Timestamp:   FormatTimestamp(sec),
				Speaker:     spk,
				SpeakerName: spk,
				Text:        txt,
				Bookmarked:  bookmarked,
			})
			pendingMS = -1
			continue
		}
		if m := reBracketOnly.FindStringSubmatch(cleanLine); len(m) == 3 {
			ms, _ := ParseTimestampMS(m[1])
			sec := int(ms / 1000)
			spk, txt := extractSpeakerAndText(m[2])
			segments = append(segments, TranscriptSegment{
				StartMS:     ms,
				EndMS:       ms,
				StartSec:    sec,
				EndSec:      sec,
				Timestamp:   FormatTimestamp(sec),
				Speaker:     spk,
				SpeakerName: spk,
				Text:        txt,
				Bookmarked:  bookmarked,
			})
			pendingMS = -1
			continue
		}
		if pendingMS >= 0 {
			spk, txt := extractSpeakerAndText(cleanLine)
			if txt != "" {
				sec := int(pendingMS / 1000)
				segments = append(segments, TranscriptSegment{
					StartMS:     pendingMS,
					EndMS:       pendingMS,
					StartSec:    sec,
					EndSec:      sec,
					Timestamp:   FormatTimestamp(sec),
					Speaker:     spk,
					SpeakerName: spk,
					Text:        txt,
					Bookmarked:  bookmarked,
				})
			}
			pendingMS = -1
		}
	}
	return segments
}

func buildParsedTranscript(format string, segments []TranscriptSegment) *ParsedTranscript {
	segments = normalizeSegments(segments)
	speakers := make([]string, 0)
	seenSpk := make(map[string]struct{})
	bookmarks := make([]TranscriptSegment, 0)
	var durationMS int64

	for _, seg := range segments {
		if seg.EndMS > durationMS {
			durationMS = seg.EndMS
		}
		if seg.StartMS > durationMS {
			durationMS = seg.StartMS
		}
		spk := firstNonEmpty(seg.SpeakerName, seg.Speaker)
		if spk != "" {
			if _, ok := seenSpk[spk]; !ok {
				seenSpk[spk] = struct{}{}
				speakers = append(speakers, spk)
			}
		}
		if seg.Bookmarked {
			bookmarks = append(bookmarks, seg)
		}
	}

	return &ParsedTranscript{
		Format:      format,
		Markdown:    renderSegmentsMarkdown(segments),
		Segments:    segments,
		DurationMS:  durationMS,
		DurationSec: int(math.Round(float64(durationMS) / 1000.0)),
		Speakers:    speakers,
		Bookmarks:   bookmarks,
	}
}

func normalizeSegments(segments []TranscriptSegment) []TranscriptSegment {
	if len(segments) == 0 {
		return []TranscriptSegment{}
	}
	out := make([]TranscriptSegment, 0, len(segments))
	speakerIDs := make(map[string]string)
	nextSpk := 1
	for i, seg := range segments {
		seg.Text = strings.TrimSpace(seg.Text)
		if seg.Text == "" {
			continue
		}
		if seg.StartMS < 0 {
			seg.StartMS = 0
		}
		if seg.StartMS == 0 && seg.StartSec > 0 {
			seg.StartMS = int64(seg.StartSec) * 1000
		}
		if seg.EndMS == 0 && seg.EndSec > 0 {
			seg.EndMS = int64(seg.EndSec) * 1000
		}
		if seg.EndMS < seg.StartMS {
			seg.EndMS = seg.StartMS
		}
		seg.StartSec = int(seg.StartMS / 1000)
		seg.EndSec = int(math.Round(float64(seg.EndMS) / 1000.0))
		seg.Timestamp = FormatTimestamp(seg.StartSec)

		if strings.TrimSpace(seg.ID) == "" {
			seg.ID = fmt.Sprintf("seg_%04d", i+1)
		}
		name := firstNonEmpty(seg.SpeakerName, seg.Speaker)
		if name != "" {
			seg.SpeakerName = name
			seg.Speaker = name
			if seg.SpeakerID == "" {
				key := strings.ToLower(name)
				if id, ok := speakerIDs[key]; ok {
					seg.SpeakerID = id
				} else {
					id = fmt.Sprintf("spk_%d", nextSpk)
					nextSpk++
					speakerIDs[key] = id
					seg.SpeakerID = id
				}
			}
		}
		out = append(out, seg)
	}
	return out
}

func renderSegmentsMarkdown(segments []TranscriptSegment) string {
	if len(segments) == 0 {
		return ""
	}
	var sb strings.Builder
	for i, seg := range segments {
		if i > 0 {
			sb.WriteString("\n")
		}
		fmt.Fprintf(&sb, "<!-- anchor: t=%s -->\n", seg.Timestamp)
		sb.WriteString("- ")
		sb.WriteString(formatSegmentLine(seg))
		sb.WriteString("\n")
	}
	return strings.TrimSpace(sb.String())
}

func formatSegmentLine(seg TranscriptSegment) string {
	var b strings.Builder
	spk := firstNonEmpty(seg.SpeakerName, seg.Speaker)
	if spk != "" {
		fmt.Fprintf(&b, "**[%s] %s**: %s", seg.Timestamp, spk, seg.Text)
	} else {
		fmt.Fprintf(&b, "**[%s]** %s", seg.Timestamp, seg.Text)
	}
	if seg.Bookmarked {
		if seg.BookmarkNote != "" && seg.BookmarkNote != seg.Text {
			fmt.Fprintf(&b, " *(🔖 %s)*", seg.BookmarkNote)
		} else {
			b.WriteString(" *(🔖)*")
		}
	}
	return b.String()
}

// ComputeSpeakerStats aggregates per-speaker duration, share, turns, and word count within one meeting.
func ComputeSpeakerStats(segments []TranscriptSegment, durationSec int) []SpeakerStat {
	if len(segments) == 0 {
		return []SpeakerStat{}
	}
	type agg struct {
		stat  SpeakerStat
		order int
	}
	byKey := make(map[string]*agg)
	order := 0
	var totalDurMS int64
	for i, seg := range segments {
		name := firstNonEmpty(seg.SpeakerName, seg.Speaker)
		if name == "" {
			name = "Unknown Speaker"
		}
		key := strings.ToLower(name)
		entry, ok := byKey[key]
		if !ok {
			spkID := seg.SpeakerID
			if spkID == "" {
				spkID = fmt.Sprintf("spk_%d", order+1)
			}
			entry = &agg{
				stat:  SpeakerStat{SpeakerID: spkID, Name: name},
				order: order,
			}
			order++
			byKey[key] = entry
		}
		dur := seg.EndMS - seg.StartMS
		if dur <= 0 {
			if i+1 < len(segments) && segments[i+1].StartMS > seg.StartMS {
				dur = segments[i+1].StartMS - seg.StartMS
			} else {
				dur = 2000
			}
		}
		entry.stat.DurationMS += dur
		entry.stat.Turns++
		entry.stat.WordCount += countWordsOrChars(seg.Text)
		totalDurMS += dur
	}

	if totalDurMS <= 0 && durationSec > 0 {
		totalDurMS = int64(durationSec) * 1000
	}

	list := make([]*agg, 0, len(byKey))
	for _, a := range byKey {
		if totalDurMS > 0 {
			a.stat.Ratio = math.Round((float64(a.stat.DurationMS)/float64(totalDurMS))*1000) / 1000
		}
		list = append(list, a)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].stat.DurationMS != list[j].stat.DurationMS {
			return list[i].stat.DurationMS > list[j].stat.DurationMS
		}
		return list[i].order < list[j].order
	})
	out := make([]SpeakerStat, 0, len(list))
	for _, a := range list {
		out = append(out, a.stat)
	}
	return out
}

func countWordsOrChars(text string) int {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return 0
	}
	han := 0
	for _, r := range trimmed {
		if unicode.Is(unicode.Han, r) {
			han++
		}
	}
	if han > 0 {
		return han + len(strings.Fields(reCJKPhrase.ReplaceAllString(trimmed, " ")))
	}
	return len(strings.Fields(trimmed))
}

func buildDeterministicChapters(segments []TranscriptSegment, fallbackTitle string, isZh bool) []Chapter {
	if len(segments) == 0 {
		return []Chapter{}
	}
	targetChapters := 1
	switch {
	case len(segments) >= 18:
		targetChapters = 5
	case len(segments) >= 12:
		targetChapters = 4
	case len(segments) >= 6:
		targetChapters = 3
	case len(segments) >= 3:
		targetChapters = 2
	}
	perChap := (len(segments) + targetChapters - 1) / targetChapters
	if perChap < 1 {
		perChap = 1
	}

	chapters := make([]Chapter, 0, targetChapters)
	for i := 0; i < len(segments); i += perChap {
		endIdx := i + perChap
		if endIdx > len(segments) {
			endIdx = len(segments)
		}
		group := segments[i:endIdx]
		startMS := group[0].StartMS
		endMS := group[len(group)-1].EndMS
		if endMS < startMS {
			endMS = startMS
		}
		title := clipRunesSimple(strings.TrimSpace(group[0].Text), 24)
		if title == "" {
			if isZh {
				title = fmt.Sprintf("议题 %d", len(chapters)+1)
			} else {
				title = fmt.Sprintf("Topic %d", len(chapters)+1)
			}
		}
		var sumSB strings.Builder
		for j, s := range group {
			if j >= 3 {
				break
			}
			if j > 0 {
				sumSB.WriteString(" ")
			}
			sumSB.WriteString(strings.TrimSpace(s.Text))
		}
		summary := clipRunesSimple(sumSB.String(), 140)
		if summary == "" {
			summary = fallbackTitle
		}
		chapters = append(chapters, Chapter{
			ID:        fmt.Sprintf("chap_%d", len(chapters)+1),
			Title:     title,
			Summary:   summary,
			StartMS:   startMS,
			EndMS:     endMS,
			Timestamp: FormatTimestamp(int(startMS / 1000)),
		})
	}
	return chapters
}

func extractKeywordsFromSegments(segments []TranscriptSegment, limit int) []Keyword {
	if len(segments) == 0 || limit <= 0 {
		return []Keyword{}
	}
	type stat struct {
		display    string
		count      int
		segIDs     []string
		seenSeg    map[string]struct{}
		timestamps []int64
	}
	stats := make(map[string]*stat)
	addTerm := func(raw string, seg TranscriptSegment) {
		term := strings.TrimSpace(raw)
		if term == "" {
			return
		}
		low := strings.ToLower(term)
		if _, stop := keywordStopwords[low]; stop {
			return
		}
		st, ok := stats[low]
		if !ok {
			st = &stat{display: term, seenSeg: make(map[string]struct{})}
			stats[low] = st
		}
		st.count++
		if seg.ID != "" {
			if _, seen := st.seenSeg[seg.ID]; !seen {
				st.seenSeg[seg.ID] = struct{}{}
				st.segIDs = append(st.segIDs, seg.ID)
				st.timestamps = append(st.timestamps, seg.StartMS)
			}
		}
	}

	for _, seg := range segments {
		for _, w := range reLatinWord.FindAllString(seg.Text, -1) {
			addTerm(w, seg)
		}
		for _, cjk := range reCJKPhrase.FindAllString(seg.Text, -1) {
			addTerm(cjk, seg)
		}
	}

	list := make([]Keyword, 0, len(stats))
	for _, st := range stats {
		list = append(list, Keyword{
			Term:         st.display,
			Count:        st.count,
			SegmentIDs:   st.segIDs,
			TimestampsMS: st.timestamps,
		})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Count != list[j].Count {
			return list[i].Count > list[j].Count
		}
		return list[i].Term < list[j].Term
	})
	if len(list) > limit {
		list = list[:limit]
	}
	return list
}

func matchKeywordSegments(term string, segments []TranscriptSegment) ([]string, []int64) {
	q := strings.ToLower(strings.TrimSpace(term))
	if q == "" {
		return nil, nil
	}
	var ids []string
	var times []int64
	for _, seg := range segments {
		if strings.Contains(strings.ToLower(seg.Text), q) {
			ids = append(ids, seg.ID)
			times = append(times, seg.StartMS)
		}
	}
	return ids, times
}

func parseCueRangeMS(line string) (int64, int64, bool) {
	parts := strings.SplitN(line, "-->", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	startStr := strings.Fields(strings.TrimSpace(parts[0]))
	endStr := strings.Fields(strings.TrimSpace(parts[1]))
	if len(startStr) == 0 || len(endStr) == 0 {
		return 0, 0, false
	}
	startMS, ok1 := ParseTimestampMS(startStr[len(startStr)-1])
	endMS, ok2 := ParseTimestampMS(endStr[0])
	if !ok1 || !ok2 {
		return 0, 0, false
	}
	if endMS < startMS {
		endMS = startMS
	}
	return startMS, endMS, true
}

func extractSpeakerAndText(raw string) (string, string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ""
	}
	if m := reVTTVoiceTag.FindStringSubmatch(s); len(m) == 3 {
		return strings.TrimSpace(m[1]), strings.TrimSpace(reHTMLTag.ReplaceAllString(m[2], ""))
	}
	s = strings.TrimSpace(reHTMLTag.ReplaceAllString(s, ""))
	if m := reBracketSpk.FindStringSubmatch(s); len(m) == 3 {
		if _, isTS := ParseTimestampMS(m[1]); !isTS {
			return strings.TrimSpace(m[1]), strings.TrimSpace(m[2])
		}
	}
	if m := reSpeakerPrefix.FindStringSubmatch(s); len(m) == 3 {
		cand := strings.TrimSpace(m[1])
		low := strings.ToLower(cand)
		if low != "http" && low != "https" && low != "todo" && low != "action" && low != "note" {
			return cand, strings.TrimSpace(m[2])
		}
	}
	return "", s
}

func normalizeLineEndings(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

func splitBlankLineBlocks(s string) []string {
	lines := strings.Split(s, "\n")
	var blocks []string
	var cur []string
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			if len(cur) > 0 {
				blocks = append(blocks, strings.Join(cur, "\n"))
				cur = cur[:0]
			}
			continue
		}
		cur = append(cur, line)
	}
	if len(cur) > 0 {
		blocks = append(blocks, strings.Join(cur, "\n"))
	}
	return blocks
}

func nonEmptyTrimmedLines(s string) []string {
	raw := strings.Split(s, "\n")
	out := make([]string, 0, len(raw))
	for _, line := range raw {
		if t := strings.TrimSpace(line); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func clipRunesSimple(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:maxRunes])) + "…"
}

func collapseSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
