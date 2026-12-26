package suitekit

import (
	"testing"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

func TestSanitizeToneIRText(t *testing.T) {
	cases := []struct {
		name string
		in   string
	}{
		{"script tag", `<script>alert("xss")</script>Weekly Sync`},
		{"event handler", `Review onclick=alert(1) onload = evil()`},
		{"javascript scheme", `javascript:alert(1) meeting`},
		{"data html", `data:text/html,<svg onload=alert(1)>`},
		{"control chars", "Line1\n\t\x00Line2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := SanitizeToneIRText(tc.in, 64)
			if extsdk.HasUnsafeToneIRPayload(out) {
				t.Fatalf("SanitizeToneIRText(%q) = %q still unsafe", tc.in, out)
			}
		})
	}

	trunc := SanitizeToneIRText("一二三四五六七八九十", 5)
	if len([]rune(trunc)) != 5 {
		t.Fatalf("expected truncated rune length 5, got %q", trunc)
	}
}

func TestIsMobileRoute(t *testing.T) {
	if !IsMobileRoute("workspace-calendar", "/mobile/summary", "summary") {
		t.Fatal("expected /mobile/summary to match")
	}
	if !IsMobileRoute("workspace-calendar", "/api/v1/ext/routes/workspace-calendar/mobile/summary", "summary") {
		t.Fatal("expected prefixed /api/v1/ext/routes/workspace-calendar/mobile/summary to match")
	}
	if IsMobileRoute("workspace-calendar", "/api/v1/ext/routes/workspace-projects/mobile/summary", "summary") {
		t.Fatal("cross-slug mobile summary route must not match")
	}
	if IsMobileRoute("workspace-calendar", "/mobile/other", "summary") {
		t.Fatal("mismatched leaf must not match")
	}
}

func TestResolveToneIRSchemaVersionAndV2Document(t *testing.T) {
	if got := ResolveToneIRSchemaVersion(""); got != extsdk.ToneBlocksSchemaVersionV1 {
		t.Fatalf("empty query must default to v1, got %q", got)
	}
	if got := ResolveToneIRSchemaVersion("schema=v1"); got != extsdk.ToneBlocksSchemaVersionV1 {
		t.Fatalf("schema=v1 mismatch: %q", got)
	}
	if got := ResolveToneIRSchemaVersion("space_slug=eng&schema=v2"); got != extsdk.ToneBlocksSchemaVersionV2 {
		t.Fatalf("schema=v2 mismatch: %q", got)
	}
	if got := ResolveToneIRSchemaVersion("schema=tone.blocks/v2"); got != extsdk.ToneBlocksSchemaVersionV2 {
		t.Fatalf("schema=tone.blocks/v2 mismatch: %q", got)
	}

	res := ToneIRResponse(ToneIRDocument{
		SchemaVersion: extsdk.ToneBlocksSchemaVersionV2,
		Title:         "v2 Test",
		Root: &ToneIRBlock{
			ID:   "root",
			Type: "AppPage",
			Children: []*ToneIRBlock{
				{
					ID:   "grid",
					Type: "DataGridBlock",
					DataQuery: &extsdk.ToneDataQuery{
						Source:         "/api/v1/ext/routes/workspace-calendar/events",
						Method:         "GET",
						FieldKeys:      []string{"fld_event_title"},
						RefreshSeconds: 60,
						CacheKey:       "cal_events",
					},
				},
				{
					ID:   "action",
					Type: "RunAgentButton",
					ActionSubmit: &extsdk.ToneActionSubmit{
						Target:         "/api/v1/ext/routes/workspace-calendar/events",
						Method:         "POST",
						PayloadFields:  []string{"fld_event_title"},
						RefreshQueries: []string{"cal_events"},
					},
				},
			},
		},
	})
	if _, err := extsdk.ValidateToneIRDocument(res.Body); err != nil {
		t.Fatalf("Tone IR v2 document failed extsdk validation: %v\nbody=%s", err, string(res.Body))
	}
}
