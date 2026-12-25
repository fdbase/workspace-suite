package meetings

import (
	"strings"
	"unicode"
)

const (
	// MaxSearchTokensBytes strictly caps the pre-tokenized text passed to PostgreSQL
	// to_tsvector('simple', ...) well below PostgreSQL's 1 MiB tsvector hard limit (< 512 KiB).
	MaxSearchTokensBytes = 480 * 1024
)

// BuildMeetingSearchTokenSource pre-tokenizes meeting title, structured summaries, notes,
// and transcript text into space-delimited CJK bigrams + lowercased alphanumeric tokens,
// prioritized by signal density and strictly truncated under 512 KiB.
func BuildMeetingSearchTokenSource(title, enhancedMD, userNotesMD, transcriptMD string) string {
	var sb strings.Builder
	sb.Grow(4096)

	appendField := func(raw string) {
		if sb.Len() >= MaxSearchTokensBytes {
			return
		}
		toks := pretokenizeCJKAndLatin(raw)
		for _, tok := range toks {
			addLen := len(tok)
			if sb.Len() > 0 {
				addLen++
			}
			if sb.Len()+addLen > MaxSearchTokensBytes {
				return
			}
			if sb.Len() > 0 {
				sb.WriteByte(' ')
			}
			sb.WriteString(tok)
		}
	}

	// Higher-signal sections are appended first so truncation never drops title/notes/summary.
	appendField(title)
	appendField(enhancedMD)
	appendField(userNotesMD)
	appendField(transcriptMD)
	return sb.String()
}

// BuildMeetingSearchQuery pre-tokenizes a user search query using the exact same CJK bigram
// + English tokenization rules so PG17 `plainto_tsquery('simple', ...)` matches Chinese phrases cleanly.
func BuildMeetingSearchQuery(query string) string {
	toks := pretokenizeCJKAndLatin(query)
	if len(toks) == 0 {
		return ""
	}
	// Cap query token count to avoid overly large tsquery plans.
	if len(toks) > 48 {
		toks = toks[:48]
	}
	return strings.Join(toks, " ")
}

func pretokenizeCJKAndLatin(raw string) []string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}

	var out []string
	var latinBuf strings.Builder
	var cjkRun []rune

	flushLatin := func() {
		if latinBuf.Len() == 0 {
			return
		}
		tok := strings.ToLower(latinBuf.String())
		latinBuf.Reset()
		if len(tok) > 0 {
			if len(tok) > 64 {
				tok = tok[:64]
			}
			out = append(out, tok)
		}
	}

	flushCJK := func() {
		if len(cjkRun) == 0 {
			return
		}
		if len(cjkRun) == 1 {
			out = append(out, string(cjkRun[0]))
		} else {
			for i := 0; i < len(cjkRun)-1; i++ {
				out = append(out, string(cjkRun[i:i+2]))
			}
		}
		cjkRun = cjkRun[:0]
	}

	for _, r := range s {
		switch {
		case isCJKUnified(r):
			flushLatin()
			cjkRun = append(cjkRun, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-':
			flushCJK()
			latinBuf.WriteRune(unicode.ToLower(r))
		default:
			flushLatin()
			flushCJK()
		}
	}
	flushLatin()
	flushCJK()
	return out
}

func isCJKUnified(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) ||
		(r >= 0x3400 && r <= 0x4DBF) ||
		(r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0x3040 && r <= 0x30FF) ||
		(r >= 0xAC00 && r <= 0xD7AF)
}
