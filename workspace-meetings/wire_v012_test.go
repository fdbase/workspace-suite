package meetings

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

func TestMeetings_WireV2HostLLMAndCASClientMediaFlow(t *testing.T) {
	// 1. Start mock L2-CAS-01 HTTP server.
	var (
		casMu     sync.Mutex
		casStore  = make(map[string][]byte)
		casTypes  = make(map[string]string)
		casPuts   atomic.Int32
		casGets   atomic.Int32
		casHeads  atomic.Int32
		casTokens []string
	)
	casSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/v1/ext/cas/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		casMu.Lock()
		casTokens = append(casTokens, r.Header.Get(wireclient.HeaderPluginToken))
		casMu.Unlock()

		key := r.URL.Path
		switch r.Method {
		case http.MethodHead:
			casHeads.Add(1)
			casMu.Lock()
			data, ok := casStore[key]
			ct := casTypes[key]
			casMu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", ct)
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusOK)
		case http.MethodPut:
			casPuts.Add(1)
			b, err := io.ReadAll(r.Body)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			casMu.Lock()
			casStore[key] = b
			casTypes[key] = r.Header.Get("Content-Type")
			casMu.Unlock()
			w.WriteHeader(http.StatusCreated)
		case http.MethodGet:
			casGets.Add(1)
			casMu.Lock()
			data, ok := casStore[key]
			ct := casTypes[key]
			casMu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", ct)
			_, _ = w.Write(data)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer casSrv.Close()

	// 2. Start live Wire v2 UDS host server serving host.llm.invoke.
	sockDir, err := os.MkdirTemp("/tmp", "mtg-wire-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "meetings.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	var llmCalls atomic.Int32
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
				resp.Result = json.RawMessage(`{"accepted":true,"protocol_version":"2","plugin_slug":"workspace-meetings","session_id":"mtg-uds-1"}`)
			case wireclient.MethodHostLLMInvoke:
				llmCalls.Add(1)
				resp.Result = json.RawMessage(`{"content":"{\"enhanced_md\":\"# Wire v2 Host-Synthesized Notes\\n- Zero plugin LLMAPIKey required\",\"summary\":{\"overview\":\"Synthesized over Wire v2 host.llm.invoke\"},\"action_items\":[{\"title\":\"Publish v0.12 release notes\",\"owner\":\"Alice\",\"priority\":\"high\"}]}","finish_reason":"stop"}`)
			default:
				resp.Result = json.RawMessage(`{}`)
			}
			b, _ := json.Marshal(resp)
			_ = tr.WriteFrame(context.Background(), b)
		}
	}()

	// Notice: ZERO LLMBaseURL and ZERO LLMAPIKey configured!
	p, err := NewPlugin(Config{
		Transport:         string(extsdk.TransportUnixSocket),
		SocketPath:        sockPath,
		VFSBaseURL:        casSrv.URL,
		Token:             "meetings-managed-plugin-token",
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
		t.Fatal("timed out waiting for meetings wireclient ready")
	}

	alice := extsdk.Principal{
		UserID:     "user-alice",
		OrgID:      "org-1",
		Role:       extsdk.RoleMember,
		SpaceSlug:  "eng",
		SpaceRoles: map[string]string{"eng": "write"},
		Scopes:     []string{"space:read", "space:write"},
	}
	otherOrg := extsdk.Principal{
		UserID:     "user-eve",
		OrgID:      "org-2",
		Role:       extsdk.RoleMember,
		SpaceSlug:  "eng",
		SpaceRoles: map[string]string{"eng": "write"},
		Scopes:     []string{"space:read", "space:write"},
	}

	mt, err := p.store.CreateMeeting(ctx, Meeting{
		OrgID:        "org-1",
		SpaceID:      "space-eng",
		SpaceSlug:    "eng",
		Title:        "Wave 2 Convergence Sync",
		Source:       SourceUpload,
		Status:       StatusUploaded,
		TranscriptMD: "[00:00:05] Alice: Let's publish v0.12 release notes today.",
		CreatedBy:    "user-alice",
	})
	if err != nil {
		t.Fatalf("CreateMeeting: %v", err)
	}

	// 3. EnhanceMeeting routes through Wire v2 host.llm.invoke with ZERO LLMAPIKey!
	enhanced, err := p.EnhanceMeeting(ctx, alice, mt.ID, EnhanceOptions{TemplateKey: TemplateGeneral})
	if err != nil {
		t.Fatalf("EnhanceMeeting over Wire v2: %v", err)
	}
	if llmCalls.Load() != 1 {
		t.Fatalf("expected 1 host.llm.invoke call, got %d", llmCalls.Load())
	}
	if !strings.Contains(enhanced.EnhancedMD, "Wire v2 Host-Synthesized Notes") {
		t.Fatalf("expected Wire v2 LLM synthesis output, got %q", enhanced.EnhancedMD)
	}
	if len(enhanced.ActionItems) == 0 || enhanced.ActionItems[0].Title != "Publish v0.12 release notes" {
		t.Fatalf("expected LLM-extracted action item, got %+v", enhanced.ActionItems)
	}

	// 4. Media upload & deduplication & read via wireclient.CASClient (`POST/GET /meetings/{id}/media/cas`).
	audioPayload := []byte("RIFF\x24\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x80\x3e\x00\x00\x00\x7d\x00\x00\x02\x00\x10\x00data\x00\x00\x00\x00")
	wantHashBytes := sha256.Sum256(audioPayload)
	wantHash := hex.EncodeToString(wantHashBytes[:])

	upBody, _ := json.Marshal(map[string]any{
		"filename":       "sync.wav",
		"mime_type":      "audio/wav",
		"content_base64": base64.StdEncoding.EncodeToString(audioPayload),
	})
	upRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt.ID + "/media/cas",
		Headers:   map[string]string{"Content-Type": "application/json"},
		Principal: alice,
		Body:      upBody,
	})
	if err != nil || upRes.StatusCode != http.StatusCreated {
		t.Fatalf("CAS media upload failed: status=%d err=%v body=%s", upRes.StatusCode, err, string(upRes.Body))
	}
	var ref1 CASMediaRef
	if err := json.Unmarshal(upRes.Body, &ref1); err != nil {
		t.Fatalf("decode CASMediaRef: %v", err)
	}
	if ref1.SHA256 != wantHash || ref1.Deduplicated || ref1.CASURI != "cas://org-1/"+wantHash {
		t.Fatalf("unexpected first CAS upload ref: %+v", ref1)
	}

	// Second upload of identical audio deduplicates via CAS HEAD without a redundant PUT.
	upRes2, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt.ID + "/media/cas",
		Headers:   map[string]string{"Content-Type": "application/json"},
		Principal: alice,
		Body:      upBody,
	})
	if err != nil || upRes2.StatusCode != http.StatusCreated {
		t.Fatalf("second CAS media upload failed: status=%d err=%v", upRes2.StatusCode, err)
	}
	var ref2 CASMediaRef
	_ = json.Unmarshal(upRes2.Body, &ref2)
	if !ref2.Deduplicated || casPuts.Load() != 1 {
		t.Fatalf("expected CAS deduplication with 1 total PUT, got dedup=%v puts=%d", ref2.Deduplicated, casPuts.Load())
	}

	// Read back via GET /meetings/{id}/media/cas.
	getRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method:    http.MethodGet,
		Path:      "/meetings/" + mt.ID + "/media/cas",
		Principal: alice,
	})
	if err != nil || getRes.StatusCode != http.StatusOK {
		t.Fatalf("CAS media GET failed: status=%d err=%v", getRes.StatusCode, err)
	}
	gotBody, err := suitekit.DecodeTransparentBody(getRes)
	if err != nil {
		t.Fatalf("DecodeTransparentBody: %v", err)
	}
	if string(gotBody) != string(audioPayload) {
		t.Fatalf("CAS downloaded bytes mismatch: got %d bytes want %d", len(gotBody), len(audioPayload))
	}

	// Cross-tenant GET must be denied fail-closed.
	forbGet, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method:    http.MethodGet,
		Path:      "/meetings/" + mt.ID + "/media/cas",
		Principal: otherOrg,
	})
	if err != nil || (forbGet.StatusCode != http.StatusForbidden && forbGet.StatusCode != http.StatusNotFound) {
		t.Fatalf("expected 403/404 for cross-org CAS media read, got %d", forbGet.StatusCode)
	}

	// 5. Attachment upload automatically persists to CAS when Wire host is attached, and cas_sha256 reads back.
	attBody, _ := json.Marshal(map[string]any{
		"filename":  "agenda.txt",
		"mime_type": "text/plain",
		"content":   "Agenda: Wave 2 CAS convergence",
	})
	attRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt.ID + "/attachments",
		Principal: alice,
		Body:      attBody,
	})
	if err != nil || attRes.StatusCode != http.StatusCreated {
		t.Fatalf("attachment CAS upload failed: status=%d err=%v body=%s", attRes.StatusCode, err, string(attRes.Body))
	}
	var att MeetingAttachment
	_ = json.Unmarshal(attRes.Body, &att)
	if !strings.HasPrefix(att.FileID, "cas:") {
		t.Fatalf("expected attachment FileID to use cas:<sha256> when Wire host attached, got %q", att.FileID)
	}

	// 6. TranscribeMeeting reads audio directly from CAS via cas_sha256 (even without stream_url/rel_path).
	trMt, err := p.TranscribeMeeting(ctx, alice, mt.ID, TranscribeMeetingInput{
		CASSHA256:  wantHash,
		ConsentAck: true,
	}, nil)
	if err != nil {
		t.Fatalf("TranscribeMeeting via CAS failed: %v", err)
	}
	if trMt.Status != StatusAudioOnly || trMt.AudioFileID != "cas:"+wantHash {
		t.Fatalf("unexpected TranscribeMeeting CAS state: status=%q audio_file_id=%q", trMt.Status, trMt.AudioFileID)
	}
	if casGets.Load() < 2 {
		t.Fatalf("expected at least 2 CAS GETs (HTTP read + transcribe), got %d", casGets.Load())
	}

	casMu.Lock()
	for _, tok := range casTokens {
		if tok != "meetings-managed-plugin-token" {
			casMu.Unlock()
			t.Fatalf("expected X-FDBase-Plugin-Token header on CASClient request, got %q", tok)
		}
	}
	casMu.Unlock()

	cancel()
	<-runDone
}
