package suitekit

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
)

func TestDatabaseDSNPrecedenceAndSchemaSearchPath(t *testing.T) {
	t.Setenv("FDBASE_APP_SCHEMA_DSN", "")
	t.Setenv("FDBASE_PLUGIN_DATABASE_URL", "")
	t.Setenv("DATABASE_URL", "postgres://user:pass@pg:5432/fdbase?sslmode=disable")

	if got := EnvDatabaseDSN(); got != "postgres://user:pass@pg:5432/fdbase?sslmode=disable" {
		t.Fatalf("expected DATABASE_URL fallback, got %q", got)
	}

	t.Setenv("FDBASE_PLUGIN_DATABASE_URL", "postgres://role_app:pw@pg:5432/fdbase")
	if got := EnvDatabaseDSN(); got != "postgres://role_app:pw@pg:5432/fdbase" {
		t.Fatalf("expected FDBASE_PLUGIN_DATABASE_URL precedence over DATABASE_URL, got %q", got)
	}

	t.Setenv("FDBASE_APP_SCHEMA_DSN", "postgres://role_l2:pw@pg:5432/fdbase")
	if got := EnvDatabaseDSN(); got != "postgres://role_l2:pw@pg:5432/fdbase" {
		t.Fatalf("expected FDBASE_APP_SCHEMA_DSN top precedence, got %q", got)
	}
	if got := ResolveDatabaseDSN("postgres://flag:pw@pg:5432/fdbase"); got != "postgres://flag:pw@pg:5432/fdbase" {
		t.Fatalf("expected explicit flag to override env, got %q", got)
	}

	cfg, err := ConfigureSchemaPool("postgres://role_l2:pw@pg:5432/fdbase?sslmode=disable", "app_workspace_calendar")
	if err != nil {
		t.Fatalf("ConfigureSchemaPool failed: %v", err)
	}
	if got := cfg.ConnConfig.RuntimeParams["search_path"]; got != "app_workspace_calendar" {
		t.Fatalf("expected search_path=app_workspace_calendar, got %q", got)
	}
	if cfg.AfterConnect == nil {
		t.Fatalf("expected AfterConnect hook pinning search_path")
	}
	if _, err := ConfigureSchemaPool("postgres://role_l2:pw@pg:5432/fdbase", "public"); err == nil {
		t.Fatalf("expected ConfigureSchemaPool to reject non-isolated schema 'public'")
	}

	sqlIn := "-- header\nCREATE SCHEMA IF NOT EXISTS app_workspace_calendar;\nCREATE TABLE IF NOT EXISTS app_workspace_calendar.calendars (id UUID PRIMARY KEY);\n"
	stripped := StripCreateSchemaSQL(sqlIn, "app_workspace_calendar")
	if strings.Contains(stripped, "CREATE SCHEMA") {
		t.Fatalf("expected CREATE SCHEMA to be stripped, got:\n%s", stripped)
	}
	if !strings.Contains(stripped, "CREATE TABLE IF NOT EXISTS app_workspace_calendar.calendars") {
		t.Fatalf("expected CREATE TABLE to remain, got:\n%s", stripped)
	}
}

func TestGatewayEndpointDerivation(t *testing.T) {
	t.Setenv("FDBASE_WIRE_ENDPOINT", "")
	t.Setenv("FDBASE_WIRE_URL", "")
	t.Setenv("FDBASE_HOST_API_URL", "")
	t.Setenv("FDBASE_GATEWAY_URL", "https://fdbase.internal:8443")

	if got := ResolveEnvWireEndpoint("ws://fallback/ws"); got != "wss://fdbase.internal:8443/api/v1/ext/wire/ws" {
		t.Fatalf("unexpected derived wire endpoint: %q", got)
	}
	if got := EnvHostAPIURL("", "http://fallback"); got != "https://fdbase.internal:8443" {
		t.Fatalf("unexpected derived host API URL: %q", got)
	}

	t.Setenv("FDBASE_GATEWAY_URL", "ws://fdbase:8080/api/v1/ext/wire/ws")
	if got := ResolveEnvWireEndpoint("ws://fallback/ws"); got != "ws://fdbase:8080/api/v1/ext/wire/ws" {
		t.Fatalf("unexpected passthrough ws endpoint: %q", got)
	}
	if got := EnvHostAPIURL("", "http://fallback"); got != "http://fdbase:8080" {
		t.Fatalf("unexpected HTTP base derived from ws gateway: %q", got)
	}
}

