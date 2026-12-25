package hubchat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

// HeadlessRunRequest is dispatched to the core fdbased Headless Agent Run API (`POST /api/v1/agent/runs`).
// It carries both the canonical host CreateAgentRunInput fields and DECISIONS #20 audit scope fields.
type HeadlessRunRequest struct {
	SpaceID                string   `json:"space_id,omitempty"`
	SpaceSlug              string   `json:"space_slug,omitempty"`
	ConversationID         string   `json:"conversation_id,omitempty"`
	Prompt                 string   `json:"prompt"`
	Engine                 string   `json:"engine,omitempty"`
	ModelAlias             string   `json:"model_alias,omitempty"`
	Mode                   string   `json:"mode,omitempty"`
	BillingMode            string   `json:"billing_mode,omitempty"`
	AgentProfileID         string   `json:"agent_profile_id,omitempty"`
	AgentSlug              string   `json:"agent_slug,omitempty"`
	ParentRunID            string   `json:"parent_run_id,omitempty"`
	ThreadRootMessageID    *int64   `json:"thread_root_message_id,omitempty"`
	ApprovalMode           string   `json:"approval_mode,omitempty"`
	Wait                   bool     `json:"wait,omitempty"`
	TimeoutSeconds         int      `json:"timeout_seconds,omitempty"`
	TriggeredByUserID      string   `json:"triggered_by_user_id,omitempty"`
	ConversationVisibility string   `json:"conversation_visibility"`
	EffectivePrincipals    []string `json:"effective_principals"`
	GuardPolicy            string   `json:"guard_policy"`
}

// HeadlessRunResponse is returned by fdbased Headless Agent Run API.
type HeadlessRunResponse struct {
	RunID      string `json:"run_id"`
	Status     string `json:"status"`
	Summary    string `json:"summary,omitempty"`
	Output     string `json:"output,omitempty"`
	TimedOut   bool   `json:"timed_out,omitempty"`
	LeaseEpoch int64  `json:"lease_epoch,omitempty"`
	Error      string `json:"error,omitempty"`
}

// HeadlessRunSummary represents a run item from GET /api/v1/agent/runs or local run-linked messages.
type HeadlessRunSummary struct {
	RunID          string `json:"run_id"`
	ConversationID string `json:"conversation_id,omitempty"`
	SpaceID        string `json:"space_id,omitempty"`
	Engine         string `json:"engine,omitempty"`
	ModelAlias     string `json:"model_alias,omitempty"`
	Status         string `json:"status"`
	Output         string `json:"output,omitempty"`
	Error          string `json:"error,omitempty"`
	CreatedAt      string `json:"created_at,omitempty"`
}

// HeadlessRunClient abstracts calls to core fdbased Headless Agent Run API
// so workspace-hub-chat remains 100% decoupled from core agent_runs tables.
type HeadlessRunClient interface {
	StartRun(ctx context.Context, req HeadlessRunRequest) (*HeadlessRunResponse, error)
}

// HeadlessRunController is an optional extended interface implemented by HTTPHeadlessRunClient
// for querying and canceling host `/api/v1/agent/runs/{run_id}` runs.
type HeadlessRunController interface {
	HeadlessRunClient
	GetRun(ctx context.Context, runID string) (*HeadlessRunResponse, error)
	CancelRun(ctx context.Context, runID, reason string) error
	ListRuns(ctx context.Context, spaceID, spaceSlug, conversationID string) ([]HeadlessRunSummary, error)
}

// HTTPHeadlessRunClient calls core fdbased `/api/v1/agent/runs` endpoints over HTTP.
type HTTPHeadlessRunClient struct {
	BaseURL    string
	Token      string
	HTTPClient *http.Client
}

func (c *HTTPHeadlessRunClient) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: 60 * time.Second}
}

