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