func TestServeStaticAssetSecurityAndCaching(t *testing.T) {
	fsys := fstest.MapFS{
		"ui/index.html": {Data: []byte(`<!doctype html><html><body>OK</body></html>`)},
		"ui/app.js":     {Data: []byte(`console.log("ok");`)},
	}

	// 1. Non-/apps path falls through to API routes.
	if _, matched := ServeStaticAsset("workspace-calendar", fsys, wireclient.HTTPInvokeParams{
		Method: http.MethodGet,
		Path:   "/calendars",
	}); matched {
		t.Fatalf("expected /calendars not to match static asset handler")
	}

	// 2. Root /apps/<slug>/ serves index.html with strict CSP and transparent encoding.
	res, matched := ServeStaticAsset("workspace-calendar", fsys, wireclient.HTTPInvokeParams{
		Method: http.MethodGet,
		Path:   "/apps/workspace-calendar/",
	})
	if !matched || res.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for index.html, got matched=%v res=%+v", matched, res)
	}
	if got := res.Headers["Content-Security-Policy"]; got != StaticAssetCSP {
		t.Fatalf("CSP mismatch: %q", got)
	}
	if res.Headers["X-Content-Type-Options"] != "nosniff" || res.Headers["X-Frame-Options"] != "SAMEORIGIN" || res.Headers["Referrer-Policy"] != "no-referrer" {
		t.Fatalf("missing required security headers: %+v", res.Headers)
	}
	body, err := DecodeTransparentBody(res)
	if err != nil || !strings.Contains(string(body), "<!doctype html>") {
		t.Fatalf("unexpected decoded HTML body: err=%v body=%q", err, string(body))
	}

	// 3. Conditional ETag returns 304 Not Modified.
	etag := res.Headers["ETag"]
	res304, _ := ServeStaticAsset("workspace-calendar", fsys, wireclient.HTTPInvokeParams{
		Method:  http.MethodGet,
		Path:    "/apps/workspace-calendar/index.html",
		Headers: map[string]string{"If-None-Match": etag},
	})
	if res304.StatusCode != http.StatusNotModified || len(res304.Body) != 0 {
		t.Fatalf("expected 304 Not Modified, got %+v", res304)
	}

	// 4. Shared Tone UI v1.3 assets (tone.css, suite-bridge.js) served cleanly with zero external CDNs.
	for _, asset := range []string{"tone.css", "suite-bridge.js"} {
		r, ok := ServeStaticAsset("workspace-calendar", fsys, wireclient.HTTPInvokeParams{
			Method: http.MethodGet,
			Path:   "/apps/workspace-calendar/" + asset,
		})
		if !ok || r.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 for shared asset %s, got %+v", asset, r)
		}
		b, err := DecodeTransparentBody(r)
		if err != nil || len(b) == 0 {
			t.Fatalf("decode %s failed: %v", asset, err)
		}
		if strings.Contains(string(b), "https://") || strings.Contains(string(b), "http://") {
			t.Fatalf("shared asset %s must not reference external CDN URLs", asset)
		}
	}

	// 5. HEAD returns 200 empty body; POST returns 405; traversal returns 400.
	headRes, _ := ServeStaticAsset("workspace-calendar", fsys, wireclient.HTTPInvokeParams{
		Method: http.MethodHead,
		Path:   "/apps/workspace-calendar/app.js",
	})
	if headRes.StatusCode != http.StatusOK || len(headRes.Body) != 0 {
		t.Fatalf("expected 200 empty body on HEAD, got %+v", headRes)
	}
	postRes, _ := ServeStaticAsset("workspace-calendar", fsys, wireclient.HTTPInvokeParams{
		Method: http.MethodPost,
		Path:   "/apps/workspace-calendar/index.html",
	})
	if postRes.StatusCode != http.StatusMethodNotAllowed || postRes.Headers["Allow"] != "GET, HEAD" {
		t.Fatalf("expected 405 on POST, got %+v", postRes)
	}
	for _, bad := range []string{
		"/apps/workspace-calendar/../secret",
		"/apps/workspace-calendar/%2e%2e/secret",
		"/apps/workspace-calendar/%252e%252e/secret",
		"/apps/workspace-calendar/%252fetc/passwd",
		"/apps/workspace-calendar/..\\secret",
	} {
		badRes, ok := ServeStaticAsset("workspace-calendar", fsys, wireclient.HTTPInvokeParams{
			Method: http.MethodGet,
			Path:   bad,
		})
		if !ok || badRes.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for traversal %q, got ok=%v res=%+v", bad, ok, badRes)
		}
	}
}

