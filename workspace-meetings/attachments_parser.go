package meetings

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	maxAttachmentBytes       = 32 << 20 // 32 MiB upload limit for meeting attachments
	maxDOCXUncompressedBytes = 20 << 20 // 20 MiB ZipBomb guardrail for DOCX XML
	maxDOCXEntries           = 256
	maxExtractedTextRunes    = 200_000
)

// ParsedAttachmentResult holds the outcome of pure-Go attachment parsing.
type ParsedAttachmentResult struct {
	Kind             string
	ParseStatus      string
	ParseError       string
	ExtractedText    string
	ParsedTranscript *ParsedTranscript
}

// ParseAttachmentBytes parses supported meeting attachment formats (.srt, .vtt, .txt, .md,
// .docx, .pdf, .csv, .tsv, .json) in pure Go (CGO_ENABLED=0) with safe resource bounds.
func ParseAttachmentBytes(filename, mimeType string, data []byte) ParsedAttachmentResult {
	ext := strings.ToLower(path.Ext(strings.TrimSpace(filename)))
	mimeBase := strings.ToLower(strings.TrimSpace(strings.Split(mimeType, ";")[0]))

	if len(data) == 0 {
		return ParsedAttachmentResult{
			Kind:        inferAttachmentKind(ext, mimeBase),
			ParseStatus: AttachmentParseFailed,
			ParseError:  "attachment payload is empty",
		}
	}

	switch {
	case ext == ".srt" || mimeBase == "application/x-subrip":
		parsed, err := ParseSRT(string(data))
		if err != nil {
			return ParsedAttachmentResult{
				Kind:        AttachmentKindTranscript,
				ParseStatus: AttachmentParseFailed,
				ParseError:  err.Error(),
			}
		}
		return ParsedAttachmentResult{
			Kind:             AttachmentKindTranscript,
			ParseStatus:      AttachmentParseReady,
			ExtractedText:    clipAttachmentRunes(parsed.Markdown),
			ParsedTranscript: parsed,
		}

	case ext == ".vtt" || mimeBase == "text/vtt":
		parsed, err := ParseVTT(string(data))
		if err != nil {
			return ParsedAttachmentResult{
				Kind:        AttachmentKindTranscript,
				ParseStatus: AttachmentParseFailed,
				ParseError:  err.Error(),
			}
		}
		return ParsedAttachmentResult{
			Kind:             AttachmentKindTranscript,
			ParseStatus:      AttachmentParseReady,
			ExtractedText:    clipAttachmentRunes(parsed.Markdown),
			ParsedTranscript: parsed,
		}

	case ext == ".docx" || mimeBase == "application/vnd.openxmlformats-officedocument.wordprocessingml.document":
		txt, err := extractDOCXText(data)
		if err != nil {
			return ParsedAttachmentResult{
				Kind:        AttachmentKindDocument,
				ParseStatus: AttachmentParseFailed,
				ParseError:  err.Error(),
			}
		}
		if strings.TrimSpace(txt) == "" {
			return ParsedAttachmentResult{
				Kind:        AttachmentKindDocument,
				ParseStatus: AttachmentParseFallback,
				ParseError:  "docx contained no extractable text paragraphs",
			}
		}
		return ParsedAttachmentResult{
			Kind:          AttachmentKindDocument,
			ParseStatus:   AttachmentParseReady,
			ExtractedText: clipAttachmentRunes(txt),
		}

	case ext == ".pdf" || mimeBase == "application/pdf":
		txt, err := extractPDFText(data)
		if err != nil {
			return ParsedAttachmentResult{
				Kind:        AttachmentKindDocument,
				ParseStatus: AttachmentParseFallback,
				ParseError:  err.Error(),
			}
		}
		if strings.TrimSpace(txt) == "" {
			return ParsedAttachmentResult{
				Kind:        AttachmentKindDocument,
				ParseStatus: AttachmentParseFallback,
				ParseError:  "PDF appears to be scanned/image-only or uses unsupported font encoding",
			}
		}
		return ParsedAttachmentResult{
			Kind:          AttachmentKindDocument,
			ParseStatus:   AttachmentParseReady,
			ExtractedText: clipAttachmentRunes(txt),
		}

	case ext == ".md" || ext == ".markdown" || ext == ".txt" || ext == ".csv" || ext == ".tsv" || ext == ".json" || strings.HasPrefix(mimeBase, "text/"):
		txt := strings.TrimSpace(normalizeLineEndings(string(data)))
		if txt == "" {
			return ParsedAttachmentResult{
				Kind:        inferAttachmentKind(ext, mimeBase),
				ParseStatus: AttachmentParseFallback,
				ParseError:  "text file is empty",
			}
		}
		return ParsedAttachmentResult{
			Kind:          inferAttachmentKind(ext, mimeBase),
			ParseStatus:   AttachmentParseReady,
			ExtractedText: clipAttachmentRunes(txt),
		}

	case strings.HasPrefix(mimeBase, "audio/") || ext == ".wav" || ext == ".mp3" || ext == ".m4a" || ext == ".webm" || ext == ".ogg" || ext == ".flac":
		return ParsedAttachmentResult{
			Kind:        AttachmentKindAudio,
			ParseStatus: AttachmentParseReady,
		}

	default:
		if utf8.Valid(data) && !bytes.ContainsRune(data, '\x00') {
			return ParsedAttachmentResult{
				Kind:          inferAttachmentKind(ext, mimeBase),
				ParseStatus:   AttachmentParseReady,
				ExtractedText: clipAttachmentRunes(strings.TrimSpace(normalizeLineEndings(string(data)))),
			}
		}
		return ParsedAttachmentResult{
			Kind:        inferAttachmentKind(ext, mimeBase),
			ParseStatus: AttachmentParseFallback,
			ParseError:  fmt.Sprintf("binary format %q stored without built-in text extraction", ext),
		}
	}
}

