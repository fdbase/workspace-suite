package meetings

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

const (
	ScopedTicketContract = "scoped-ticket/vfs-stream/v1"
	vfsStreamPathPrefix  = "/api/v1/ext/vfs-stream/"
)

// ScopedTicketRequest is the plugin-to-host request for DECISIONS #26
// POST /api/v1/spaces/{slug}/files/scoped-ticket.
type ScopedTicketRequest struct {
	SpaceSlug   string            `json:"space_slug"`
	RelPath     string            `json:"rel_path"`
	PluginID    string            `json:"plugin_id"`
	Mode        string            `json:"mode"` // "read" | "write"
	TTLSeconds  int               `json:"ttl_seconds,omitempty"`
	AuthHeaders map[string]string `json:"-"`
}

// HostScopedFileTicketResponse mirrors host POST /api/v1/spaces/{slug}/files/scoped-ticket response.
type HostScopedFileTicketResponse struct {
	Ticket           string    `json:"ticket"`
	ExpiresAt        time.Time `json:"expires_at"`
	Mode             string    `json:"mode"`
	SpaceSlug        string    `json:"space_slug"`
	RelPath          string    `json:"rel_path"`
	PluginID         string    `json:"plugin_id"`
	SHA256           string    `json:"sha256,omitempty"`
	SizeBytes        int64     `json:"size_bytes,omitempty"`
	MimeType         string    `json:"mime_type,omitempty"`
	StreamURL        string    `json:"stream_url"`
	PreviewStreamURL string    `json:"preview_stream_url,omitempty"`
	PreviewUploadURL string    `json:"preview_upload_url,omitempty"`
}

// IssuedAudioTicket wraps a host-issued DECISIONS #26 scoped-ticket and zero-Base64 wire AttachmentRef.
type IssuedAudioTicket struct {
	Contract         string                   `json:"contract"`
	MeetingID        string                   `json:"meeting_id"`
	Operation        string                   `json:"operation"`
	Ticket           string                   `json:"ticket"`
	Mode             string                   `json:"mode"`
	SpaceSlug        string                   `json:"space_slug"`
	RelPath          string                   `json:"rel_path"`
	PluginID         string                   `json:"plugin_id"`
	SHA256           string                   `json:"sha256,omitempty"`
	SizeBytes        int64                    `json:"size_bytes,omitempty"`
	MimeType         string                   `json:"mime_type,omitempty"`
	StreamURL        string                   `json:"stream_url"`
	PreviewStreamURL string                   `json:"preview_stream_url,omitempty"`
	PreviewUploadURL string                   `json:"preview_upload_url,omitempty"`
	ExpiresAt        time.Time                `json:"expires_at"`
	Attachment       wireclient.AttachmentRef `json:"attachment"`
}

// HostScopedTicketClient talks to fdbased's DECISIONS #26 scoped-ticket and vfs-stream endpoints.
type HostScopedTicketClient interface {
	IssueScopedTicket(ctx context.Context, req ScopedTicketRequest) (*HostScopedFileTicketResponse, error)
	DownloadVFSStream(ctx context.Context, streamURL string, maxBytes int64) ([]byte, string, error)
	UploadVFSStream(ctx context.Context, streamURL, mimeType, expectedSHA256 string, data []byte) (map[string]any, error)
}

// HTTPScopedTicketClient is the default HostScopedTicketClient backed by host HTTP API.
type HTTPScopedTicketClient struct {
	BaseURL    string
	Token      string
	HTTPClient *http.Client
}

func newSafeHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return fmt.Errorf("%w: HTTP redirects are disallowed", ErrUnsafeServiceURL)
		},
	}
}

func (c *HTTPScopedTicketClient) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return newSafeHTTPClient(60 * time.Second)
}

func (c *HTTPScopedTicketClient) baseOrigin() (string, error) {
	base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if base == "" {
		return "", fmt.Errorf("%w: host base URL is not configured", ErrHostTicketUnavailable)
	}
	if _, err := suitekit.ValidateHTTPServiceURL(base, "vfs_base_url"); err != nil {
		return "", fmt.Errorf("%w: %v", ErrUnsafeServiceURL, err)
	}
	return base, nil
}

