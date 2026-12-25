package suitekit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

func TestNewUUIDFormatAndUniqueness(t *testing.T) {
	a := NewUUID()
	b := NewUUID()
	if len(a) != 36 || len(b) != 36 {
		t.Fatalf("unexpected uuid lengths: %q %q", a, b)
	}
	if a == b {
		t.Fatalf("expected unique uuids, got duplicate %q", a)
	}
	if a[14] != '4' {
		t.Fatalf("expected UUIDv4 version nibble '4', got %q", a)
	}
}

func TestValidateHTTPServiceURL(t *testing.T) {
	if _, err := ValidateHTTPServiceURL("http://fdbase:8080", "host"); err != nil {
		t.Fatalf("expected valid internal http url, got %v", err)
	}
	for _, bad := range []string{
		"",
		"file:///etc/passwd",
		"http://169.254.169.254/latest/meta-data",
		"http://metadata.google.internal/computeMetadata/v1/",
		"http:///missing-host",
	} {
		if _, err := ValidateHTTPServiceURL(bad, "test_url"); err == nil {
			t.Fatalf("expected error for invalid/metadata url %q", bad)
		}
	}
}

func TestValidateAppSchemaName(t *testing.T) {
	for _, ok := range []string{
		"app_workspace_calendar",
		"app_workspace_meetings",
		"app_workspace_projects",
		"app_workspace_hub_chat",
	} {
		if err := ValidateAppSchemaName(ok); err != nil {
			t.Fatalf("expected valid schema %q, got %v", ok, err)
		}
	}
	for _, bad := range []string{
		"public",
		"app_other",
		"app_workspace_calendar; DROP TABLE users;",
		"app_workspace_UPPER",
	} {
		if err := ValidateAppSchemaName(bad); err == nil {
			t.Fatalf("expected schema %q to be rejected", bad)
		}
	}
}

func TestScrubSecrets(t *testing.T) {
	got := ScrubSecrets("dial failed token=super-secret-12345", "super-secret-12345", "ab")
	if strings.Contains(got, "super-secret-12345") || !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("expected secret to be redacted, got %q", got)
	}
}

func TestHealthcheckProbeAndEventExtraction(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"healthy":true}`))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	if code := RunHealthcheckProbe(srv.URL + "/healthz"); code != 0 {
		t.Fatalf("expected exit code 0 for healthy probe, got %d", code)
	}
	if code := RunHealthcheckProbe(srv.URL + "/unhealthy"); code == 0 {
		t.Fatalf("expected non-zero exit code for unhealthy probe")
	}

	raw, _ := json.Marshal(map[string]string{
		"space_id":   "sp-123",
		"space_slug": "eng",
	})
	sid, slug := ExtractSpaceKeysFromEvent(&extsdk.DomainEvent{
		Type:    extsdk.EventSpaceDeleted,
		Subject: "fdb://eng/space/sp-123",
		Data:    raw,
	})
	if sid != "sp-123" || slug != "eng" {
		t.Fatalf("unexpected extracted space keys: id=%q slug=%q", sid, slug)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := OpenPGPool(ctx, "", "app_workspace_calendar", ""); err == nil {
		t.Fatalf("expected OpenPGPool to reject blank DSN")
	}
}
