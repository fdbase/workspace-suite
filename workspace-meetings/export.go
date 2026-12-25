package meetings

import (
	"encoding/json"
	"fmt"
	"strings"
)

// FormatSRTTimestamp formats milliseconds as SubRip HH:MM:SS,mmm.
func FormatSRTTimestamp(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	totalSec := ms / 1000
	remMS := ms % 1000
	h := totalSec / 3600
	m := (totalSec % 3600) / 60
	s := totalSec % 60
	return fmt.Sprintf("%02d:%02d:%02d,%03d", h, m, s, remMS)
}

// FormatVTTTimestamp formats milliseconds as WebVTT HH:MM:SS.mmm.
func FormatVTTTimestamp(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	totalSec := ms / 1000
	remMS := ms % 1000
	h := totalSec / 3600
	m := (totalSec % 3600) / 60
	s := totalSec % 60
	return fmt.Sprintf("%02d:%02d:%02d.%03d", h, m, s, remMS)
}

// ExportMarkdown renders a complete meeting export including summary, chapters, action items,
// user notes, attachments, and timestamped transcript.
func ExportMarkdown(m Meeting) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "# %s\n\n", m.Title)
	if m.DurationSec > 0 {
		fmt.Fprintf(&sb, "- Duration: %s\n", FormatTimestamp(m.DurationSec))
	}
	if m.TemplateKey != "" {
		fmt.Fprintf(&sb, "- Template: `%s`\n", m.TemplateKey)
	}
	if len(m.Speakers) > 0 {
		names := make([]string, 0, len(m.Speakers))
		for _, sp := range m.Speakers {
			names = append(names, fmt.Sprintf("%s (%.0f%%)", sp.Name, sp.Ratio*100))
		}
		fmt.Fprintf(&sb, "- Speakers: %s\n", strings.Join(names, ", "))
	}
	sb.WriteString("\n")

	if len(m.Chapters) > 0 {
		sb.WriteString("## Chapters\n\n")
		for _, ch := range m.Chapters {
			ts := ch.Timestamp
			if ts == "" {
				ts = FormatTimestamp(int(ch.StartMS / 1000))
			}
			fmt.Fprintf(&sb, "- **[%s] %s**: %s\n", ts, ch.Title, ch.Summary)
		}
		sb.WriteString("\n")
	}

	if strings.TrimSpace(m.EnhancedMD) != "" {
		sb.WriteString("## AI Summary\n\n")
		sb.WriteString(strings.TrimSpace(m.EnhancedMD))
		sb.WriteString("\n\n")
	}

	if len(m.ActionItems) > 0 {
		sb.WriteString("## Action Items\n\n")
		for _, ai := range m.ActionItems {
			box := "[ ]"
			if ai.Done || strings.EqualFold(ai.Status, "done") {
				box = "[x]"
			}
			fmt.Fprintf(&sb, "- %s %s", box, ai.Title)
			if ai.Owner != "" {
				fmt.Fprintf(&sb, " (Owner: %s)", ai.Owner)
			}
			if ai.DueDate != "" {
				fmt.Fprintf(&sb, " (Due: %s)", ai.DueDate)
			}
			if ai.Timestamp != "" {
				fmt.Fprintf(&sb, " [%s]", ai.Timestamp)
			}
			sb.WriteString("\n")
		}
		sb.WriteString("\n")
	}

	if strings.TrimSpace(m.UserNotesMD) != "" {
		sb.WriteString("## User Notes\n\n")
		sb.WriteString(strings.TrimSpace(m.UserNotesMD))
		sb.WriteString("\n\n")
	}

	if len(m.Keywords) > 0 {
		terms := make([]string, 0, len(m.Keywords))
		for _, kw := range m.Keywords {
			terms = append(terms, fmt.Sprintf("`%s` (%d)", kw.Term, kw.Count))
		}
		sb.WriteString("## Keywords\n\n")
		sb.WriteString(strings.Join(terms, " · "))
		sb.WriteString("\n\n")
	}

	if len(m.Attachments) > 0 {
		sb.WriteString("## Attachments\n\n")
		for _, att := range m.Attachments {
			fmt.Fprintf(&sb, "- **%s** (`%s`, %s, %d chars)\n", att.Filename, att.Kind, att.ParseStatus, att.CharCount)
		}
		sb.WriteString("\n")
	}

	segs := effectiveSegments(m)
	if len(segs) > 0 {
		sb.WriteString("## Transcript\n\n")
		for _, seg := range segs {
			spk := firstNonEmpty(seg.SpeakerName, seg.Speaker)
			ts := seg.Timestamp
			if ts == "" {
				ts = FormatTimestamp(int(seg.StartMS / 1000))
			}
			if spk != "" {
				fmt.Fprintf(&sb, "- **[%s] %s**: %s\n", ts, spk, seg.Text)
			} else {
				fmt.Fprintf(&sb, "- **[%s]** %s\n", ts, seg.Text)
			}
		}
	} else if strings.TrimSpace(m.TranscriptMD) != "" {
		sb.WriteString("## Transcript\n\n")
		sb.WriteString(strings.TrimSpace(m.TranscriptMD))
		sb.WriteString("\n")
	}

	return strings.TrimSpace(sb.String()) + "\n"
}

