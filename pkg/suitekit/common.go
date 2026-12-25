package suitekit

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
)

// DefaultHeartbeatInterval is the standard sidecar wire v2 heartbeat cadence.
const DefaultHeartbeatInterval = 15 * time.Second

// NewUUID generates a cryptographically random RFC 4122 UUIDv4 string.
func NewUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// Fallback to monotonic time bytes only if OS entropy fails catastrophically.
		now := uint64(time.Now().UnixNano())
		for i := 0; i < 8; i++ {
			b[i] = byte(now >> (56 - 8*i))
		}
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	var out [36]byte
	hex.Encode(out[0:8], b[0:4])
	out[8] = '-'
	hex.Encode(out[9:13], b[4:6])
	out[13] = '-'
	hex.Encode(out[14:18], b[6:8])
	out[18] = '-'
	hex.Encode(out[19:23], b[8:10])
	out[23] = '-'
	hex.Encode(out[24:36], b[10:16])
	return string(out[:])
}

// IsUUID reports whether s is a valid canonical 36-character hexadecimal UUID string.
func IsUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < 36; i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
	}
	return true
}

// EnvOrDefault returns a trimmed environment variable or fallback when unset/blank.
func EnvOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// DeriveWireEndpointFromGateway converts an FDBASE_GATEWAY_URL (http(s)://... or ws(s)://...)
// into the canonical ext/wire v2 Reverse WebSocket endpoint (/api/v1/ext/wire/ws).
func DeriveWireEndpointFromGateway(gatewayURL string) string {
	raw := strings.TrimSpace(gatewayURL)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || strings.TrimSpace(u.Host) == "" {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return ""
	}
	p := strings.TrimRight(u.Path, "/")
	if p == "" || !strings.Contains(p, "/api/v1/ext/wire") {
		u.Path = p + "/api/v1/ext/wire/ws"
	}
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

// DeriveHTTPBaseFromGateway normalizes an FDBASE_GATEWAY_URL (http(s):// or ws(s)://)
// into an internal HTTP(S) base URL suitable for host API and VFS stream requests.
func DeriveHTTPBaseFromGateway(gatewayURL string) string {
	raw := strings.TrimSpace(gatewayURL)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || strings.TrimSpace(u.Host) == "" {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "ws":
		u.Scheme = "http"
	case "wss":
		u.Scheme = "https"
	case "http", "https":
	default:
		return ""
	}
	if idx := strings.Index(u.Path, "/api/v1/ext/wire"); idx >= 0 {
		u.Path = u.Path[:idx]
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

// ResolveEnvWireEndpoint resolves the ext/wire v2 host endpoint from environment variables:
// FDBASE_WIRE_ENDPOINT -> FDBASE_WIRE_URL -> FDBASE_GATEWAY_URL -> fallback.
func ResolveEnvWireEndpoint(fallback string) string {
	for _, key := range []string{"FDBASE_WIRE_ENDPOINT", "FDBASE_WIRE_URL"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	if derived := DeriveWireEndpointFromGateway(os.Getenv("FDBASE_GATEWAY_URL")); derived != "" {
		return derived
	}
	return fallback
}

// EnvHostAPIURL resolves the fdbased HTTP base URL from environment variables:
// primaryKey (if non-empty) -> FDBASE_HOST_API_URL -> FDBASE_GATEWAY_URL -> fallback.
func EnvHostAPIURL(primaryKey, fallback string) string {
	if primaryKey != "" {
		if v := strings.TrimSpace(os.Getenv(primaryKey)); v != "" {
			return v
		}
	}
	if v := strings.TrimSpace(os.Getenv("FDBASE_HOST_API_URL")); v != "" {
		return v
	}
	if derived := DeriveHTTPBaseFromGateway(os.Getenv("FDBASE_GATEWAY_URL")); derived != "" {
		return derived
	}
	return fallback
}

// EnvDurationOrDefault parses a duration (Go duration or positive integer seconds) from env.
func EnvDurationOrDefault(key string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return d
	}
	if secs, err := strconv.Atoi(raw); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	return fallback
}

// ScrubSecrets redacts any secret substrings from log or error messages.
func ScrubSecrets(msg string, secrets ...string) string {
	out := msg
	for _, s := range secrets {
		s = strings.TrimSpace(s)
		if len(s) >= 4 {
			out = strings.ReplaceAll(out, s, "[REDACTED]")
		}
	}
	return out
}

// ValidateHTTPServiceURL verifies that an internal/external service URL uses http(s)
// and does not point to cloud metadata endpoints or empty hosts.
func ValidateHTTPServiceURL(rawURL, fieldName string) (*url.URL, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil, fmt.Errorf("%s is required", fieldName)
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid %s: %w", fieldName, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("%s scheme %q must be http or https", fieldName, u.Scheme)
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return nil, fmt.Errorf("%s host is required", fieldName)
	}
	switch host {
	case "169.254.169.254", "metadata.google.internal", "metadata.goog", "100.100.100.200":
		return nil, fmt.Errorf("%s host %q targets forbidden cloud metadata endpoint", fieldName, host)
	}
	return u, nil
}

// RunHealthcheckProbe executes a one-shot HTTP GET probe for scratch container healthchecks.
func RunHealthcheckProbe(targetURL string) int {
	if _, err := ValidateHTTPServiceURL(targetURL, "healthcheck-url"); err != nil {
		fmt.Fprintf(os.Stderr, "healthcheck invalid url: %v\n", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "healthcheck build request: %v\n", err)
		return 1
	}
	resp, err := (&http.Client{Timeout: 4 * time.Second}).Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "healthcheck request failed: %v\n", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "healthcheck returned HTTP %d\n", resp.StatusCode)
		return 1
	}
	return 0
}