func inferAttachmentKind(ext, mimeBase string) string {
	switch ext {
	case ".srt", ".vtt":
		return AttachmentKindTranscript
	case ".ppt", ".pptx", ".key":
		return AttachmentKindSlides
	case ".md", ".markdown", ".txt":
		return AttachmentKindNotes
	case ".wav", ".mp3", ".m4a", ".webm", ".ogg", ".flac":
		return AttachmentKindAudio
	default:
		if strings.HasPrefix(mimeBase, "audio/") {
			return AttachmentKindAudio
		}
		if strings.Contains(mimeBase, "presentation") {
			return AttachmentKindSlides
		}
		return AttachmentKindDocument
	}
}

func clipAttachmentRunes(s string) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= maxExtractedTextRunes {
		return s
	}
	runes := []rune(s)
	return strings.TrimSpace(string(runes[:maxExtractedTextRunes])) + "\n...[truncated]"
}

func extractDOCXText(data []byte) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", fmt.Errorf("invalid docx archive: %w", err)
	}
	if len(zr.File) > maxDOCXEntries {
		return "", fmt.Errorf("docx exceeds maximum entry count (%d)", maxDOCXEntries)
	}

	var docFile *zip.File
	for _, f := range zr.File {
		if f.Name == "word/document.xml" {
			docFile = f
			break
		}
	}
	if docFile == nil {
		return "", fmt.Errorf("docx missing word/document.xml")
	}

	rc, err := docFile.Open()
	if err != nil {
		return "", fmt.Errorf("open word/document.xml: %w", err)
	}
	defer rc.Close()

	xmlBytes, err := io.ReadAll(io.LimitReader(rc, maxDOCXUncompressedBytes+1))
	if err != nil {
		return "", fmt.Errorf("read word/document.xml: %w", err)
	}
	if int64(len(xmlBytes)) > maxDOCXUncompressedBytes {
		return "", fmt.Errorf("docx XML exceeds %d byte safety limit", maxDOCXUncompressedBytes)
	}

	dec := xml.NewDecoder(bytes.NewReader(xmlBytes))
	var paragraphs []string
	var curPara strings.Builder
	var inText bool
	var inTableRow bool
	var rowCells []string
	var curCell strings.Builder

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", fmt.Errorf("parse word/document.xml: %w", err)
		}

		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "tr":
				inTableRow = true
				rowCells = rowCells[:0]
			case "tc":
				curCell.Reset()
			case "p":
				curPara.Reset()
			case "t":
				inText = true
			case "tab":
				if inTableRow {
					curCell.WriteString(" ")
				} else {
					curPara.WriteString("\t")
				}
			case "br", "cr":
				if inTableRow {
					curCell.WriteString(" ")
				} else {
					curPara.WriteString("\n")
				}
			}
		case xml.CharData:
			if inText {
				if inTableRow {
					curCell.Write(t)
				} else {
					curPara.Write(t)
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText = false
			case "p":
				if inTableRow {
					if curCell.Len() > 0 && !strings.HasSuffix(curCell.String(), " ") {
						curCell.WriteString(" ")
					}
				} else if line := strings.TrimSpace(curPara.String()); line != "" {
					paragraphs = append(paragraphs, line)
				}
				curPara.Reset()
			case "tc":
				if inTableRow {
					rowCells = append(rowCells, strings.TrimSpace(curCell.String()))
					curCell.Reset()
				}
			case "tr":
				if inTableRow {
					nonEmpty := false
					for _, c := range rowCells {
						if c != "" {
							nonEmpty = true
							break
						}
					}
					if nonEmpty {
						paragraphs = append(paragraphs, "| "+strings.Join(rowCells, " | ")+" |")
					}
					inTableRow = false
					rowCells = rowCells[:0]
				}
			}
		}
	}

	return strings.TrimSpace(strings.Join(paragraphs, "\n\n")), nil
}

var (
	rePDFEncrypt = regexp.MustCompile(`/Encrypt\b`)
	rePDFStream  = regexp.MustCompile(`(?s)stream\r?\n(.*?)\r?\nendstream`)
	rePDFBTET    = regexp.MustCompile(`(?s)\bBT\b(.*?)\bET\b`)
)