// IssueScopedTicket calls host POST /api/v1/spaces/{slug}/files/scoped-ticket.
func (c *HTTPScopedTicketClient) IssueScopedTicket(ctx context.Context, req ScopedTicketRequest) (*HostScopedFileTicketResponse, error) {
	base, err := c.baseOrigin()
	if err != nil {
		return nil, err
	}
	slug := strings.TrimSpace(req.SpaceSlug)
	if slug == "" || strings.ContainsAny(slug, "/\\ \t\r\n") || strings.Contains(slug, "..") {
		return nil, fmt.Errorf("%w: invalid space_slug %q", ErrInvalidInput, req.SpaceSlug)
	}
	relPath, err := sanitizeRelPath(req.RelPath)
	if err != nil {
		return nil, err
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "read" && mode != "write" {
		return nil, fmt.Errorf("%w: scoped-ticket mode must be read or write", ErrInvalidInput)
	}
	pluginID := strings.TrimSpace(req.PluginID)
	if pluginID == "" {
		pluginID = DefaultSlug
	}
	ttl := req.TTLSeconds
	if ttl < int(MinTicketTTL.Seconds()) {
		ttl = int(DefaultTicketTTL.Seconds())
	}
	if ttl > int(MaxTicketTTL.Seconds()) {
		ttl = int(MaxTicketTTL.Seconds())
	}

	payload, err := json.Marshal(map[string]any{
		"rel_path":    relPath,
		"plugin_id":   pluginID,
		"mode":        mode,
		"ttl_seconds": ttl,
	})
	if err != nil {
		return nil, err
	}

	endpoint := fmt.Sprintf("%s/api/v1/spaces/%s/files/scoped-ticket", base, url.PathEscape(slug))
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	applyHostAuthHeaders(httpReq, req.AuthHeaders, c.Token)

	resp, err := c.httpClient().Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("%w: request host scoped-ticket failed: %v", ErrHostTicketUnavailable, err)
	}
	defer resp.Body.Close()

	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("%w: read host scoped-ticket response: %v", ErrHostTicketUnavailable, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(rawBody))
		if len(msg) > 400 {
			msg = msg[:400]
		}
		if resp.StatusCode == http.StatusForbidden {
			return nil, fmt.Errorf("%w: host scoped-ticket denied (%d): %s", ErrForbidden, resp.StatusCode, msg)
		}
		if resp.StatusCode == http.StatusUnauthorized {
			return nil, fmt.Errorf("%w: host scoped-ticket unauthorized (%d): %s", ErrUnauthorized, resp.StatusCode, msg)
		}
		if resp.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w: host file not found (%d): %s", ErrNotFound, resp.StatusCode, msg)
		}
		return nil, fmt.Errorf("%w: host scoped-ticket HTTP %d: %s", ErrHostTicketUnavailable, resp.StatusCode, msg)
	}

	var out HostScopedFileTicketResponse
	if err := json.Unmarshal(rawBody, &out); err != nil {
		return nil, fmt.Errorf("%w: decode host scoped-ticket response: %v", ErrHostTicketUnavailable, err)
	}
	if err := validateHostScopedTicketResponse(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DownloadVFSStream streams raw bytes from host GET /api/v1/ext/vfs-stream/{ticket}.
func (c *HTTPScopedTicketClient) DownloadVFSStream(ctx context.Context, streamURL string, maxBytes int64) ([]byte, string, error) {
	targetURL, err := c.resolveVFSStreamURL(streamURL)
	if err != nil {
		return nil, "", err
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxAudioBytes
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, "", err
	}
	if tok := strings.TrimSpace(c.Token); tok != "" {
		httpReq.Header.Set(wireclient.HeaderPluginToken, tok)
	}

	resp, err := c.httpClient().Do(httpReq)
	if err != nil {
		return nil, "", fmt.Errorf("%w: download vfs-stream: %v", ErrHostTicketUnavailable, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode == http.StatusUnauthorized {
			return nil, "", fmt.Errorf("%w: vfs-stream ticket rejected (%d): %s", ErrUnauthorized, resp.StatusCode, strings.TrimSpace(string(msg)))
		}
		if resp.StatusCode == http.StatusForbidden {
			return nil, "", fmt.Errorf("%w: vfs-stream forbidden (%d): %s", ErrForbidden, resp.StatusCode, strings.TrimSpace(string(msg)))
		}
		if resp.StatusCode == http.StatusNotFound {
			return nil, "", fmt.Errorf("%w: vfs-stream file not found", ErrNotFound)
		}
		return nil, "", fmt.Errorf("%w: vfs-stream HTTP %d: %s", ErrHostTicketUnavailable, resp.StatusCode, strings.TrimSpace(string(msg)))
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("read vfs-stream body: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, "", fmt.Errorf("%w: vfs-stream payload exceeds maximum size %d bytes", ErrInvalidInput, maxBytes)
	}
	return data, strings.TrimSpace(resp.Header.Get("Content-Type")), nil
}

// UploadVFSStream streams raw bytes to host PUT /api/v1/ext/vfs-stream/{ticket}.
func (c *HTTPScopedTicketClient) UploadVFSStream(ctx context.Context, streamURL, mimeType, expectedSHA256 string, data []byte) (map[string]any, error) {
	targetURL, err := c.resolveVFSStreamURL(streamURL)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPut, targetURL, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(mimeType) == "" {
		mimeType = "application/octet-stream"
	}
	httpReq.Header.Set("Content-Type", mimeType)
	if sha := strings.TrimSpace(expectedSHA256); sha != "" {
		httpReq.Header.Set("X-Expected-SHA256", sha)
	}
	if tok := strings.TrimSpace(c.Token); tok != "" {
		httpReq.Header.Set(wireclient.HeaderPluginToken, tok)
	}

	resp, err := c.httpClient().Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("%w: upload vfs-stream: %v", ErrHostTicketUnavailable, err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%w: upload vfs-stream HTTP %d: %s", ErrHostTicketUnavailable, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var meta map[string]any
	_ = json.Unmarshal(body, &meta)
	return meta, nil
}

func validateVFSStreamTicketSegment(seg string) error {
	if seg == "" || seg == "." || seg == ".." {
		return fmt.Errorf("%w: invalid vfs-stream ticket path segment", ErrInvalidInput)
	}
	if strings.ContainsAny(seg, "/\\?#% \t\r\n") || strings.ContainsRune(seg, '\x00') {
		return fmt.Errorf("%w: invalid characters in vfs-stream ticket path", ErrInvalidInput)
	}
	return nil
}

func (c *HTTPScopedTicketClient) resolveVFSStreamURL(raw string) (string, error) {
	base, err := c.baseOrigin()
	if err != nil {
		return "", err
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("%w: stream_url is required", ErrInvalidInput)
	}
	if strings.HasPrefix(s, vfsStreamPathPrefix) {
		ticketPart := strings.TrimPrefix(s, vfsStreamPathPrefix)
		if err := validateVFSStreamTicketSegment(ticketPart); err != nil {
			return "", err
		}
		return base + vfsStreamPathPrefix + ticketPart, nil
	}
	parsedTarget, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("%w: invalid stream_url: %v", ErrInvalidInput, err)
	}
	if parsedTarget.User != nil {
		return "", fmt.Errorf("%w: stream_url must not contain userinfo", ErrUnsafeServiceURL)
	}
	if parsedTarget.RawQuery != "" || parsedTarget.Fragment != "" {
		return "", fmt.Errorf("%w: stream_url must not contain query or fragment", ErrInvalidInput)
	}
	parsedBase, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(parsedTarget.Scheme, parsedBase.Scheme) || !strings.EqualFold(parsedTarget.Host, parsedBase.Host) {
		return "", fmt.Errorf("%w: stream_url host must match configured host origin", ErrUnsafeServiceURL)
	}
	escapedPath := parsedTarget.EscapedPath()
	if !strings.HasPrefix(escapedPath, vfsStreamPathPrefix) || !strings.HasPrefix(parsedTarget.Path, vfsStreamPathPrefix) {
		return "", fmt.Errorf("%w: stream_url path must start with %s", ErrInvalidInput, vfsStreamPathPrefix)
	}
	ticketPart := strings.TrimPrefix(escapedPath, vfsStreamPathPrefix)
	if err := validateVFSStreamTicketSegment(ticketPart); err != nil {
		return "", err
	}
	return base + vfsStreamPathPrefix + ticketPart, nil
}

func validateHostScopedTicketResponse(resp *HostScopedFileTicketResponse) error {
	if resp == nil {
		return fmt.Errorf("%w: empty scoped-ticket response", ErrHostTicketUnavailable)
	}
	resp.Ticket = strings.TrimSpace(resp.Ticket)
	resp.StreamURL = strings.TrimSpace(resp.StreamURL)
	if resp.Ticket == "" {
		return fmt.Errorf("%w: host returned empty ticket", ErrHostTicketUnavailable)
	}
	if resp.StreamURL == "" {
		resp.StreamURL = vfsStreamPathPrefix + resp.Ticket
	}
	if !strings.HasPrefix(resp.StreamURL, vfsStreamPathPrefix) {
		u, err := url.Parse(resp.StreamURL)
		if err != nil || !strings.HasPrefix(u.Path, vfsStreamPathPrefix) {
			return fmt.Errorf("%w: host returned non-canonical stream_url %q (expected %s<ticket>)", ErrHostTicketUnavailable, resp.StreamURL, vfsStreamPathPrefix)
		}
	}
	return nil
}

func sanitizeRelPath(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("%w: rel_path is required", ErrInvalidInput)
	}
	if strings.ContainsRune(s, '\x00') || strings.Contains(s, "\\") || strings.HasPrefix(s, "/") {
		return "", fmt.Errorf("%w: invalid rel_path %q", ErrInvalidInput, raw)
	}
	cleaned := path.Clean(s)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
		return "", fmt.Errorf("%w: path traversal in rel_path %q", ErrInvalidInput, raw)
	}
	return cleaned, nil
}

func applyHostAuthHeaders(req *http.Request, forwarded map[string]string, fallbackToken string) {
	hasAuth := false
	for k, v := range forwarded {
		lk := strings.ToLower(strings.TrimSpace(k))
		tv := strings.TrimSpace(v)
		if tv == "" {
			continue
		}
		switch lk {
		case "authorization":
			req.Header.Set("Authorization", tv)
			hasAuth = true
		case "cookie":
			req.Header.Set("Cookie", tv)
			hasAuth = true
		case strings.ToLower(wireclient.HeaderPluginToken):
			req.Header.Set(wireclient.HeaderPluginToken, tv)
		}
	}
	if tok := strings.TrimSpace(fallbackToken); tok != "" {
		if req.Header.Get(wireclient.HeaderPluginToken) == "" {
			req.Header.Set(wireclient.HeaderPluginToken, tok)
		}
		if !hasAuth {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}
}

// HostPushClient pushes meeting action items to host business tables or projects.
type HostPushClient interface {
	PushToTable(ctx context.Context, tableID string, rowData map[string]any, cellSources map[string]CellProvenance, authHeaders map[string]string) (recordID string, err error)
	PushToProject(ctx context.Context, projectID, targetURI, note string, authHeaders map[string]string) (linkID string, err error)
}

// HTTPHostPushClient calls host /api/v1/tables/{id}/records and workspace-projects links endpoint.
type HTTPHostPushClient struct {
	BaseURL    string
	Token      string
	HTTPClient *http.Client
}

func (c *HTTPHostPushClient) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return newSafeHTTPClient(20 * time.Second)
}

func (c *HTTPHostPushClient) PushToTable(ctx context.Context, tableID string, rowData map[string]any, cellSources map[string]CellProvenance, authHeaders map[string]string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if base == "" {
		return "", fmt.Errorf("%w: host base URL not configured", ErrHostPushUnavailable)
	}
	if _, err := suitekit.ValidateHTTPServiceURL(base, "vfs_base_url"); err != nil {
		return "", fmt.Errorf("%w: %v", ErrUnsafeServiceURL, err)
	}
	tid := strings.TrimSpace(tableID)
	if !suitekit.IsUUID(tid) {
		return "", fmt.Errorf("%w: invalid target table_id %q", ErrInvalidInput, tableID)
	}
	payload, err := json.Marshal(map[string]any{
		"data":         rowData,
		"cell_sources": cellSources,
	})
	if err != nil {
		return "", err
	}
	endpoint := fmt.Sprintf("%s/api/v1/tables/%s/records", base, url.PathEscape(tid))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	applyHostAuthHeaders(req, authHeaders, c.Token)

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: push to table failed: %v", ErrHostPushUnavailable, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode == http.StatusForbidden {
			return "", fmt.Errorf("%w: table push forbidden: %s", ErrForbidden, strings.TrimSpace(string(body)))
		}
		if resp.StatusCode == http.StatusNotFound {
			return "", fmt.Errorf("%w: target table not found", ErrNotFound)
		}
		return "", fmt.Errorf("%w: push to table HTTP %d: %s", ErrHostPushUnavailable, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		ID     string `json:"id"`
		Record struct {
			ID string `json:"id"`
		} `json:"record"`
	}
	_ = json.Unmarshal(body, &out)
	if out.ID != "" {
		return out.ID, nil
	}
	return out.Record.ID, nil
}

