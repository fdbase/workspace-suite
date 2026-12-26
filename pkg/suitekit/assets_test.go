package suitekit

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"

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

func TestTransparentResponsesSerializeNativeBodyTextAndBodyBase64(t *testing.T) {
	pngBytes := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}

	c := wireclient.New(wireclient.Config{Slug: "workspace-calendar", Version: "0.9.1"})
	c.HandleHTTP(func(_ context.Context, req wireclient.HTTPInvokeParams) (wireclient.HTTPInvokeResult, error) {
		switch req.Path {
		case "/apps/workspace-calendar/index.html":
			return TextResponse(http.StatusOK, "text/html; charset=utf-8", map[string]string{
				"Content-Security-Policy": StaticAssetCSP,
			}, "<!doctype html><h1>Hello</h1>"), nil
		case "/apps/workspace-calendar/logo.png":
			return BinaryResponse(http.StatusOK, "image/png", map[string]string{
				"Cache-Control": "public, max-age=300",
			}, pngBytes), nil
		default:
			return wireclient.JSONResponse(http.StatusNotFound, map[string]string{"error": "missing"}), nil
		}
	})

	htmlReq, _ := json.Marshal(wireclient.HTTPInvokeParams{Method: http.MethodGet, Path: "/apps/workspace-calendar/index.html"})
	htmlRaw, rpcErr := c.Dispatch(context.Background(), wireclient.MethodHTTPInvoke, htmlReq)
	if rpcErr != nil {
		t.Fatalf("dispatch html failed: %v", rpcErr)
	}
	var htmlWire struct {
		StatusCode int               `json:"status_code"`
		Headers    map[string]string `json:"headers"`
		Body       json.RawMessage   `json:"body"`
		BodyText   string            `json:"body_text"`
		BodyBase64 string            `json:"body_base64"`
	}
	if err := json.Unmarshal(htmlRaw, &htmlWire); err != nil {
		t.Fatalf("unmarshal html wire result: %v", err)
	}
	if htmlWire.StatusCode != http.StatusOK || htmlWire.BodyText != "<!doctype html><h1>Hello</h1>" {
		t.Fatalf("expected native L2-03 body_text, got %+v", htmlWire)
	}
	if len(htmlWire.Body) != 0 || htmlWire.BodyBase64 != "" {
		t.Fatalf("expected json body and body_base64 omitted when body_text is set, got body=%s body_base64=%q", htmlWire.Body, htmlWire.BodyBase64)
	}
	if htmlWire.Headers["Content-Type"] != "text/html; charset=utf-8" || htmlWire.Headers["X-Content-Type-Options"] != "nosniff" {
		t.Fatalf("unexpected html headers: %+v", htmlWire.Headers)
	}
	if _, leaked := htmlWire.Headers["X-Suite-Body-Encoding"]; leaked {
		t.Fatalf("legacy X-Suite-Body-Encoding header must not be emitted on extsdk v0.10.0")
	}

	pngReq, _ := json.Marshal(wireclient.HTTPInvokeParams{Method: http.MethodGet, Path: "/apps/workspace-calendar/logo.png"})
	pngRaw, rpcErr := c.Dispatch(context.Background(), wireclient.MethodHTTPInvoke, pngReq)
	if rpcErr != nil {
		t.Fatalf("dispatch png failed: %v", rpcErr)
	}
	var pngRes wireclient.HTTPInvokeResult
	if err := json.Unmarshal(pngRaw, &pngRes); err != nil {
		t.Fatalf("unmarshal png wire result: %v", err)
	}
	if pngRes.BodyBase64 != base64.StdEncoding.EncodeToString(pngBytes) || pngRes.BodyText != "" || len(pngRes.Body) != 0 {
		t.Fatalf("expected native L2-03 body_base64, got %+v", pngRes)
	}
	decoded, err := DecodeTransparentBody(pngRes)
	if err != nil || !bytes.Equal(decoded, pngBytes) {
		t.Fatalf("DecodeTransparentBody(png) mismatch: err=%v got=%x", err, decoded)
	}
}
