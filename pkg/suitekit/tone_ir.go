package suitekit

import (
	"net/http"
	"regexp"
	"strings"
	"unicode"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
)

// ToneIRDocument models a canonical L1 `tone.blocks/v1` or `tone.blocks/v2` declarative UI document
// validated by extsdk.ValidateToneIRDocument and rendered natively on iOS/Android.
type ToneIRDocument struct {
	SchemaVersion string       `json:"schema_version"`
	Title         string       `json:"title,omitempty"`
	Description   string       `json:"description,omitempty"`
	Root          *ToneIRBlock `json:"root,omitempty"`
}

// ToneIRBlock models a single node in a `tone.blocks/v1` or `tone.blocks/v2` block tree.
type ToneIRBlock struct {
	ID           string                   `json:"id"`
	Type         string                   `json:"type"`
	Title        string                   `json:"title,omitempty"`
	Description  string                   `json:"description,omitempty"`
	Binding      map[string]any           `json:"binding,omitempty"`
	DataQuery    *extsdk.ToneDataQuery    `json:"data_query,omitempty"`
	ActionSubmit *extsdk.ToneActionSubmit `json:"action_submit,omitempty"`
	Items        []map[string]any         `json:"items,omitempty"`
	Columns      []ToneIRColumn           `json:"columns,omitempty"`
	Rows         [][]any                  `json:"rows,omitempty"`
	Chart        *ToneIRChart             `json:"chart,omitempty"`
	Action       map[string]any           `json:"action,omitempty"`
	Props        map[string]any           `json:"props,omitempty"`
	Children     []*ToneIRBlock           `json:"children,omitempty"`
}

// ToneIRColumn declares a column in a DataGridBlock or lane in a KanbanBlock.
type ToneIRColumn struct {
	FieldKey string `json:"field_key"`
	Label    string `json:"label"`
}

// ToneIRChart describes a Tone UI L3 chart payload inside a ChartBlock.
type ToneIRChart struct {
	ChartType string             `json:"chart_type"`
	Data      []ToneIRChartPoint `json:"data"`
}

// ToneIRChartPoint is a single labeled point in a ToneIRChart.
type ToneIRChartPoint struct {
	Label string  `json:"label"`
	Value float64 `json:"value"`
}

var (
	reToneIRUnsafeScheme = regexp.MustCompile(`(?i)\b(javascript|vbscript)\s*:`)
	reToneIRUnsafeData   = regexp.MustCompile(`(?i)\bdata\s*:\s*(text/html|image/svg\+xml|application/xhtml\+xml)`)
	reToneIRUnsafeEvent  = regexp.MustCompile(`(?i)(^|[\s"'` + "`" + `</;])on([a-z]{2,24})\s*=`)
	reToneIRUnsafeAttr   = regexp.MustCompile(`(?i)\b(srcdoc\s*=|expression\s*\()`)
)

// SanitizeToneIRText normalizes untrusted text so it can safely appear inside a
// `tone.blocks/v1` document without triggering XSS rejection or layout overflow.
func SanitizeToneIRText(raw string, maxRunes int) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Strip ASCII control characters (except spaces, normalizing newlines/tabs to spaces).
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := false
	for _, r := range s {
		if r == '\n' || r == '\r' || r == '\t' || r == ' ' {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		// Neutralize HTML/SVG tag delimiters so untrusted user titles never trigger `<script`/`<svg` etc.
		if r == '<' || r == '>' {
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	clean := strings.TrimSpace(b.String())
	clean = reToneIRUnsafeScheme.ReplaceAllString(clean, "[blocked]:")
	clean = reToneIRUnsafeData.ReplaceAllString(clean, "[blocked]")
	clean = reToneIRUnsafeEvent.ReplaceAllString(clean, "${1}on_${2}:")
	clean = reToneIRUnsafeAttr.ReplaceAllString(clean, "[blocked]")
	if extsdk.HasUnsafeToneIRPayload(clean) {
		clean = "[sanitized]"
	}
	if maxRunes > 0 {
		runes := []rune(clean)
		if len(runes) > maxRunes {
			if maxRunes <= 1 {
				return string(runes[:maxRunes])
			}
			return string(runes[:maxRunes-1]) + "…"
		}
	}
	return clean
}

// IsMobileRoute reports whether rawPath targets `/mobile/<leaf>` (either host-stripped
// or with the full `/api/v1/ext/routes/<slug>/mobile/<leaf>` prefix).
func IsMobileRoute(slug, rawPath, leaf string) bool {
	segs := PathSegments(rawPath)
	if len(segs) == 2 && segs[0] == "mobile" && segs[1] == leaf {
		return true
	}
	if len(segs) == 7 &&
		segs[0] == "api" && segs[1] == "v1" && segs[2] == "ext" && segs[3] == "routes" &&
		segs[4] == slug && segs[5] == "mobile" && segs[6] == leaf {
		return true
	}
	return false
}

// ResolveToneIRSchemaVersion inspects the `?schema=` query parameter and returns
// `tone.blocks/v2` when v2 is explicitly requested (`v2`, `2`, `tone.blocks/v2`),
// preserving `tone.blocks/v1` as the backwards-compatible default.
func ResolveToneIRSchemaVersion(rawQuery string) string {
	switch strings.ToLower(strings.TrimSpace(ParseQueryParam(rawQuery, "schema"))) {
	case "v2", "2", extsdk.ToneBlocksSchemaVersionV2:
		return extsdk.ToneBlocksSchemaVersionV2
	default:
		return extsdk.ToneBlocksSchemaVersionV1
	}
}

// ToneIRResponse wraps a `tone.blocks/v1` or `tone.blocks/v2` document as a JSON HTTPInvokeResult.
func ToneIRResponse(doc ToneIRDocument) wireclient.HTTPInvokeResult {
	if doc.SchemaVersion == "" {
		doc.SchemaVersion = extsdk.ToneBlocksSchemaVersionV1
	}
	return wireclient.JSONResponse(http.StatusOK, doc)
}