func (c *HTTPHostPushClient) PushToProject(ctx context.Context, projectID, targetURI, note string, authHeaders map[string]string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if base == "" {
		return "", fmt.Errorf("%w: host base URL not configured", ErrHostPushUnavailable)
	}
	if _, err := suitekit.ValidateHTTPServiceURL(base, "vfs_base_url"); err != nil {
		return "", fmt.Errorf("%w: %v", ErrUnsafeServiceURL, err)
	}
	pid := strings.TrimSpace(projectID)
	if !suitekit.IsUUID(pid) {
		return "", fmt.Errorf("%w: invalid target project_id %q", ErrInvalidInput, projectID)
	}
	payload, err := json.Marshal(map[string]any{
		"target_uri": targetURI,
		"relation":   "source",
		"note":       note,
	})
	if err != nil {
		return "", err
	}
	endpoint := fmt.Sprintf("%s/api/v1/ext/routes/workspace-projects/projects/%s/links", base, url.PathEscape(pid))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	applyHostAuthHeaders(req, authHeaders, c.Token)

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: push to project failed: %v", ErrHostPushUnavailable, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode == http.StatusForbidden {
			return "", fmt.Errorf("%w: project push forbidden: %s", ErrForbidden, strings.TrimSpace(string(body)))
		}
		if resp.StatusCode == http.StatusNotFound {
			return "", fmt.Errorf("%w: target project not found", ErrNotFound)
		}
		return "", fmt.Errorf("%w: push to project HTTP %d: %s", ErrHostPushUnavailable, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &out)
	return out.ID, nil
}