func extractPDFText(data []byte) (string, error) {
	if !bytes.Contains(data[:minInt(len(data), 1024)], []byte("%PDF-")) {
		return "", fmt.Errorf("file does not have a valid %%PDF- header")
	}
	if rePDFEncrypt.Match(data) {
		return "", fmt.Errorf("encrypted PDF is not supported by built-in text extractor")
	}

	var segments []string
	streamMatches := rePDFStream.FindAllSubmatch(data, -1)
	for _, sm := range streamMatches {
		if len(sm) < 2 {
			continue
		}
		rawStream := sm[1]
		decoded := rawStream
		if zr, err := zlib.NewReader(bytes.NewReader(rawStream)); err == nil {
			if out, rErr := io.ReadAll(io.LimitReader(zr, 8<<20)); rErr == nil && len(out) > 0 {
				decoded = out
			}
			_ = zr.Close()
		}
		if txt := extractPDFContentStreamText(decoded); txt != "" {
			segments = append(segments, txt)
		}
	}
	if len(segments) == 0 {
		if txt := extractPDFContentStreamText(data); txt != "" {
			segments = append(segments, txt)
		}
	}
	return strings.TrimSpace(strings.Join(segments, "\n\n")), nil
}

func extractPDFContentStreamText(content []byte) string {
	btMatches := rePDFBTET.FindAllSubmatch(content, -1)
	if len(btMatches) == 0 {
		return ""
	}
	var lines []string
	for _, m := range btMatches {
		if len(m) < 2 {
			continue
		}
		block := m[1]
		var line strings.Builder
		i := 0
		for i < len(block) {
			switch block[i] {
			case '(':
				str, next := readPDFLiteralString(block, i)
				if str != "" {
					line.WriteString(str)
				}
				i = next
			case '<':
				if i+1 < len(block) && block[i+1] == '<' {
					i += 2
					continue
				}
				str, next := readPDFHexString(block, i)
				if str != "" {
					line.WriteString(str)
				}
				i = next
			case 'T':
				if i+1 < len(block) && (block[i+1] == 'd' || block[i+1] == 'D' || block[i+1] == '*') {
					if line.Len() > 0 && !strings.HasSuffix(line.String(), "\n") {
						line.WriteByte('\n')
					}
					i += 2
					continue
				}
				i++
			default:
				i++
			}
		}
		if cleaned := strings.TrimSpace(line.String()); cleaned != "" {
			lines = append(lines, cleaned)
		}
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func readPDFLiteralString(b []byte, start int) (string, int) {
	if start >= len(b) || b[start] != '(' {
		return "", start + 1
	}
	var out []byte
	depth := 1
	i := start + 1
	for i < len(b) && depth > 0 {
		ch := b[i]
		if ch == '\\' && i+1 < len(b) {
			next := b[i+1]
			switch next {
			case 'n':
				out = append(out, '\n')
			case 'r':
				out = append(out, '\r')
			case 't':
				out = append(out, '\t')
			case 'b':
				out = append(out, '\b')
			case 'f':
				out = append(out, '\f')
			case '(', ')', '\\':
				out = append(out, next)
			default:
				if next >= '0' && next <= '7' {
					val := int(next - '0')
					consumed := 2
					for k := 0; k < 2 && i+consumed < len(b); k++ {
						d := b[i+consumed]
						if d < '0' || d > '7' {
							break
						}
						val = val*8 + int(d-'0')
						consumed++
					}
					out = append(out, byte(val))
					i += consumed
					continue
				}
				out = append(out, next)
			}
			i += 2
			continue
		}
		if ch == '(' {
			depth++
			out = append(out, ch)
			i++
			continue
		}
		if ch == ')' {
			depth--
			if depth > 0 {
				out = append(out, ch)
			}
			i++
			continue
		}
		out = append(out, ch)
		i++
	}
	return decodePDFStringBytes(out), i
}

func readPDFHexString(b []byte, start int) (string, int) {
	if start >= len(b) || b[start] != '<' {
		return "", start + 1
	}
	end := bytes.IndexByte(b[start+1:], '>')
	if end < 0 {
		return "", len(b)
	}
	rawHex := strings.Map(func(r rune) rune {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') {
			return r
		}
		return -1
	}, string(b[start+1:start+1+end]))
	if len(rawHex)%2 == 1 {
		rawHex += "0"
	}
	decoded, err := hex.DecodeString(rawHex)
	if err != nil {
		return "", start + end + 2
	}
	return decodePDFStringBytes(decoded), start + end + 2
}

func decodePDFStringBytes(b []byte) string {
	if len(b) >= 2 && b[0] == 0xFE && b[1] == 0xFF {
		u16 := make([]uint16, 0, (len(b)-2)/2)
		for i := 2; i+1 < len(b); i += 2 {
			u16 = append(u16, uint16(b[i])<<8|uint16(b[i+1]))
		}
		return string(utf16.Decode(u16))
	}
	if utf8.Valid(b) {
		return string(b)
	}
	var sb strings.Builder
	for _, c := range b {
		if c >= 32 || c == '\n' || c == '\t' {
			sb.WriteRune(rune(c))
		}
	}
	return sb.String()
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