// StartHealthServer launches a local HTTP server serving /healthz for container probes.
func StartHealthServer(ctx context.Context, addr string, check func(context.Context) extsdk.HealthStatus) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		st := extsdk.HealthStatus{Healthy: true, State: "ready"}
		if check != nil {
			st = check(r.Context())
		}
		w.Header().Set("Content-Type", "application/json")
		if !st.Healthy {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(st)
	})
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Warn("healthz server stopped", "addr", addr, "error", err)
		}
	}()
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()
	return srv
}

// ToolOK wraps a successful tool execution response with structured JSON data.
func ToolOK(content string, data any) (*extsdk.ToolResult, error) {
	var raw json.RawMessage
	if data != nil {
		b, err := json.Marshal(data)
		if err != nil {
			return nil, fmt.Errorf("marshal tool result: %w", err)
		}
		raw = b
	}
	return &extsdk.ToolResult{
		Content: content,
		Data:    raw,
	}, nil
}

// ToolErr builds a non-fatal structured tool error response.
func ToolErr(msg string) *extsdk.ToolResult {
	b, _ := json.Marshal(map[string]string{"error": msg})
	return &extsdk.ToolResult{
		Content: msg,
		Data:    b,
		IsError: true,
	}
}

// HTTPError constructs a structured JSON error HTTPInvokeResult.
func HTTPError(status int, code, msg string) wireclient.HTTPInvokeResult {
	return wireclient.JSONResponse(status, map[string]any{
		"error": map[string]string{
			"code":    code,
			"message": msg,
		},
	})
}

// PathSegments splits a normalized HTTP path into non-empty segments.
func PathSegments(rawPath string) []string {
	trimmed := strings.Trim(strings.TrimSpace(rawPath), "/")
	if trimmed == "" {
		return nil
	}
	parts := strings.Split(trimmed, "/")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ParseQueryParam extracts a single query string parameter from a raw query string.
func ParseQueryParam(rawQuery, key string) string {
	if strings.TrimSpace(rawQuery) == "" {
		return ""
	}
	vals, err := url.ParseQuery(rawQuery)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(vals.Get(key))
}

// ApplyRuntimeOverrides clones a ManifestV2 with runtime overrides applied.
func ApplyRuntimeOverrides(m *extsdk.ManifestV2, slug, version, transport, endpoint string) *extsdk.ManifestV2 {
	cp := *m
	if strings.TrimSpace(slug) != "" {
		cp.Slug = strings.TrimSpace(slug)
	}
	if strings.TrimSpace(version) != "" {
		cp.Version = strings.TrimSpace(version)
	}
	tr := strings.TrimSpace(transport)
	ep := strings.TrimSpace(endpoint)
	switch tr {
	case string(extsdk.TransportUnixSocket):
		cp.Runtime.Transport = extsdk.TransportUnixSocket
		if strings.HasPrefix(strings.ToLower(ep), "unix://") {
			cp.Runtime.Endpoint = ep
		} else {
			cp.Runtime.Endpoint = ""
		}
	case string(extsdk.TransportStreamableHTTP):
		cp.Runtime.Transport = extsdk.TransportStreamableHTTP
		if ep != "" {
			cp.Runtime.Endpoint = ep
		}
	case string(extsdk.TransportReverseWS):
		cp.Runtime.Transport = extsdk.TransportReverseWS
		if ep != "" {
			cp.Runtime.Endpoint = ep
		}
	case "":
		if ep != "" && (cp.Runtime.Transport != extsdk.TransportUnixSocket || strings.HasPrefix(strings.ToLower(ep), "unix://")) {
			cp.Runtime.Endpoint = ep
		}
	}
	return &cp
}

// ExtractSpaceKeysFromEvent extracts candidate space_id and space_slug identifiers from a DomainEvent.
func ExtractSpaceKeysFromEvent(evt *extsdk.DomainEvent) (spaceID, spaceSlug string) {
	if evt == nil {
		return "", ""
	}
	if len(evt.Data) > 0 {
		var payload struct {
			SpaceID   string `json:"space_id"`
			SpaceSlug string `json:"space_slug"`
		}
		if err := json.Unmarshal(evt.Data, &payload); err == nil {
			spaceID = strings.TrimSpace(payload.SpaceID)
			spaceSlug = strings.TrimSpace(payload.SpaceSlug)
		}
	}
	if spaceSlug == "" && strings.HasPrefix(evt.Subject, "fdb://") {
		if parsed, err := extsdk.ParseURI(evt.Subject); err == nil {
			spaceSlug = strings.TrimSpace(parsed.Space)
		}
	}
	if spaceID == "" && strings.TrimSpace(evt.Subject) != "" && !strings.Contains(evt.Subject, "://") {
		spaceID = strings.TrimSpace(evt.Subject)
	}
	return spaceID, spaceSlug
}
