package suitekit

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
)

//go:embed ui/tone.css ui/suite-bridge.js
var sharedUIAssets embed.FS

const (
	// CapabilityHTTPAssets matches fdbase L2-03 wire.CapabilityHTTPAssets so /apps/<slug>/* mounts automatically.
	CapabilityHTTPAssets = "http.assets"
	// CapabilityUIAssets is the secondary capability tag recognized by fdbase L2-03 static asset proxy.
	CapabilityUIAssets = "ui.assets"

	// StaticAssetCSP mirrors fdbase's strict L2-03 Content-Security-Policy for sandboxed /apps/<slug>/* UIs,
	// allowing local blob: media playback without relaxing script/connect/frame isolation.
	StaticAssetCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; media-src 'self' blob:; font-src 'self' data:; connect-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'; sandbox allow-scripts allow-forms"
)

func buildTransparentHeaders(extraHeaders map[string]string, contentType string) map[string]string {
	hdrs := make(map[string]string, len(extraHeaders)+2)
	for k, v := range extraHeaders {
		hdrs[k] = v
	}
	if contentType != "" {
		hdrs["Content-Type"] = contentType
	}
	hdrs["X-Content-Type-Options"] = "nosniff"
	return hdrs
}

// TextResponse builds a wireclient.HTTPInvokeResult carrying a native L2-03 UTF-8 text payload
// (such as HTML, CSS, JS, SVG, SSE, or text/calendar .ics) via extsdk v0.10.0 wireclient.TextResponse.
func TextResponse(status int, contentType string, extraHeaders map[string]string, body string) wireclient.HTTPInvokeResult {
	ct := strings.TrimSpace(contentType)
	res := wireclient.TextResponse(status, ct, body)
	res.Headers = buildTransparentHeaders(extraHeaders, ct)
	return res
}

// BinaryResponse builds a wireclient.HTTPInvokeResult carrying a native L2-03 base64 binary payload
// via extsdk v0.10.0 wireclient.BinaryResponse.
func BinaryResponse(status int, contentType string, extraHeaders map[string]string, body []byte) wireclient.HTTPInvokeResult {
	ct := strings.TrimSpace(contentType)
	res := wireclient.BinaryResponse(status, ct, body)
	res.Headers = buildTransparentHeaders(extraHeaders, ct)
	return res
}

// DecodeTransparentBody extracts the raw bytes from a wireclient.HTTPInvokeResult,
// supporting native extsdk v0.10.0 BodyText / BodyBase64 fields as well as raw JSON Body.
func DecodeTransparentBody(res wireclient.HTTPInvokeResult) ([]byte, error) {
	if res.BodyText != "" {
		return []byte(res.BodyText), nil
	}
	if res.BodyBase64 != "" {
		b, err := base64.StdEncoding.DecodeString(res.BodyBase64)
		if err != nil {
			return nil, fmt.Errorf("decode transparent base64 body: %w", err)
		}
		return b, nil
	}
	if len(bytes.TrimSpace(res.Body)) == 0 {
		return nil, nil
	}
	return res.Body, nil
}

// ServeStaticAsset serves read-only embedded static UI assets for /apps/<slug>/* (and /ui/assets/*)
// over ext/wire v2 http.invoke with strict GET/HEAD enforcement, path-traversal blocking, ETag/304
// caching, and L2-03 CSP security headers.
//
// It returns (result, true) whenever req.Path targets the plugin's static UI namespace, and (_, false)
// when the request should fall through to the plugin's JSON API routes.
func ServeStaticAsset(slug string, pluginFS fs.FS, req wireclient.HTTPInvokeParams) (wireclient.HTTPInvokeResult, bool) {
	relAsset, matched, valid := resolveStaticAssetRelPath(slug, req.Path)
	if !matched {
		return wireclient.HTTPInvokeResult{}, false
	}

	secHeaders := map[string]string{
		"X-Content-Type-Options":  "nosniff",
		"X-Frame-Options":         "SAMEORIGIN",
		"Referrer-Policy":         "no-referrer",
		"Content-Security-Policy": StaticAssetCSP,
	}

	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method != http.MethodGet && method != http.MethodHead {
		secHeaders["Allow"] = "GET, HEAD"
		return wireclient.HTTPInvokeResult{
			StatusCode: http.StatusMethodNotAllowed,
			Headers:    mergeHeaders(secHeaders, map[string]string{"Content-Type": "application/json"}),
			Body:       json.RawMessage(`{"error":{"code":"method_not_allowed","message":"static assets only allow GET and HEAD"}}`),
		}, true
	}

	if !valid {
		return wireclient.HTTPInvokeResult{
			StatusCode: http.StatusBadRequest,
			Headers:    mergeHeaders(secHeaders, map[string]string{"Content-Type": "application/json"}),
			Body:       json.RawMessage(`{"error":{"code":"invalid_path","message":"invalid or forbidden static asset path"}}`),
		}, true
	}

	data, ok := readStaticAssetFile(pluginFS, relAsset)
	if !ok {
		return wireclient.HTTPInvokeResult{
			StatusCode: http.StatusNotFound,
			Headers:    mergeHeaders(secHeaders, map[string]string{"Content-Type": "application/json"}),
			Body:       json.RawMessage(`{"error":{"code":"not_found","message":"static asset not found"}}`),
		}, true
	}

	ct, isText := inferAssetContentType(relAsset)
	if ct == "" {
		return wireclient.HTTPInvokeResult{
			StatusCode: http.StatusNotFound,
			Headers:    mergeHeaders(secHeaders, map[string]string{"Content-Type": "application/json"}),
			Body:       json.RawMessage(`{"error":{"code":"unsupported_media_type","message":"asset type not allowlisted"}}`),
		}, true
	}

	sum := sha256.Sum256(data)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	cacheControl := "public, max-age=300"
	if strings.HasPrefix(ct, "text/html") {
		cacheControl = "no-cache"
	}

	hdrs := mergeHeaders(secHeaders, map[string]string{
		"Content-Type":  ct,
		"ETag":          etag,
		"Cache-Control": cacheControl,
	})

	if inm := strings.TrimSpace(lookupHeaderFold(req.Headers, "If-None-Match")); inm != "" && etagMatches(inm, etag) {
		return wireclient.HTTPInvokeResult{
			StatusCode: http.StatusNotModified,
			Headers:    hdrs,
		}, true
	}

	if method == http.MethodHead {
		return wireclient.HTTPInvokeResult{
			StatusCode: http.StatusOK,
			Headers:    hdrs,
		}, true
	}

	if isText {
		return TextResponse(http.StatusOK, ct, hdrs, string(data)), true
	}
	return BinaryResponse(http.StatusOK, ct, hdrs, data), true
}

