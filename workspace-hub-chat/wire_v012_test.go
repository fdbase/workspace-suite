package hubchat

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
)

func TestHubChat_WireV2HostLLMAndOntologyQuery_ZeroLegacyTokenReuse(t *testing.T) {
	sockDir, err := os.MkdirTemp("/tmp", "hub-wire-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "hub.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	var (
		mu              sync.Mutex
		seenLLMParams   extsdk.WireHostLLMInvokeParams
		seenOntParams   wireclient.OntologyQueryParams
		llmCallCount    atomic.Int32
		ontCallCount    atomic.Int32
		rawHTTPCallCnt  atomic.Int32
		leakedAuthHdr   atomic.Bool
	)

	// Trap HTTP server: must NEVER receive calls when Wire host is attached, and must NEVER
	// receive cfg.Token (`ext:manage:*`) even if offline fallback were triggered.
	trapHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawHTTPCallCnt.Add(1)
		if strings.Contains(r.Header.Get("Authorization"), "ext:manage:") ||
			strings.Contains(r.Header.Get(wireclient.HeaderPluginToken), "ext:manage:") {
			leakedAuthHdr.Store(true)
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer trapHTTP.Close()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		tr := wireclient.NewUDSTransport(conn, 0, 5*time.Second)
		for {
			raw, err := tr.ReadFrame(context.Background())
			if err != nil {
				return
			}
			var f wireclient.Frame
			if err := json.Unmarshal(raw, &f); err != nil {
				return
			}
			resp := wireclient.Frame{JSONRPC: wireclient.JSONRPCVersion, ID: f.ID}
			switch f.Method {
			case wireclient.MethodPluginRegister:
				resp.Result = json.RawMessage(`{"accepted":true,"protocol_version":"2","plugin_slug":"workspace-hub-chat","session_id":"hub-uds-1"}`)
			case wireclient.MethodHostOntologyQuery:
				ontCallCount.Add(1)
				var p wireclient.OntologyQueryParams
				_ = json.Unmarshal(f.Params, &p)
				mu.Lock()
				seenOntParams = p
				mu.Unlock()
				resp.Result = json.RawMessage(`{"records":[{"id":"wi-42","properties":{"title":"Ship v0.12","status":"in_progress"}}],"total":1}`)
			case wireclient.MethodHostLLMInvoke:
				llmCallCount.Add(1)
				var p extsdk.WireHostLLMInvokeParams
				_ = json.Unmarshal(f.Params, &p)
				mu.Lock()
				seenLLMParams = p
				mu.Unlock()
				resp.Result = json.RawMessage(`{"content":"Grounded Wire v2 summary: wi-42 is in_progress.","finish_reason":"stop"}`)
			default:
				resp.Result = json.RawMessage(`{}`)
			}
			b, _ := json.Marshal(resp)
			_ = tr.WriteFrame(context.Background(), b)
		}
	}()

	p, err := NewPlugin(Config{
		Transport:         string(extsdk.TransportUnixSocket),
		SocketPath:        sockPath,
		Token:             "ext:manage:plugin-secret-do-not-reuse",
		HostAPIURL:        trapHTTP.URL,
		HeartbeatInterval: -1,
	})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- p.Run(ctx) }()

	select {
	case <-p.Client().Ready():
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for hub-chat wireclient ready")
	}

	alice := extsdk.Principal{
		UserID:     "user-alice",
		OrgID:      "org-1",
		Role:       extsdk.RoleMember,
		SpaceSlug:  "eng",
		SpaceRoles: map[string]string{"eng": "write"},
		Scopes:     []string{"space:read", "space:write"},
	}

	conv, err := p.store.CreateConversation(ctx, Conversation{
		OrgID:      "org-1",
		SpaceID:    "space-eng",
		SpaceSlug:  "eng",
		Slug:       "eng-launch",
		Title:      "Engineering Launch",
		Kind:       "channel",
		Visibility: "space",
		OwnerID:    "user-alice",
	}, nil)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	// 1. TriggerAgentRun mentioning ontology://pm/work_item must call BOTH host.ontology.query
	//    (with DECISIONS #20 public-channel principal!) AND host.llm.invoke over Wire v2.
	res, err := p.TriggerAgentRun(ctx, alice, conv.ID, "", "Summarize ontology://pm/work_item blockers")
	if err != nil {
		t.Fatalf("TriggerAgentRun over Wire v2 failed: %v", err)
	}
	if res.Run.Status != "completed" || !strings.Contains(res.Run.Output, "wi-42") {
		t.Fatalf("unexpected Wire v2 run response: %+v", res.Run)
	}
	if rawHTTPCallCnt.Load() != 0 {
		t.Fatalf("expected 0 raw HTTP calls when Wire host attached, got %d", rawHTTPCallCnt.Load())
	}
	if ontCallCount.Load() != 1 || llmCallCount.Load() != 1 {
		t.Fatalf("expected 1 ontology + 1 llm wire RPC, got ont=%d llm=%d", ontCallCount.Load(), llmCallCount.Load())
	}

	mu.Lock()
	gotOnt := seenOntParams
	gotLLM := seenLLMParams
	mu.Unlock()
	if gotOnt.Request.Namespace != "pm" || gotOnt.Request.ObjectType != "work_item" {
		t.Fatalf("unexpected ontology query request: %+v", gotOnt.Request)
	}
	if !gotOnt.Request.Principal.IsPublicChannelPrincipal() {
		t.Fatalf("DECISIONS #20 violation: space channel ontology query must use derived public channel principal, got %+v", gotOnt.Request.Principal)
	}
	if len(gotLLM.Messages) < 2 || !strings.Contains(gotLLM.Messages[0].Content, "Ship v0.12") {
		t.Fatalf("expected ontology grounding context in system prompt, got %+v", gotLLM.Messages)
	}

	// 2. HTTP POST /ontology/query invokes host.ontology.query with anti-impersonation and space RBAC.
	ontHTTPRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method:    http.MethodPost,
		Path:      "/ontology/query",
		Principal: alice,
		Body:      []byte(`{"space_slug":"eng","namespace":"pm","object_type":"work_item","principal":{"user_id":"spoofed"}}`),
	})
	if err != nil || ontHTTPRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /ontology/query failed: status=%d err=%v body=%s", ontHTTPRes.StatusCode, err, string(ontHTTPRes.Body))
	}
	mu.Lock()
	if seenOntParams.Request.Principal.UserID != "user-alice" {
		mu.Unlock()
		t.Fatalf("anti-impersonation failed: expected user-alice, got %q", seenOntParams.Request.Principal.UserID)
	}
	mu.Unlock()

	forbRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method:    http.MethodPost,
		Path:      "/ontology/query",
		Principal: alice,
		Body:      []byte(`{"space_slug":"finance","namespace":"pm","object_type":"work_item"}`),
	})
	if err != nil || forbRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthorized space ontology query, got status=%d err=%v", forbRes.StatusCode, err)
	}

	cancel()
	<-runDone

	// 3. Offline plugin with cfg.Token (NO HostAPIToken) MUST NEVER leak cfg.Token to raw HTTP.
	offlineP, err := NewPlugin(Config{
		Token:      "ext:manage:plugin-secret-do-not-reuse",
		HostAPIURL: trapHTTP.URL,
	})
	if err != nil {
		t.Fatalf("NewPlugin offline: %v", err)
	}
	defer offlineP.Close()
	offConv, _ := offlineP.store.CreateConversation(context.Background(), Conversation{
		OrgID:      "org-1",
		SpaceSlug:  "eng",
		Slug:       "off-1",
		Title:      "Offline",
		Kind:       "channel",
		Visibility: "space",
		OwnerID:    "user-alice",
	}, nil)
	_, _ = offlineP.TriggerAgentRun(context.Background(), alice, offConv.ID, "", "hello")
	if leakedAuthHdr.Load() {
		t.Fatal("SECURITY VIOLATION: ext:manage:* cfg.Token leaked into raw HTTP request headers")
	}
}