type captureTransport struct {
	written [][]byte
}

func (c *captureTransport) Kind() extsdk.TransportType          { return extsdk.TransportReverseWS }
func (c *captureTransport) ReadFrame(context.Context) ([]byte, error) { return nil, nil }
func (c *captureTransport) WriteFrame(_ context.Context, payload []byte) error {
	cp := append([]byte(nil), payload...)
	c.written = append(c.written, cp)
	return nil
}
func (c *captureTransport) Close() error { return nil }

func TestWrapTransparentDialerRewritesToL2BodyText(t *testing.T) {
	capTr := &captureTransport{}
	dialer := WrapTransparentDialer("reverse_ws", "", "", "", func(context.Context) (wireclient.Transport, error) {
		return capTr, nil
	})
	tr, err := dialer(context.Background())
	if err != nil {
		t.Fatalf("dialer failed: %v", err)
	}

	httpRes := TextResponse(http.StatusOK, "text/html; charset=utf-8", map[string]string{
		"Content-Security-Policy": StaticAssetCSP,
	}, "<!doctype html><h1>Hello</h1>")
	rawRes, _ := json.Marshal(httpRes)
	frameBytes, _ := json.Marshal(wireclient.Frame{
		JSONRPC: wireclient.JSONRPCVersion,
		ID:      7,
		Result:  rawRes,
	})
	if err := tr.WriteFrame(context.Background(), frameBytes); err != nil {
		t.Fatalf("WriteFrame failed: %v", err)
	}
	if len(capTr.written) != 1 {
		t.Fatalf("expected 1 written frame, got %d", len(capTr.written))
	}

	var wireFrame struct {
		ID     uint64 `json:"id"`
		Result struct {
			StatusCode int               `json:"status_code"`
			Headers    map[string]string `json:"headers"`
			Body       json.RawMessage   `json:"body"`
			BodyText   string            `json:"body_text"`
		} `json:"result"`
	}
	if err := json.Unmarshal(capTr.written[0], &wireFrame); err != nil {
		t.Fatalf("unmarshal rewritten frame: %v", err)
	}
	if wireFrame.Result.StatusCode != http.StatusOK || wireFrame.Result.BodyText != "<!doctype html><h1>Hello</h1>" {
		t.Fatalf("expected L2-03 body_text rewrite, got %+v", wireFrame.Result)
	}
	if len(wireFrame.Result.Body) != 0 {
		t.Fatalf("expected json body field omitted when body_text is set, got %s", wireFrame.Result.Body)
	}
	if _, leaked := wireFrame.Result.Headers[HeaderTransparentBodyEncoding]; leaked {
		t.Fatalf("internal marker header %s must be stripped on wire", HeaderTransparentBodyEncoding)
	}
}