func (c *HTTPHeadlessRunClient) applyAuthHeaders(req *http.Request) {
	if tok := strings.TrimSpace(c.Token); tok != "" {
		req.Header.Set(wireclient.HeaderPluginToken, tok)
		if req.Header.Get("Authorization") == "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}
}

// StartRun submits a headless inference request to POST <BaseURL>/api/v1/agent/runs.
// It decodes both canonical fdbased StartRunResult (`{"run":{"id":...,"status":...},"output":...}`)
// and flat mock payloads (`{"run_id":...,"status":...,"summary":...}`).
func (c *HTTPHeadlessRunClient) StartRun(ctx context.Context, req HeadlessRunRequest) (*HeadlessRunResponse, error) {
	if strings.TrimSpace(req.Mode) == "" {
		req.Mode = "execute"
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	endpoint := strings.TrimRight(c.BaseURL, "/") + "/api/v1/agent/runs"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	c.applyAuthHeaders(httpReq)

	resp, err := c.httpClient().Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("invoke headless agent run API: %w", err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("headless agent run API returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return decodeHeadlessRunResponse(respBody)
}

// GetRun queries GET <BaseURL>/api/v1/agent/runs/{run_id}.
func (c *HTTPHeadlessRunClient) GetRun(ctx context.Context, runID string) (*HeadlessRunResponse, error) {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil, fmt.Errorf("%w: run_id is required", ErrInvalidInput)
	}
	endpoint := strings.TrimRight(c.BaseURL, "/") + "/api/v1/agent/runs/" + url.PathEscape(runID)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	c.applyAuthHeaders(httpReq)

	resp, err := c.httpClient().Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("get headless agent run: %w", err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("get headless agent run returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return decodeHeadlessRunResponse(respBody)
}

// CancelRun invokes POST <BaseURL>/api/v1/agent/runs/{run_id}/cancel.
func (c *HTTPHeadlessRunClient) CancelRun(ctx context.Context, runID, reason string) error {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil
	}
	if strings.TrimSpace(reason) == "" {
		reason = "user_canceled"
	}
	body, _ := json.Marshal(map[string]string{"reason": reason})
	endpoint := strings.TrimRight(c.BaseURL, "/") + "/api/v1/agent/runs/" + url.PathEscape(runID) + "/cancel"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	c.applyAuthHeaders(httpReq)

	resp, err := c.httpClient().Do(httpReq)
	if err != nil {
		return fmt.Errorf("cancel headless agent run: %w", err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("cancel headless agent run returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return nil
}

// ListRuns invokes GET <BaseURL>/api/v1/agent/runs scoped to a space and conversation.
func (c *HTTPHeadlessRunClient) ListRuns(ctx context.Context, spaceID, spaceSlug, conversationID string) ([]HeadlessRunSummary, error) {
	q := url.Values{}
	if strings.TrimSpace(spaceID) != "" {
		q.Set("space_id", strings.TrimSpace(spaceID))
	}
	if strings.TrimSpace(spaceSlug) != "" {
		q.Set("space_slug", strings.TrimSpace(spaceSlug))
	}
	if strings.TrimSpace(conversationID) != "" {
		q.Set("conversation_id", strings.TrimSpace(conversationID))
	}
	endpoint := strings.TrimRight(c.BaseURL, "/") + "/api/v1/agent/runs"
	if encoded := q.Encode(); encoded != "" {
		endpoint += "?" + encoded
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	c.applyAuthHeaders(httpReq)

	resp, err := c.httpClient().Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("list headless agent runs: %w", err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("list headless agent runs returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var raw struct {
		Items []struct {
			ID             string `json:"id"`
			RunID          string `json:"run_id"`
			ConversationID string `json:"conversation_id"`
			SpaceID        string `json:"space_id"`
			Engine         string `json:"engine"`
			ModelAlias     string `json:"model_alias"`
			Status         string `json:"status"`
			Error          string `json:"error"`
			CreatedAt      string `json:"created_at"`
		} `json:"items"`
	}
	if err := json.Unmarshal(respBody, &raw); err != nil {
		return nil, fmt.Errorf("decode headless runs list: %w", err)
	}
	out := make([]HeadlessRunSummary, 0, len(raw.Items))
	for _, it := range raw.Items {
		rid := strings.TrimSpace(it.ID)
		if rid == "" {
			rid = strings.TrimSpace(it.RunID)
		}
		out = append(out, HeadlessRunSummary{
			RunID:          rid,
			ConversationID: it.ConversationID,
			SpaceID:        it.SpaceID,
			Engine:         it.Engine,
			ModelAlias:     it.ModelAlias,
			Status:         it.Status,
			Error:          it.Error,
			CreatedAt:      it.CreatedAt,
		})
	}
	return out, nil
}

func decodeHeadlessRunResponse(respBody []byte) (*HeadlessRunResponse, error) {
	var raw struct {
		RunID      string `json:"run_id"`
		Status     string `json:"status"`
		Summary    string `json:"summary"`
		Output     string `json:"output"`
		TimedOut   bool   `json:"timed_out"`
		LeaseEpoch int64  `json:"lease_epoch"`
		Error      string `json:"error"`
		Run        *struct {
			ID     string `json:"id"`
			Status string `json:"status"`
			Error  string `json:"error"`
		} `json:"run"`
	}
	if err := json.Unmarshal(respBody, &raw); err != nil {
		return nil, fmt.Errorf("decode headless run response: %w", err)
	}
	out := &HeadlessRunResponse{
		RunID:      strings.TrimSpace(raw.RunID),
		Status:     strings.TrimSpace(raw.Status),
		Summary:    raw.Summary,
		Output:     raw.Output,
		TimedOut:   raw.TimedOut,
		LeaseEpoch: raw.LeaseEpoch,
		Error:      strings.TrimSpace(raw.Error),
	}
	if raw.Run != nil {
		if out.RunID == "" {
			out.RunID = strings.TrimSpace(raw.Run.ID)
		}
		if out.Status == "" {
			out.Status = strings.TrimSpace(raw.Run.Status)
		}
		if out.Error == "" {
			out.Error = strings.TrimSpace(raw.Run.Error)
		}
	}
	if out.Summary == "" && out.Output != "" {
		out.Summary = out.Output
	}
	if out.Output == "" && out.Summary != "" {
		out.Output = out.Summary
	}
	if out.RunID == "" {
		out.RunID = suitekit.NewUUID()
	}
	if out.Status == "" {
		out.Status = "queued"
	}
	return out, nil
}