func resolveStaticAssetRelPath(slug, rawPath string) (rel string, matched bool, valid bool) {
	appPrefix := "/apps/" + slug
	const altPrefix = "/ui/assets"

	var tail string
	switch {
	case rawPath == appPrefix || strings.HasPrefix(rawPath, appPrefix+"/"):
		matched = true
		tail = strings.TrimPrefix(rawPath, appPrefix)
	case rawPath == altPrefix || strings.HasPrefix(rawPath, altPrefix+"/"):
		matched = true
		tail = strings.TrimPrefix(rawPath, altPrefix)
	default:
		return "", false, false
	}

	if hasUnsafeAssetPath(rawPath) {
		return "", true, false
	}
	if tail == "" || tail == "/" {
		return "index.html", true, true
	}
	if strings.Contains(tail, "//") {
		return "", true, false
	}
	trimmed := strings.TrimPrefix(tail, "/")
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", true, false
		}
	}
	cleaned := path.Clean("/" + trimmed)
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "" || cleaned == "." || strings.HasPrefix(cleaned, "..") {
		return "", true, false
	}
	return cleaned, true, true
}

func hasUnsafeAssetPath(rawPath string) bool {
	if rawPath == "" {
		return true
	}
	for i := 0; i < len(rawPath); i++ {
		c := rawPath[i]
		if c <= 0x20 || c >= 0x7f || c == '\\' || c == '?' || c == '#' {
			return true
		}
	}
	low := strings.ToLower(rawPath)
	if strings.Contains(low, "..") ||
		strings.Contains(low, "%2e") ||
		strings.Contains(low, "%2f") ||
		strings.Contains(low, "%5c") ||
		strings.Contains(low, "%00") ||
		strings.Contains(low, "%0a") ||
		strings.Contains(low, "%0d") {
		return true
	}
	cur := rawPath
	for i := 0; i < 3; i++ {
		next, err := url.PathUnescape(cur)
		if err != nil {
			return true
		}
		if next == cur {
			break
		}
		lowNext := strings.ToLower(next)
		if strings.Contains(lowNext, "..") || strings.Contains(lowNext, "\\") || strings.Contains(lowNext, "//") ||
			strings.Contains(lowNext, "%2e") || strings.Contains(lowNext, "%2f") || strings.Contains(lowNext, "%5c") || strings.Contains(lowNext, "%00") {
			return true
		}
		cur = next
	}
	return false
}

func readStaticAssetFile(pluginFS fs.FS, rel string) ([]byte, bool) {
	if pluginFS != nil {
		if b, err := fs.ReadFile(pluginFS, rel); err == nil {
			return b, true
		}
		if b, err := fs.ReadFile(pluginFS, path.Join("ui", rel)); err == nil {
			return b, true
		}
	}
	if b, err := fs.ReadFile(sharedUIAssets, path.Join("ui", rel)); err == nil {
		return b, true
	}
	return nil, false
}

func inferAssetContentType(rel string) (contentType string, isText bool) {
	switch strings.ToLower(path.Ext(rel)) {
	case ".html", ".htm":
		return "text/html; charset=utf-8", true
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8", true
	case ".css":
		return "text/css; charset=utf-8", true
	case ".svg":
		return "image/svg+xml", true
	case ".json":
		return "application/json", true
	case ".txt":
		return "text/plain; charset=utf-8", true
	case ".png":
		return "image/png", false
	case ".jpg", ".jpeg":
		return "image/jpeg", false
	case ".webp":
		return "image/webp", false
	case ".gif":
		return "image/gif", false
	case ".ico":
		return "image/x-icon", false
	case ".woff2":
		return "font/woff2", false
	default:
		return "", false
	}
}

func etagMatches(headerVal, etag string) bool {
	for _, part := range strings.Split(headerVal, ",") {
		p := strings.TrimSpace(part)
		if p == "*" || p == etag || strings.TrimPrefix(p, "W/") == etag {
			return true
		}
	}
	return false
}

func lookupHeaderFold(hdrs map[string]string, key string) string {
	for k, v := range hdrs {
		if strings.EqualFold(strings.TrimSpace(k), key) {
			return v
		}
	}
	return ""
}

func mergeHeaders(base, extra map[string]string) map[string]string {
	out := make(map[string]string, len(base)+len(extra))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}