// ExportSRT renders meeting transcript segments as standard SubRip (.srt) with millisecond timestamps.
func ExportSRT(m Meeting) string {
	segs := effectiveSegments(m)
	if len(segs) == 0 {
		return ""
	}
	var sb strings.Builder
	for i, seg := range segs {
		startMS, endMS := normalizeExportBounds(seg, segs, i)
		if i > 0 {
			sb.WriteString("\n")
		}
		fmt.Fprintf(&sb, "%d\n%s --> %s\n", i+1, FormatSRTTimestamp(startMS), FormatSRTTimestamp(endMS))
		spk := firstNonEmpty(seg.SpeakerName, seg.Speaker)
		if spk != "" {
			fmt.Fprintf(&sb, "%s: %s\n", spk, seg.Text)
		} else {
			fmt.Fprintf(&sb, "%s\n", seg.Text)
		}
	}
	return sb.String()
}

// ExportVTT renders meeting transcript segments as standard WebVTT (.vtt) with voice tags.
func ExportVTT(m Meeting) string {
	segs := effectiveSegments(m)
	var sb strings.Builder
	sb.WriteString("WEBVTT\n\n")
	for i, seg := range segs {
		startMS, endMS := normalizeExportBounds(seg, segs, i)
		if i > 0 {
			sb.WriteString("\n")
		}
		fmt.Fprintf(&sb, "%s --> %s\n", FormatVTTTimestamp(startMS), FormatVTTTimestamp(endMS))
		spk := firstNonEmpty(seg.SpeakerName, seg.Speaker)
		if spk != "" {
			fmt.Fprintf(&sb, "<v %s>%s</v>\n", spk, seg.Text)
		} else {
			fmt.Fprintf(&sb, "%s\n", seg.Text)
		}
	}
	return sb.String()
}

// ExportJSON renders a pretty-printed JSON export of the full meeting record.
func ExportJSON(m Meeting) (string, error) {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b) + "\n", nil
}

func effectiveSegments(m Meeting) []TranscriptSegment {
	if len(m.Segments) > 0 {
		return m.Segments
	}
	if strings.TrimSpace(m.TranscriptMD) != "" {
		return normalizeSegments(parseMarkdownTranscriptSegments(m.TranscriptMD))
	}
	return nil
}

func normalizeExportBounds(seg TranscriptSegment, all []TranscriptSegment, idx int) (int64, int64) {
	startMS := seg.StartMS
	if startMS == 0 && seg.StartSec > 0 {
		startMS = int64(seg.StartSec) * 1000
	}
	endMS := seg.EndMS
	if endMS == 0 && seg.EndSec > 0 {
		endMS = int64(seg.EndSec) * 1000
	}
	if endMS <= startMS {
		if idx+1 < len(all) && all[idx+1].StartMS > startMS {
			endMS = all[idx+1].StartMS
		} else {
			endMS = startMS + 2000
		}
	}
	return startMS, endMS
}

func sanitizeExportFilename(title, ext string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(title) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else if r == ' ' || r == '/' || r == '\\' {
			b.WriteByte('-')
		}
	}
	stem := strings.Trim(b.String(), "-")
	if stem == "" {
		stem = "meeting"
	}
	if len(stem) > 64 {
		stem = stem[:64]
	}
	return stem + "." + strings.TrimPrefix(ext, ".")
}
