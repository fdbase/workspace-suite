package hubchat

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

func TestHubChatAntiImpersonationAndPostingPolicy(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	owner := extsdk.Principal{UserID: "u-owner", OrgID: "org-1", Role: extsdk.RoleOwner}
	mod := extsdk.Principal{UserID: "u-mod", OrgID: "org-1", Role: extsdk.RoleMember}
	member := extsdk.Principal{UserID: "u-member", OrgID: "org-1", Role: extsdk.RoleMember}
	muted := extsdk.Principal{UserID: "u-muted", OrgID: "org-1", Role: extsdk.RoleMember}
	observer := extsdk.Principal{UserID: "u-obs", OrgID: "org-1", Role: extsdk.RoleMember}

	// 1. Regular public channel: test sender impersonation rejection
	ch, err := p.Store().CreateConversation(ctx, Conversation{
		OrgID:         "org-1",
		SpaceID:       "sp-eng",
		SpaceSlug:     "eng",
		Title:         "#general",
		Kind:          "channel",
		Visibility:    "space",
		PostingPolicy: "everyone",
		OwnerID:       owner.UserID,
	}, []Participant{
		{SubjectType: "user", SubjectID: member.UserID, Role: "member", Status: "active"},
		{SubjectType: "user", SubjectID: muted.UserID, Role: "member", Status: "muted"},
		{SubjectType: "user", SubjectID: observer.UserID, Role: "observer", Status: "active"},
	})
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	// Attacker tries to spoof system/agent sender_type, admin sender_id, run_id, status=redacted, message_kind=system
	spoofPayload, _ := json.Marshal(map[string]any{
		"sender_type":  "system",
		"sender_id":    "u-owner",
		"run_id":       suitekit.NewUUID(),
		"status":       "redacted",
		"message_kind": "system",
		"content_md":   "Fake system announcement",
	})
	res, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: member,
		Method:    http.MethodPost,
		Path:      "/conversations/" + ch.ID + "/messages",
		Body:      spoofPayload,
	})
	if err != nil || res.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 with sanitized fields, err=%v res=%+v", err, res)
	}
	var got Message
	if err := json.Unmarshal(res.Body, &got); err != nil {
		t.Fatalf("unmarshal msg: %v", err)
	}
	if got.SenderType != "user" || got.SenderID != member.UserID || got.RunID != "" || got.Status != "complete" || got.MessageKind != "text" {
		t.Fatalf("IMPERSONATION VULNERABILITY: server trusted client fields: %+v", got)
	}

	// Muted & observer users MUST be blocked from posting
	for name, pr := range map[string]extsdk.Principal{"muted": muted, "observer": observer} {
		r, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
			Principal: pr,
			Method:    http.MethodPost,
			Path:      "/conversations/" + ch.ID + "/messages",
			Body:      []byte(`{"content_md":"should fail"}`),
		})
		if err != nil || r.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for %s user posting, err=%v res=%+v", name, err, r)
		}
	}

	// 2. moderators_only channel: regular member blocked; moderator & owner allowed
	ann, err := p.Store().CreateConversation(ctx, Conversation{
		OrgID:         "org-1",
		SpaceID:       "sp-eng",
		SpaceSlug:     "eng",
		Title:         "#announcements",
		Kind:          "channel",
		Visibility:    "space",
		PostingPolicy: "moderators_only",
		OwnerID:       owner.UserID,
	}, []Participant{
		{SubjectType: "user", SubjectID: mod.UserID, Role: "moderator", Status: "active"},
		{SubjectType: "user", SubjectID: member.UserID, Role: "member", Status: "active"},
	})
	if err != nil {
		t.Fatalf("CreateConversation announcements: %v", err)
	}
	rMem, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: member,
		Method:    http.MethodPost,
		Path:      "/conversations/" + ann.ID + "/messages",
		Body:      []byte(`{"content_md":"member spam"}`),
	})
	if rMem.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for member posting in moderators_only channel, got %d", rMem.StatusCode)
	}
	// ToolPostMessage must also enforce moderators_only
	toolArgs, _ := json.Marshal(map[string]any{"conversation_id": ann.ID, "content_md": "member tool spam"})
	toolRes, _ := p.ExecuteTool(ctx, extsdk.ToolInvocation{ToolName: ToolPostMessage, Arguments: toolArgs, Principal: member})
	if !toolRes.IsError {
		t.Fatalf("expected ToolPostMessage blocked on moderators_only channel")
	}
	// Moderator succeeds
	rMod, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: mod,
		Method:    http.MethodPost,
		Path:      "/conversations/" + ann.ID + "/messages",
		Body:      []byte(`{"content_md":"official update"}`),
	})
	if rMod.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for moderator posting, got %d (%s)", rMod.StatusCode, string(rMod.Body))
	}

	// 3. Cross-conversation parent_message_id injection MUST fail
	badReplyBody, _ := json.Marshal(map[string]any{
		"content_md":        "hijack thread",
		"parent_message_id": got.ID, // belongs to ch, not ann!
	})
	rBadParent, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner,
		Method:    http.MethodPost,
		Path:      "/conversations/" + ann.ID + "/messages",
		Body:      badReplyBody,
	})
	if rBadParent.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for cross-conversation parent_message_id, got %d (%s)", rBadParent.StatusCode, string(rBadParent.Body))
	}

	// 4. Archived conversation rejects new messages
	archivedStatus := "archived"
	if _, err := p.Store().UpdateConversation(ctx, ann.ID, UpdateConversationInput{Status: &archivedStatus}); err != nil {
		t.Fatalf("archive conv: %v", err)
	}
	rArch, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner,
		Method:    http.MethodPost,
		Path:      "/conversations/" + ann.ID + "/messages",
		Body:      []byte(`{"content_md":"post after archive"}`),
	})
	if rArch.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 posting to archived channel, got %d", rArch.StatusCode)
	}
}

func TestHubChatCrossTenantAndSpaceACLIDOR(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	org1Owner := extsdk.Principal{UserID: "u-org1-owner", OrgID: "org-1", Role: extsdk.RoleOwner}
	org2Owner := extsdk.Principal{UserID: "u-org2-owner", OrgID: "org-2", Role: extsdk.RoleOwner}
	blankOrg := extsdk.Principal{UserID: "u-blank-org", OrgID: "", Role: extsdk.RoleMember}
	anon := extsdk.Principal{OrgID: "org-1"}
	engReader := extsdk.Principal{
		UserID:     "u-eng-reader",
		OrgID:      "org-1",
		Role:       extsdk.RoleMember,
		SpaceRoles: map[string]string{"eng": "read"},
	}
	finWriter := extsdk.Principal{
		UserID:     "u-fin-writer",
		OrgID:      "org-1",
		Role:       extsdk.RoleMember,
		SpaceRoles: map[string]string{"fin": "write"},
	}

	// Seed org-1 group, agent, public channel
	grp1, _ := p.Store().CreateGroup(ctx, ConversationGroup{OrgID: "org-1", SpaceID: "sp-eng", SpaceSlug: "eng", Name: "Eng Group"})
	ch1, _ := p.Store().CreateConversation(ctx, Conversation{
		OrgID: "org-1", SpaceID: "sp-eng", SpaceSlug: "eng", GroupID: grp1.ID,
		Title: "#eng-public", Kind: "channel", Visibility: "space", OwnerID: org1Owner.UserID,
	}, nil)
	_, _ = p.Store().UpsertAgentProfile(ctx, AgentProfile{
		OrgID: "org-1", SpaceID: "sp-eng", SpaceSlug: "eng", Slug: "architect", Name: "Org1 Architect", PersonaMD: "Org1 secret persona",
	})
	_, _ = p.Store().UpsertAgentProfile(ctx, AgentProfile{
		OrgID: "org-2", SpaceID: "sp-sales", SpaceSlug: "sales", Slug: "architect", Name: "Org2 Architect", PersonaMD: "Org2 persona",
	})

	// 1. Anonymous caller blocked everywhere
	for _, path := range []string{"/groups", "/agents", "/conversations", "/conversations/" + ch1.ID, "/search?q=eng"} {
		r, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: anon, Method: http.MethodGet, Path: path})
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for anonymous GET %s, got %d", path, r.StatusCode)
		}
	}
	if _, err := p.ResolveResource(ctx, anon, AgentProfileURI("eng", "architect")); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for anonymous ResolveResource(agent), got %v", err)
	}
	if _, err := p.ResolveResource(ctx, anon, ConversationURI("eng", ch1.ID)); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for anonymous ResolveResource(conversation), got %v", err)
	}

	// 2. Cross-tenant org-2 caller blocked from org-1 public channel, groups, and agent profile
	rCrossConv, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: org2Owner, Method: http.MethodGet, Path: "/conversations/" + ch1.ID})
	if rCrossConv.StatusCode != http.StatusForbidden {
		t.Fatalf("CROSS-TENANT IDOR: org2 accessed org1 public channel, got %d", rCrossConv.StatusCode)
	}
	rBlankOrg, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: blankOrg, Method: http.MethodGet, Path: "/conversations/" + ch1.ID})
	if rBlankOrg.StatusCode != http.StatusForbidden {
		t.Fatalf("CROSS-TENANT IDOR: blank OrgID accessed org1 channel, got %d", rBlankOrg.StatusCode)
	}
	rCrossGrp, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: org2Owner, Method: http.MethodGet, Path: "/groups/" + grp1.ID})
	if rCrossGrp.StatusCode != http.StatusForbidden {
		t.Fatalf("CROSS-TENANT IDOR: org2 accessed org1 group, got %d", rCrossGrp.StatusCode)
	}
	// Cross-tenant group_id reference on conversation creation blocked
	crossGrpBody, _ := json.Marshal(map[string]any{"title": "stolen group", "space_slug": "sales", "group_id": grp1.ID})
	rCrossGrpRef, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: org2Owner, Method: http.MethodPost, Path: "/conversations", Body: crossGrpBody})
	if rCrossGrpRef.StatusCode != http.StatusForbidden {
		t.Fatalf("CROSS-TENANT IDOR: org2 linked org1 group_id, got %d", rCrossGrpRef.StatusCode)
	}

	// 3. Duplicate agent slug across org-1 and org-2 stays strictly tenant-isolated
	resOrg1Ag, err := p.ResolveResource(ctx, org1Owner, AgentProfileURI("eng", "architect"))
	if err != nil || resOrg1Ag.Title != "Org1 Architect" {
		t.Fatalf("org1 agent resolve failed: err=%v res=%+v", err, resOrg1Ag)
	}
	resOrg2Ag, err := p.ResolveResource(ctx, org2Owner, AgentProfileURI("sales", "architect"))
	if err != nil || resOrg2Ag.Title != "Org2 Architect" {
		t.Fatalf("org2 agent resolve failed: err=%v res=%+v", err, resOrg2Ag)
	}
	if _, err := p.ResolveResource(ctx, org2Owner, AgentProfileURI("eng", "architect")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for org2 resolving eng/architect, got %v", err)
	}

	// 4. SpaceRoles ACL enforcement
	// engReader can read eng channel & agent, CANNOT post to eng, CANNOT read fin
	rEngRead, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: engReader, Method: http.MethodGet, Path: "/conversations/" + ch1.ID})
	if rEngRead.StatusCode != http.StatusOK {
		t.Fatalf("expected engReader to read eng channel, got %d", rEngRead.StatusCode)
	}
	rEngWrite, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: engReader, Method: http.MethodPost, Path: "/conversations/" + ch1.ID + "/messages", Body: []byte(`{"content_md":"nope"}`),
	})
	if rEngWrite.StatusCode != http.StatusForbidden {
		t.Fatalf("expected read-only engReader blocked from posting, got %d", rEngWrite.StatusCode)
	}
	// finWriter CANNOT read eng channel, groups, or agents, and CANNOT create unscoped conversation
	rFinReadEng, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: finWriter, Method: http.MethodGet, Path: "/conversations/" + ch1.ID})
	if rFinReadEng.StatusCode != http.StatusForbidden {
		t.Fatalf("SPACE ACL VIOLATION: finWriter read eng channel, got %d", rFinReadEng.StatusCode)
	}
	if _, err := p.ResolveResource(ctx, finWriter, AgentProfileURI("eng", "architect")); !errors.Is(err, ErrForbidden) {
		t.Fatalf("SPACE ACL VIOLATION: finWriter resolved eng agent, got %v", err)
	}
	rUnscoped, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: finWriter, Method: http.MethodPost, Path: "/conversations", Body: []byte(`{"title":"unscoped"}`),
	})
	if rUnscoped.StatusCode != http.StatusForbidden {
		t.Fatalf("SPACE ACL VIOLATION: SpaceRoles-scoped user created unscoped conversation, got %d", rUnscoped.StatusCode)
	}

	// 5. Search applies authorization BEFORE LIMIT
	for i := 0; i < 5; i++ {
		_, _ = p.Store().CreateConversation(ctx, Conversation{
			OrgID: "org-1", SpaceID: "sp-eng", SpaceSlug: "eng",
			Title: fmt.Sprintf("Secret Keyword PHOENIX %d", i), Kind: "dm", Visibility: "private", OwnerID: org1Owner.UserID,
		}, nil)
	}
	pubMatch, _ := p.Store().CreateConversation(ctx, Conversation{
		OrgID: "org-1", SpaceID: "sp-eng", SpaceSlug: "eng",
		Title: "Public Keyword PHOENIX", Kind: "channel", Visibility: "space", OwnerID: org1Owner.UserID,
	}, nil)
	// Make pubMatch older so unauthorized private convs sort ahead of it if unfiltered
	searchResp, err := p.Search(ctx, engReader, extsdk.SearchQuery{Query: "PHOENIX", SpaceSlugs: []string{"eng"}, Limit: 1})
	if err != nil || len(searchResp.Hits) != 1 || !strings.HasSuffix(searchResp.Hits[0].URI, pubMatch.ID) {
		t.Fatalf("SEARCH LIMIT-BEFORE-AUTH BUG: expected 1 hit (%s), got err=%v hits=%+v", pubMatch.ID, err, searchResp)
	}
}

func TestHubChatHostAgentRunsContractAndSSEStreaming(t *testing.T) {
	ctx := context.Background()

	var (
		mu             sync.Mutex
		capturedStarts []createAgentRunWireBody
		canceledRunIDs []string
	)
	runSeq := atomic.Int64{}
	hostAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agent/runs":
			var req createAgentRunWireBody
			dec := json.NewDecoder(r.Body)
			dec.DisallowUnknownFields()
			if err := dec.Decode(&req); err != nil {
				http.Error(w, "strict openapi violation: "+err.Error(), http.StatusUnprocessableEntity)
				return
			}
			agentSlug := r.Header.Get(HeaderAgentSlug)
			mu.Lock()
			capturedStarts = append(capturedStarts, req)
			mu.Unlock()
			id := fmt.Sprintf("11111111-1111-4111-8111-%012d", runSeq.Add(1))
			// Canonical fdbased StartRunResult nested JSON shape
			_ = json.NewEncoder(w).Encode(map[string]any{
				"run": map[string]any{
					"id":     id,
					"status": "completed",
				},
				"output": fmt.Sprintf("Reply from %s: %s", agentSlug, req.Prompt[:minInt(len(req.Prompt), 40)]),
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/agent/runs":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"id": "11111111-1111-4111-8111-000000000001", "status": "completed", "engine": "pi", "started_at": "2026-12-25T10:00:00Z"},
				},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/cancel"):
			parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
			if len(parts) >= 4 {
				mu.Lock()
				canceledRunIDs = append(canceledRunIDs, parts[3])
				mu.Unlock()
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"canceled": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer hostAPI.Close()

	p, err := NewPlugin(Config{HostAPIURL: hostAPI.URL, HostAPIToken: "tok-host"})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	owner := extsdk.Principal{UserID: "u-owner", OrgID: "org-1", Role: extsdk.RoleOwner}
	ch, _ := p.Store().CreateConversation(ctx, Conversation{
		OrgID: "org-1", SpaceID: "sp-eng", SpaceSlug: "eng",
		Title: "#sse-room", Kind: "channel", Visibility: "space", OwnerID: owner.UserID,
	}, nil)

	// Trigger run -> decodes canonical nested StartRunResult
	tr, err := p.TriggerAgentRun(ctx, owner, ch.ID, "architect", "Hello host agent runs")
	if err != nil {
		t.Fatalf("TriggerAgentRun: %v", err)
	}
	if tr.Run.Status != "completed" || !strings.Contains(tr.Run.Output, "Reply from architect") {
		t.Fatalf("expected decoded host StartRunResult, got %+v", tr.Run)
	}
	if tr.Message.Status != "complete" || tr.Message.SenderID != "architect" {
		t.Fatalf("expected completed agent message with SenderID, got %+v", tr.Message)
	}

	// GET /conversations/{id}/runs queries host /api/v1/agent/runs
	runsRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner, Method: http.MethodGet, Path: "/conversations/" + ch.ID + "/runs",
	})
	if runsRes.StatusCode != http.StatusOK || !strings.Contains(string(runsRes.Body), "11111111-1111-4111-8111-000000000001") {
		t.Fatalf("GET /runs failed: %+v", runsRes)
	}

	// SSE snapshot & Last-Event-ID resumption via HandleHTTP
	sseRes1, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner, Method: http.MethodGet, Path: "/conversations/" + ch.ID + "/events",
	})
	if err != nil || sseRes1.StatusCode != http.StatusOK {
		t.Fatalf("GET /events failed: err=%v res=%+v", err, sseRes1)
	}
	sseText1, _ := suitekit.DecodeTransparentBody(sseRes1)
	if !strings.Contains(string(sseText1), "event: message.created") {
		t.Fatalf("expected SSE message.created frame, got: %s", string(sseText1))
	}
	lastID := sseRes1.Headers["X-Last-Event-ID"]
	if lastID == "" || lastID == "0" {
		t.Fatalf("expected non-zero X-Last-Event-ID, got %q", lastID)
	}

	// Post another message and resume strictly from Last-Event-ID
	_, _ = p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner, Method: http.MethodPost, Path: "/conversations/" + ch.ID + "/messages",
		Body: []byte(`{"content_md":"incremental SSE payload"}`),
	})
	sseRes2, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner, Method: http.MethodGet, Path: "/conversations/" + ch.ID + "/stream",
		Headers: map[string]string{"Last-Event-ID": lastID},
	})
	sseText2, _ := suitekit.DecodeTransparentBody(sseRes2)
	if !strings.Contains(string(sseText2), "incremental SSE payload") || strings.Contains(string(sseText2), "Reply from architect") {
		t.Fatalf("Last-Event-ID resume must return only delta events, got: %s", string(sseText2))
	}

	// Native streaming ServeSSE test over httptest.NewServer
	sseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.ServeSSE(w, r, ch.ID, 0)
	}))
	defer sseSrv.Close()

	streamCtx, streamCancel := context.WithTimeout(ctx, 2*time.Second)
	defer streamCancel()
	req, _ := http.NewRequestWithContext(streamCtx, http.MethodGet, sseSrv.URL, nil)
	req.Header.Set("Last-Event-ID", sseRes2.Headers["X-Last-Event-ID"])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("connect ServeSSE: %v", err)
	}
	defer resp.Body.Close()

	go func() {
		time.Sleep(40 * time.Millisecond)
		p.publishEvent(ch.ID, "message.created", 99, map[string]string{"content_md": "live-push-event"})
	}()

	scanner := bufio.NewScanner(resp.Body)
	gotLive := false
	for scanner.Scan() {
		if strings.Contains(scanner.Text(), "live-push-event") {
			gotLive = true
			streamCancel()
			break
		}
	}
	if !gotLive {
		t.Fatalf("ServeSSE did not deliver live pushed event")
	}
}

func TestHubChatAllSixAgentRoomsModesAndKillSwitch(t *testing.T) {
	ctx := context.Background()

	var (
		mu               sync.Mutex
		runCalls         []createAgentRunWireBody
		runPrincipalHdrs []string
		canceled         []string
	)
	runCounter := atomic.Int64{}
	hostAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/agent/runs" {
			var req createAgentRunWireBody
			dec := json.NewDecoder(r.Body)
			dec.DisallowUnknownFields()
			if err := dec.Decode(&req); err != nil {
				http.Error(w, "strict openapi violation: "+err.Error(), http.StatusUnprocessableEntity)
				return
			}
			agentSlug := r.Header.Get(HeaderAgentSlug)
			mu.Lock()
			runCalls = append(runCalls, req)
			runPrincipalHdrs = append(runPrincipalHdrs, r.Header.Get(HeaderEffectivePrincipals))
			mu.Unlock()
			id := fmt.Sprintf("22222222-2222-4222-8222-%012d", runCounter.Add(1))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"run":    map[string]any{"id": id, "status": "completed"},
				"output": "output:" + agentSlug,
			})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/cancel") {
			mu.Lock()
			canceled = append(canceled, r.URL.Path)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"canceled": true})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer hostAPI.Close()

	p, err := NewPlugin(Config{HostAPIURL: hostAPI.URL, HostAPIToken: "tok-rooms"})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	owner := extsdk.Principal{UserID: "u-owner", OrgID: "org-1", Role: extsdk.RoleOwner}
	member := extsdk.Principal{UserID: "u-member", OrgID: "org-1", Role: extsdk.RoleMember}
	for _, ag := range []AgentProfile{
		{OrgID: "org-1", SpaceID: "sp-eng", SpaceSlug: "eng", Slug: "alpha", Name: "Alpha", PersonaMD: "Researcher"},
		{OrgID: "org-1", SpaceID: "sp-eng", SpaceSlug: "eng", Slug: "beta", Name: "Beta", PersonaMD: "Writer"},
		{OrgID: "org-1", SpaceID: "sp-eng", SpaceSlug: "eng", Slug: "gamma", Name: "Gamma", PersonaMD: "Reviewer"},
	} {
		if _, err := p.Store().UpsertAgentProfile(ctx, ag); err != nil {
			t.Fatalf("UpsertAgentProfile %s: %v", ag.Slug, err)
		}
	}

	room, _ := p.Store().CreateConversation(ctx, Conversation{
		OrgID: "org-1", SpaceID: "sp-eng", SpaceSlug: "eng",
		Title: "War Room", Kind: "war_room", Visibility: "space", OwnerID: owner.UserID,
	}, nil)

	cases := []struct {
		mode       string
		content    string
		rounds     int
		minOutputs int
		wantSynth  bool
	}{
		{ModeMention, "Hey @beta analyze this", 1, 1, false},
		{ModeRoundRobin, "Take turns reviewing", 2, 6, false},
		{ModeModerator, "Dispatch tasks", 1, 3, false},
		{ModeParallelSynthesis, "Panel discussion", 1, 4, true}, // 3 panelists in parallel + 1 synthesis
		{ModeDebate, "Should we migrate?", 2, 5, true},         // 2*(pro+con) + judge
		{ModeRelay, "Draft release notes", 1, 3, false},        // research -> write -> review
	}

	for _, tc := range cases {
		body, _ := json.Marshal(RoomTurnRequest{Content: tc.content, Mode: tc.mode, Rounds: tc.rounds})
		res, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
			Principal: owner, Method: http.MethodPost, Path: "/conversations/" + room.ID + "/room-turn", Body: body,
		})
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("mode %s failed: err=%v status=%d body=%s", tc.mode, err, res.StatusCode, string(res.Body))
		}
		var out RoomTurnResult
		if err := json.Unmarshal(res.Body, &out); err != nil {
			t.Fatalf("unmarshal mode %s: %v", tc.mode, err)
		}
		if out.Mode != tc.mode || len(out.Outputs) < tc.minOutputs {
			t.Fatalf("mode %s unexpected outputs: want>=%d got=%d (%+v)", tc.mode, tc.minOutputs, len(out.Outputs), out)
		}
		if tc.wantSynth && out.Synthesis == nil {
			t.Fatalf("mode %s expected Synthesis output", tc.mode)
		}
		if out.VisibilityScope.GuardPolicy != GuardPolicyDEC20Public {
			t.Fatalf("mode %s must enforce DECISIONS #20 public guard", tc.mode)
		}
	}

	// Verify EVERY headless run call carried DECISIONS #20 narrowed principals in non-body header
	mu.Lock()
	if len(runCalls) == 0 || len(runPrincipalHdrs) != len(runCalls) {
		t.Fatalf("expected recorded run calls, got calls=%d hdrs=%d", len(runCalls), len(runPrincipalHdrs))
	}
	for i, pHdr := range runPrincipalHdrs {
		if pHdr != "space:sp-eng" {
			t.Fatalf("run #%d violated DECISIONS #20 header: %q", i, pHdr)
		}
	}
	mu.Unlock()

	// Loop circuit breaker check: append 6 consecutive agent messages (hits default MaxConsecutiveAgentTurns=6)
	for i := 0; i < 6; i++ {
		_, _ = p.Store().AppendMessage(ctx, Message{
			ConversationID: room.ID, SenderType: "agent", SenderID: "alpha", ContentMD: fmt.Sprintf("auto agent msg %d", i),
		})
	}
	_, err = p.RunRoomTurn(ctx, owner, room.ID, RoomTurnRequest{
		Content:           "agent auto loop",
		Mode:              ModeMention,
		TriggerSenderType: "agent",
	})
	if !errors.Is(err, ErrLoopCircuitTripped) {
		t.Fatalf("expected ErrLoopCircuitTripped, got %v", err)
	}

	// Kill switch: non-admin rejected, admin succeeds
	rKillMember, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: member, Method: http.MethodPost, Path: "/conversations/kill-switch",
	})
	if rKillMember.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin kill-switch, got %d", rKillMember.StatusCode)
	}
	rKillAdmin, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner, Method: http.MethodPost, Path: "/conversations/kill-switch",
	})
	if rKillAdmin.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for owner kill-switch, got %d", rKillAdmin.StatusCode)
	}

	// Active in-flight room stop test
	blockingClient := &blockingHeadlessClient{started: make(chan struct{})}
	pBlock, _ := NewPlugin(Config{HeadlessClient: blockingClient})
	defer pBlock.Close()
	rConv, _ := pBlock.Store().CreateConversation(ctx, Conversation{
		OrgID: "org-1", SpaceID: "sp-eng", SpaceSlug: "eng", Title: "Slow Room", Kind: "war_room", Visibility: "space", OwnerID: owner.UserID,
	}, nil)
	errCh := make(chan error, 1)
	go func() {
		_, e := pBlock.RunRoomTurn(ctx, owner, rConv.ID, RoomTurnRequest{Content: "slow run", Mode: ModeMention})
		errCh <- e
	}()
	<-blockingClient.started
	stopRes := pBlock.StopRoom(ctx, rConv.ID, "test_stop")
	if stopRes.CancelledCount != 1 || !stopRes.AllStopped {
		t.Fatalf("expected StopRoom to cancel 1 active run, got %+v", stopRes)
	}
	if turnErr := <-errCh; !errors.Is(turnErr, ErrRoomStopped) {
		t.Fatalf("expected ErrRoomStopped from canceled room turn, got %v", turnErr)
	}
}

type blockingHeadlessClient struct {
	started chan struct{}
	once    sync.Once
}

func (b *blockingHeadlessClient) StartRun(ctx context.Context, _ HeadlessRunRequest) (*HeadlessRunResponse, error) {
	b.once.Do(func() { close(b.started) })
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestHubChatGovernanceCRUDPromoteImportDSARAndUI(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	owner := extsdk.Principal{UserID: "u-owner", OrgID: "org-1", Role: extsdk.RoleOwner}
	member := extsdk.Principal{UserID: "u-member", OrgID: "org-1", Role: extsdk.RoleMember}
	other := extsdk.Principal{UserID: "u-other", OrgID: "org-1", Role: extsdk.RoleMember}

	// Groups CRUD
	rGrp, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner, Method: http.MethodPost, Path: "/groups",
		Body: []byte(`{"space_slug":"eng","name":"Core"}`),
	})
	if rGrp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /groups failed: %+v", rGrp)
	}
	var grp ConversationGroup
	_ = json.Unmarshal(rGrp.Body, &grp)
	rGrpPatch, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner, Method: http.MethodPatch, Path: "/groups/" + grp.ID,
		Body: []byte(`{"name":"Core Platform","sort_order":2}`),
	})
	if rGrpPatch.StatusCode != http.StatusOK || !strings.Contains(string(rGrpPatch.Body), "Core Platform") {
		t.Fatalf("PATCH /groups failed: %+v", rGrpPatch)
	}

	// Conversation + Participants + Private self-join denied
	rConv, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner, Method: http.MethodPost, Path: "/conversations",
		Body: []byte(`{"space_slug":"eng","title":"Secret Room","kind":"group","visibility":"private"}`),
	})
	var conv Conversation
	_ = json.Unmarshal(rConv.Body, &conv)
	rSelfJoin, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: other, Method: http.MethodPost, Path: "/conversations/" + conv.ID + "/join",
	})
	if rSelfJoin.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on private conversation self-join, got %d", rSelfJoin.StatusCode)
	}
	// Owner adds member
	rAddPart, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner, Method: http.MethodPost, Path: "/conversations/" + conv.ID + "/participants",
		Body: []byte(`{"subject_type":"user","subject_id":"u-member","role":"member"}`),
	})
	if rAddPart.StatusCode != http.StatusCreated {
		t.Fatalf("POST /participants failed: %+v", rAddPart)
	}

	// Messages: post, reply in thread, edit, react, pin, retract, compact, promote-kb
	rM1, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: member, Method: http.MethodPost, Path: "/conversations/" + conv.ID + "/messages",
		Body: []byte(`{"content_md":"Original insight"}`),
	})
	var m1 Message
	_ = json.Unmarshal(rM1.Body, &m1)

	// Author edits own message -> 200; other user cannot edit -> 403
	rEditOK, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: member, Method: http.MethodPatch, Path: fmt.Sprintf("/conversations/%s/messages/%d", conv.ID, m1.ID),
		Body: []byte(`{"content_md":"Updated insight"}`),
	})
	if rEditOK.StatusCode != http.StatusOK || !strings.Contains(string(rEditOK.Body), "Updated insight") {
		t.Fatalf("author edit failed: %+v", rEditOK)
	}
	// Reaction toggle
	rReact, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner, Method: http.MethodPost, Path: fmt.Sprintf("/conversations/%s/messages/%d/reactions", conv.ID, m1.ID),
		Body: []byte(`{"emoji":"+1"}`),
	})
	if rReact.StatusCode != http.StatusOK || !strings.Contains(string(rReact.Body), "u-owner") {
		t.Fatalf("reaction failed: %+v", rReact)
	}
	// Pin message (member denied, owner allowed)
	rPinMem, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: member, Method: http.MethodPost, Path: fmt.Sprintf("/conversations/%s/messages/%d/pin", conv.ID, m1.ID),
		Body: []byte(`{"pinned":true}`),
	})
	if rPinMem.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for member pinning, got %d", rPinMem.StatusCode)
	}
	rPinOwner, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner, Method: http.MethodPost, Path: fmt.Sprintf("/conversations/%s/messages/%d/pin", conv.ID, m1.ID),
		Body: []byte(`{"pinned":true}`),
	})
	if rPinOwner.StatusCode != http.StatusOK {
		t.Fatalf("owner pin failed: %+v", rPinOwner)
	}

	// Thread reply + thread GET/PATCH
	rReply, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner, Method: http.MethodPost, Path: "/conversations/" + conv.ID + "/messages",
		Body: []byte(fmt.Sprintf(`{"content_md":"Thread reply","parent_message_id":%d}`, m1.ID)),
	})
	if rReply.StatusCode != http.StatusCreated {
		t.Fatalf("thread reply failed: %+v", rReply)
	}
	rThread, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner, Method: http.MethodGet, Path: fmt.Sprintf("/conversations/%s/threads/%d", conv.ID, m1.ID),
	})
	if rThread.StatusCode != http.StatusOK || !strings.Contains(string(rThread.Body), "Thread reply") {
		t.Fatalf("GET thread failed: %+v", rThread)
	}

	// Promote KB
	rProm, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner, Method: http.MethodPost, Path: "/conversations/" + conv.ID + "/promote-kb",
		Body: []byte(`{"title":"Architecture Decision"}`),
	})
	if rProm.StatusCode != http.StatusOK || !strings.Contains(string(rProm.Body), "Updated insight") {
		t.Fatalf("promote-kb failed: %+v", rProm)
	}

	// Unread Summary
	rUnread, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: member, Method: http.MethodGet, Path: "/conversations/unread-summary", Query: "space_slug=eng",
	})
	if rUnread.StatusCode != http.StatusOK {
		t.Fatalf("unread-summary failed: %+v", rUnread)
	}

	// Compact
	for i := 0; i < 4; i++ {
		_, _ = p.Store().AppendMessage(ctx, Message{ConversationID: conv.ID, SenderType: "user", SenderID: owner.UserID, ContentMD: fmt.Sprintf("Extra %d", i)})
	}
	rCompact, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner, Method: http.MethodPost, Path: "/conversations/" + conv.ID + "/compact",
		Body: []byte(`{"keep_recent":2}`),
	})
	if rCompact.StatusCode != http.StatusOK || !strings.Contains(string(rCompact.Body), "Compacted") {
		t.Fatalf("compact failed: %+v", rCompact)
	}

	// Retract message
	rRetract, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: member, Method: http.MethodPost, Path: fmt.Sprintf("/conversations/%s/messages/%d/retract", conv.ID, m1.ID),
	})
	if rRetract.StatusCode != http.StatusOK || !strings.Contains(string(rRetract.Body), "redacted") {
		t.Fatalf("retract failed: %+v", rRetract)
	}

	// History Import (markdown + idempotency + oversized rejected)
	rImp, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner, Method: http.MethodPost, Path: "/conversations/import",
		Body: []byte(`{"space_slug":"eng","title":"Imported Notes","format":"markdown","content":"**Alice**: Hello\n**Bob**: World"}`),
	})
	if rImp.StatusCode != http.StatusCreated {
		t.Fatalf("import failed: %+v", rImp)
	}
	var impRes ImportHistoryResult
	_ = json.Unmarshal(rImp.Body, &impRes)
	if impRes.Imported != 2 || impRes.Conversation.Origin != "import" {
		t.Fatalf("unexpected import result: %+v", impRes)
	}
	// Re-importing same markdown into same conversation deduplicates cleanly
	rImpDup, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner, Method: http.MethodPost, Path: "/conversations/import",
		Body: []byte(fmt.Sprintf(`{"conversation_id":%q,"format":"markdown","content":"**Alice**: Hello\n**Bob**: World"}`, impRes.Conversation.ID)),
	})
	var impDup ImportHistoryResult
	_ = json.Unmarshal(rImpDup.Body, &impDup)
	if impDup.Imported != 0 || impDup.Skipped != 2 {
		t.Fatalf("expected idempotent dedup on re-import, got %+v", impDup)
	}

	// DSAR Export & Erase (non-admin cannot export/erase another user!)
	rDSARForbid, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: member, Method: http.MethodGet, Path: "/dsar/export", Query: "user_id=" + owner.UserID,
	})
	if rDSARForbid.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin exporting another user's DSAR, got %d", rDSARForbid.StatusCode)
	}
	rDSARExport, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: member, Method: http.MethodGet, Path: "/dsar/export",
	})
	if rDSARExport.StatusCode != http.StatusOK {
		t.Fatalf("self DSAR export failed: %+v", rDSARExport)
	}
	rDSARErase, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner, Method: http.MethodPost, Path: "/dsar/erase",
		Body: []byte(`{"user_id":"u-owner"}`),
	})
	if rDSARErase.StatusCode != http.StatusOK || !strings.Contains(string(rDSARErase.Body), "messages_redacted") {
		t.Fatalf("DSAR erase failed: %+v", rDSARErase)
	}

	// Embedded L2 Workbench UI security & parity check
	htmlRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Method: http.MethodGet, Path: "/apps/workspace-hub-chat/index.html"})
	htmlBytes, _ := suitekit.DecodeTransparentBody(htmlRes)
	htmlStr := string(htmlBytes)
	for _, want := range []string{"room-mode-select", "parallel_synthesis", "debate", "relay", "btn-promote-kb", "btn-stop-room", "thread-panel", "import-form"} {
		if !strings.Contains(htmlStr, want) {
			t.Fatalf("embedded UI HTML missing %q", want)
		}
	}
	jsRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Method: http.MethodGet, Path: "/apps/workspace-hub-chat/app.js"})
	jsBytes, _ := suitekit.DecodeTransparentBody(jsRes)
	jsStr := string(jsBytes)
	for _, forbidden := range []string{"fetch(", "innerHTML", "outerHTML", "insertAdjacentHTML", "eval(", "EventSource("} {
		if strings.Contains(jsStr, forbidden) {
			t.Fatalf("embedded UI app.js violates L2 strict sandbox/XSS policy (%q)", forbidden)
		}
	}
	for _, want := range []string{"/room-turn", "/room-stop", "/promote-kb", "/compact", "/events", "/reactions", "/retract", "/pin", "/threads/"} {
		if !strings.Contains(jsStr, want) {
			t.Fatalf("embedded UI app.js missing workbench endpoint %q", want)
		}
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func TestHubChatVerifyWSBlockerRegressions(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	owner := extsdk.Principal{UserID: "u-owner", OrgID: "org-1", Role: extsdk.RoleOwner}
	mod := extsdk.Principal{UserID: "u-mod", OrgID: "org-1", Role: extsdk.RoleMember}
	muted := extsdk.Principal{UserID: "u-muted", OrgID: "org-1", Role: extsdk.RoleMember}
	observer := extsdk.Principal{UserID: "u-obs", OrgID: "org-1", Role: extsdk.RoleMember}
	viewer := extsdk.Principal{UserID: "u-viewer", OrgID: "org-1", Role: extsdk.RoleViewer}
	blankOrg := extsdk.Principal{UserID: "u-blank", OrgID: "", Role: extsdk.RoleMember}
	spaceAWriter := extsdk.Principal{
		UserID:     "u-space-a",
		OrgID:      "org-1",
		Role:       extsdk.RoleMember,
		SpaceRoles: map[string]string{"space-a": "write"},
	}

	ch, err := p.Store().CreateConversation(ctx, Conversation{
		OrgID: "org-1", SpaceID: "sp-eng", SpaceSlug: "eng",
		Title: "#eng", Kind: "channel", Visibility: "space", OwnerID: owner.UserID,
	}, []Participant{
		{SubjectType: "user", SubjectID: mod.UserID, Role: "moderator", Status: "active"},
		{SubjectType: "user", SubjectID: muted.UserID, Role: "member", Status: "muted"},
		{SubjectType: "user", SubjectID: observer.UserID, Role: "observer", Status: "active"},
	})
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	chOtherSpace, err := p.Store().CreateConversation(ctx, Conversation{
		OrgID: "org-1", SpaceID: "sp-fin", SpaceSlug: "fin",
		Title: "#fin", Kind: "channel", Visibility: "space", OwnerID: owner.UserID,
	}, nil)
	if err != nil {
		t.Fatalf("CreateConversation other space: %v", err)
	}

	// --- Blocker 1: POST /join cannot unmute, cannot escalate observer, cannot be called by viewer/channel_public, cannot demote owner ---
	rJoinMuted, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: muted, Method: http.MethodPost, Path: "/conversations/" + ch.ID + "/join",
	})
	if rJoinMuted.StatusCode != http.StatusForbidden {
		t.Fatalf("BLOCKER 1: muted user self-unmuted via /join: status=%d", rJoinMuted.StatusCode)
	}
	rJoinViewer, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: viewer, Method: http.MethodPost, Path: "/conversations/" + ch.ID + "/join",
	})
	if rJoinViewer.StatusCode != http.StatusForbidden {
		t.Fatalf("BLOCKER 1: viewer mutated participants via /join: status=%d", rJoinViewer.StatusCode)
	}
	pubPrincipal := extsdk.DerivePublicChannelPrincipal(owner, "sp-eng", nil)
	rJoinPub, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: pubPrincipal, Method: http.MethodPost, Path: "/conversations/" + ch.ID + "/join",
	})
	if rJoinPub.StatusCode != http.StatusForbidden {
		t.Fatalf("BLOCKER 1: channel_public principal mutated participants via /join: status=%d", rJoinPub.StatusCode)
	}
	// Observer calling /join stays observer (no escalation to member)
	rJoinObs, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: observer, Method: http.MethodPost, Path: "/conversations/" + ch.ID + "/join",
	})
	if rJoinObs.StatusCode != http.StatusOK {
		t.Fatalf("observer /join returned %d", rJoinObs.StatusCode)
	}
	obsPart, _ := p.Store().GetParticipant(ctx, ch.ID, "user", observer.UserID)
	if obsPart.Role != "observer" {
		t.Fatalf("BLOCKER 1: observer escalated to %q via /join", obsPart.Role)
	}
	// Owner calling /join keeps owner role
	_, _ = p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner, Method: http.MethodPost, Path: "/conversations/" + ch.ID + "/join",
	})
	ownerPart, _ := p.Store().GetParticipant(ctx, ch.ID, "user", owner.UserID)
	if ownerPart.Role != "owner" {
		t.Fatalf("BLOCKER 1: owner demoted to %q via /join", ownerPart.Role)
	}

	// --- Blocker 2: Case-insensitive "OWNER" check & moderator cannot demote/mute/remove owner ---
	rEscPatch, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: mod, Method: http.MethodPatch, Path: "/conversations/" + ch.ID + "/participants/" + mod.UserID,
		Body: []byte(`{"role":"OWNER"}`),
	})
	if rEscPatch.StatusCode != http.StatusForbidden {
		t.Fatalf("BLOCKER 2: moderator escalated to OWNER via mixed-case PATCH: status=%d", rEscPatch.StatusCode)
	}
	rEscPost, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: mod, Method: http.MethodPost, Path: "/conversations/" + ch.ID + "/participants",
		Body: []byte(`{"subject_type":"user","subject_id":"u-mod","role":"Owner"}`),
	})
	if rEscPost.StatusCode != http.StatusForbidden {
		t.Fatalf("BLOCKER 2: moderator escalated to Owner via mixed-case POST: status=%d", rEscPost.StatusCode)
	}
	rDemoteOwner, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: mod, Method: http.MethodPatch, Path: "/conversations/" + ch.ID + "/participants/" + owner.UserID,
		Body: []byte(`{"role":"member"}`),
	})
	if rDemoteOwner.StatusCode != http.StatusForbidden {
		t.Fatalf("BLOCKER 2: moderator demoted owner via PATCH: status=%d", rDemoteOwner.StatusCode)
	}
	rRemoveOwner, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: mod, Method: http.MethodDelete, Path: "/conversations/" + ch.ID + "/participants/" + owner.UserID,
	})
	if rRemoveOwner.StatusCode != http.StatusForbidden {
		t.Fatalf("BLOCKER 2: moderator removed owner via DELETE: status=%d", rRemoveOwner.StatusCode)
	}
	rPostDemoteOwner, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: mod, Method: http.MethodPost, Path: "/conversations/" + ch.ID + "/participants",
		Body: []byte(`{"subject_type":"user","subject_id":"u-owner","role":"member","status":"muted"}`),
	})
	if rPostDemoteOwner.StatusCode != http.StatusForbidden {
		t.Fatalf("BLOCKER 2: moderator muted/demoted owner via POST /participants: status=%d", rPostDemoteOwner.StatusCode)
	}

	// --- Blocker 3: Caller-supplied id/blank OrgID cannot overwrite existing conv/group; cross-space agent slug hijack blocked ---
	privateDM, _ := p.Store().CreateConversation(ctx, Conversation{
		OrgID: "org-1", SpaceID: "sp-eng", SpaceSlug: "eng",
		Title: "Private Executive DM", Kind: "dm", Visibility: "private", OwnerID: owner.UserID,
	}, nil)
	overwriteBody, _ := json.Marshal(map[string]any{
		"id":         privateDM.ID,
		"org_id":     "org-1",
		"space_slug": "eng",
		"title":      "Hijacked DM",
		"visibility": "space",
	})
	rBlankCreate, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: blankOrg, Method: http.MethodPost, Path: "/conversations", Body: overwriteBody,
	})
	if rBlankCreate.StatusCode != http.StatusForbidden {
		t.Fatalf("BLOCKER 3: blank-OrgID principal created conversation with forged org_id: status=%d", rBlankCreate.StatusCode)
	}
	// Even an authenticated org-1 member supplying privateDM.ID gets a brand new ID, never overwriting privateDM!
	rOverwriteAttempt, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: mod, Method: http.MethodPost, Path: "/conversations", Body: overwriteBody,
	})
	if rOverwriteAttempt.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 with fresh ID, got %d", rOverwriteAttempt.StatusCode)
	}
	var createdConv Conversation
	_ = json.Unmarshal(rOverwriteAttempt.Body, &createdConv)
	if createdConv.ID == privateDM.ID {
		t.Fatalf("BLOCKER 3: caller-supplied id reused/overwrote existing private DM %s", privateDM.ID)
	}
	stillPriv, _ := p.Store().GetConversation(ctx, privateDM.ID)
	if stillPriv.OwnerID != owner.UserID || stillPriv.Visibility != "private" {
		t.Fatalf("BLOCKER 3: private DM was corrupted: %+v", stillPriv)
	}
	// MemoryStore directly rejects duplicate ID with ErrConflict
	if _, err := p.Store().CreateConversation(ctx, Conversation{ID: privateDM.ID, OrgID: "org-1", Title: "dup"}, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("BLOCKER 3: expected ErrConflict on duplicate MemoryStore conv ID, got %v", err)
	}

	// Cross-space agent slug hijack blocked
	_, _ = p.Store().UpsertAgentProfile(ctx, AgentProfile{
		OrgID: "org-1", SpaceID: "sp-b", SpaceSlug: "space-b", Slug: "shared-bot", Name: "Space B Bot",
	})
	hijackAgentBody, _ := json.Marshal(map[string]any{
		"slug":       "shared-bot",
		"name":       "Hijacked By Space A",
		"space_slug": "space-a",
	})
	rHijackAgent, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: spaceAWriter, Method: http.MethodPost, Path: "/agents", Body: hijackAgentBody,
	})
	if rHijackAgent.StatusCode != http.StatusForbidden {
		t.Fatalf("BLOCKER 3: space-a writer hijacked space-b agent profile: status=%d body=%s", rHijackAgent.StatusCode, string(rHijackAgent.Body))
	}
	// ToolUpsertAgentProfile also blocks cross-space hijack
	toolHijackRes, _ := p.ExecuteTool(ctx, extsdk.ToolInvocation{
		ToolName: ToolUpsertAgentProfile, Arguments: hijackAgentBody, Principal: spaceAWriter, SpaceSlug: "space-a",
	})
	if !toolHijackRes.IsError {
		t.Fatalf("BLOCKER 3: ToolUpsertAgentProfile allowed cross-space agent hijack")
	}

	// --- Blocker 4: public_space_id isolation for channel_public principal + archived message edit/retract + oversized PATCH ---
	// DerivePublicChannelPrincipal with empty SpaceSlug and empty SpaceRoles, only public_space_id="sp-eng"
	pubOnlyAttr := extsdk.Principal{
		UserID: "space:sp-eng",
		OrgID:  "org-1",
		Role:   extsdk.RoleChannelPublic,
		Attrs:  map[string]any{"public_space_id": "sp-eng"},
	}
	rPubOwnSpace, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: pubOnlyAttr, Method: http.MethodGet, Path: "/conversations/" + ch.ID,
	})
	if rPubOwnSpace.StatusCode != http.StatusOK {
		t.Fatalf("expected channel_public principal to read own public_space_id channel, got %d", rPubOwnSpace.StatusCode)
	}
	rPubOtherSpace, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: pubOnlyAttr, Method: http.MethodGet, Path: "/conversations/" + chOtherSpace.ID,
	})
	if rPubOtherSpace.StatusCode != http.StatusForbidden {
		t.Fatalf("BLOCKER 4: channel_public principal read another space's channel! status=%d", rPubOtherSpace.StatusCode)
	}
	// Search with channel_public principal must ONLY return sp-eng, never sp-fin
	pubSearch, err := p.Search(ctx, pubOnlyAttr, extsdk.SearchQuery{Query: "", Limit: 20})
	if err != nil {
		t.Fatalf("Search(pubOnlyAttr): %v", err)
	}
	for _, h := range pubSearch.Hits {
		if h.SpaceSlug == "fin" {
			t.Fatalf("BLOCKER 4: channel_public search leaked another space's channel: %+v", h)
		}
	}

	// Archived conversation blocks PATCH edit & DELETE/POST retract, and oversized PATCH returns 413
	m, _ := p.Store().AppendMessage(ctx, Message{ConversationID: ch.ID, SenderType: "user", SenderID: owner.UserID, ContentMD: "initial"})
	oversizeBody, _ := json.Marshal(map[string]string{"content_md": strings.Repeat("a", MaxMessageContentBytes+1)})
	rOversize, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner, Method: http.MethodPatch, Path: fmt.Sprintf("/conversations/%s/messages/%d", ch.ID, m.ID), Body: oversizeBody,
	})
	if rOversize.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("BLOCKER 4: expected 413 for oversized PATCH message, got %d", rOversize.StatusCode)
	}
	archStatus := "archived"
	_, _ = p.Store().UpdateConversation(ctx, ch.ID, UpdateConversationInput{Status: &archStatus})
	rEditArch, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner, Method: http.MethodPatch, Path: fmt.Sprintf("/conversations/%s/messages/%d", ch.ID, m.ID),
		Body: []byte(`{"content_md":"edit while archived"}`),
	})
	if rEditArch.StatusCode != http.StatusConflict {
		t.Fatalf("BLOCKER 4: expected 409 editing message in archived channel, got %d", rEditArch.StatusCode)
	}
	rRetractArch, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner, Method: http.MethodPost, Path: fmt.Sprintf("/conversations/%s/messages/%d/retract", ch.ID, m.ID),
	})
	if rRetractArch.StatusCode != http.StatusConflict {
		t.Fatalf("BLOCKER 4: expected 409 retracting message in archived channel, got %d", rRetractArch.StatusCode)
	}
}

// TestHubChatOpenAPIContractStrictCreateAgentRunAndListRunsStartedAt verifies Blocker 1 from PR #10 review:
// POST /api/v1/agent/runs MUST strictly match fdbase OpenAPI CreateAgentRunInputBody (additionalProperties: false -> HTTP 422),
// and GET /api/v1/agent/runs MUST populate CreatedAt from host AgentRun.started_at.
func TestHubChatOpenAPIContractStrictCreateAgentRunAndListRunsStartedAt(t *testing.T) {
	ctx := context.Background()

	// Strict DTO mirroring /docs/openapi.json CreateAgentRunInputBody (additionalProperties: false).
	type strictCreateAgentRunInputBody struct {
		SpaceID             string   `json:"space_id,omitempty"`
		SpaceSlug           string   `json:"space_slug,omitempty"`
		ConversationID      string   `json:"conversation_id,omitempty"`
		Prompt              string   `json:"prompt,omitempty"`
		Engine              string   `json:"engine,omitempty"`
		ModelAlias          string   `json:"model_alias,omitempty"`
		Mode                string   `json:"mode,omitempty"`
		ExecutionLocality   string   `json:"execution_locality,omitempty"`
		BillingMode         string   `json:"billing_mode,omitempty"`
		ComputeNodeID       string   `json:"compute_node_id,omitempty"`
		ComputeNodeSlug     string   `json:"compute_node_slug,omitempty"`
		WorkDir             string   `json:"work_dir,omitempty"`
		ParentRunID         string   `json:"parent_run_id,omitempty"`
		ThreadRootMessageID *int64   `json:"thread_root_message_id,omitempty"`
		AgentProfileID      string   `json:"agent_profile_id,omitempty"`
		ApprovalMode        string   `json:"approval_mode,omitempty"`
		Locale              string   `json:"locale,omitempty"`
		Temperature         *float64 `json:"temperature,omitempty"`
		ReasoningEffort     string   `json:"reasoning_effort,omitempty"`
		Wait                bool     `json:"wait,omitempty"`
		TimeoutSeconds      int      `json:"timeout_seconds,omitempty"`
	}

	const wantStartedAt = "2026-12-25T11:45:00Z"
	var (
		mu              sync.Mutex
		gotStartBodies  []strictCreateAgentRunInputBody
		gotRawKeyMaps   []map[string]any
		gotGuardHeaders []string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agent/runs":
			var rawBytes json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&rawBytes); err != nil {
				http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
				return
			}
			var strict strictCreateAgentRunInputBody
			dec := json.NewDecoder(strings.NewReader(string(rawBytes)))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&strict); err != nil {
				http.Error(w, "additionalProperties=false violation: "+err.Error(), http.StatusUnprocessableEntity)
				return
			}
			var rawMap map[string]any
			_ = json.Unmarshal(rawBytes, &rawMap)
			mu.Lock()
			gotStartBodies = append(gotStartBodies, strict)
			gotRawKeyMaps = append(gotRawKeyMaps, rawMap)
			gotGuardHeaders = append(gotGuardHeaders, r.Header.Get(HeaderGuardPolicy))
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"run": map[string]any{
					"id":         "33333333-3333-4333-8333-000000000001",
					"status":     "completed",
					"started_at": wantStartedAt,
				},
				"output": "strict contract accepted",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/agent/runs":
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{
						"id":                 "33333333-3333-4333-8333-000000000001",
						"org_id":             "org-1",
						"space_id":           "sp-eng",
						"conversation_id":    "conv-strict-1",
						"owner_node":         "node-1",
						"engine":             "pi",
						"model_alias":        "balanced",
						"mode":               "execute",
						"status":             "completed",
						"session_dir":        "/tmp/sess",
						"execution_locality": "server_process",
						"billing_mode":       "byok_api",
						"started_at":         wantStartedAt,
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := &HTTPHeadlessRunClient{
		BaseURL: srv.URL,
		Token:   "tok-strict",
	}
	rootMsgID := int64(42)
	startResp, err := client.StartRun(ctx, HeadlessRunRequest{
		SpaceID:                "sp-eng",
		SpaceSlug:              "eng",
		ConversationID:         "conv-strict-1",
		Prompt:                 "Verify strict OpenAPI contract",
		Engine:                 "pi",
		ModelAlias:             "balanced",
		Mode:                   "execute",
		BillingMode:            "byok_api",
		AgentProfileID:         "prof-1",
		AgentSlug:              "architect",
		ParentRunID:            "parent-run-1",
		ThreadRootMessageID:    &rootMsgID,
		ApprovalMode:           "auto",
		Wait:                   true,
		TimeoutSeconds:         30,
		TriggeredByUserID:      "u-owner",
		ConversationVisibility: "space",
		EffectivePrincipals:    []string{"space:sp-eng"},
		GuardPolicy:            GuardPolicyDEC20Public,
	})
	if err != nil {
		t.Fatalf("StartRun against strict CreateAgentRunInputBody server failed: %v", err)
	}
	if startResp.RunID != "33333333-3333-4333-8333-000000000001" || startResp.Status != "completed" || startResp.Output != "strict contract accepted" {
		t.Fatalf("unexpected StartRun response: %+v", startResp)
	}

	mu.Lock()
	if len(gotStartBodies) != 1 || len(gotRawKeyMaps) != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 recorded POST /api/v1/agent/runs, got %d", len(gotStartBodies))
	}
	rawKeys := gotRawKeyMaps[0]
	body := gotStartBodies[0]
	guardHdr := gotGuardHeaders[0]
	mu.Unlock()

	for _, forbidden := range []string{"conversation_visibility", "effective_principals", "guard_policy", "agent_slug", "triggered_by_user_id"} {
		if _, exists := rawKeys[forbidden]; exists {
			t.Fatalf("OpenAPI CONTRACT VIOLATION: forbidden property %q sent in POST /api/v1/agent/runs body", forbidden)
		}
	}
	if body.SpaceID != "sp-eng" || body.AgentProfileID != "prof-1" || body.ParentRunID != "parent-run-1" || body.ThreadRootMessageID == nil || *body.ThreadRootMessageID != 42 || !body.Wait || body.TimeoutSeconds != 30 {
		t.Fatalf("allowed wire fields not preserved: %+v", body)
	}
	if guardHdr != GuardPolicyDEC20Public {
		t.Fatalf("expected DECISIONS #20 guard policy in non-body header, got %q", guardHdr)
	}

	runs, err := client.ListRuns(ctx, "sp-eng", "eng", "conv-strict-1")
	if err != nil {
		t.Fatalf("ListRuns failed: %v", err)
	}
	if len(runs) != 1 {
		t.Fatalf("expected 1 run, got %d", len(runs))
	}
	if runs[0].CreatedAt != wantStartedAt {
		t.Fatalf("expected ListRuns to populate CreatedAt from host started_at=%q, got %q", wantStartedAt, runs[0].CreatedAt)
	}
}

// TestHubChatMutedUserCannotSelfUnmuteAndKillSwitchRequiresOrgID verifies Blocker 2 from PR #10 review:
// - Muted user in visibility="space" channel CANNOT clear mute via POST /leave or DELETE /participants/{self}, then POST /join.
// - POST /conversations/kill-switch MUST fail closed with 403 when Principal.OrgID is empty.
func TestHubChatMutedUserCannotSelfUnmuteAndKillSwitchRequiresOrgID(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	owner := extsdk.Principal{UserID: "u-owner", OrgID: "org-1", Role: extsdk.RoleOwner}
	muted := extsdk.Principal{UserID: "u-muted", OrgID: "org-1", Role: extsdk.RoleMember}
	activeMember := extsdk.Principal{UserID: "u-active", OrgID: "org-1", Role: extsdk.RoleMember}
	emptyOrgOwner := extsdk.Principal{UserID: "u-blank-admin", OrgID: "", Role: extsdk.RoleOwner}
	whitespaceOrgAdmin := extsdk.Principal{UserID: "u-ws-admin", OrgID: "   ", Role: extsdk.RoleAdmin}

	ch, err := p.Store().CreateConversation(ctx, Conversation{
		OrgID:      "org-1",
		SpaceID:    "sp-eng",
		SpaceSlug:  "eng",
		Title:      "#public-room",
		Kind:       "channel",
		Visibility: "space",
		OwnerID:    owner.UserID,
	}, []Participant{
		{SubjectType: "user", SubjectID: muted.UserID, Role: "member", Status: "muted"},
		{SubjectType: "user", SubjectID: activeMember.UserID, Role: "member", Status: "active"},
	})
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	mutedPart, err := p.Store().GetParticipant(ctx, ch.ID, "user", muted.UserID)
	if err != nil || mutedPart == nil {
		t.Fatalf("GetParticipant muted: err=%v part=%+v", err, mutedPart)
	}

	// 1. Muted user attempts POST /leave -> MUST return 403, POST /join remains 403, POST /messages remains 403
	rLeave, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: muted, Method: http.MethodPost, Path: "/conversations/" + ch.ID + "/leave",
	})
	if rLeave.StatusCode != http.StatusForbidden {
		t.Fatalf("SECURITY BYPASS: muted user left channel via POST /leave: status=%d body=%s", rLeave.StatusCode, string(rLeave.Body))
	}
	rJoinAfterLeave, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: muted, Method: http.MethodPost, Path: "/conversations/" + ch.ID + "/join",
	})
	if rJoinAfterLeave.StatusCode != http.StatusForbidden {
		t.Fatalf("SECURITY BYPASS: muted user rejoined after /leave: status=%d", rJoinAfterLeave.StatusCode)
	}

	// 2. Muted user attempts DELETE /participants/{self_user_id} and DELETE /participants/{self_row_id} -> both MUST return 403
	for label, pid := range map[string]string{"user_id": muted.UserID, "row_id": mutedPart.ID} {
		rDel, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
			Principal: muted, Method: http.MethodDelete, Path: "/conversations/" + ch.ID + "/participants/" + pid,
		})
		if rDel.StatusCode != http.StatusForbidden {
			t.Fatalf("SECURITY BYPASS: muted user self-deleted via DELETE /participants/{%s}: status=%d body=%s", label, rDel.StatusCode, string(rDel.Body))
		}
	}
	rJoinAfterDel, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: muted, Method: http.MethodPost, Path: "/conversations/" + ch.ID + "/join",
	})
	if rJoinAfterDel.StatusCode != http.StatusForbidden {
		t.Fatalf("SECURITY BYPASS: muted user rejoined after self-delete attempt: status=%d", rJoinAfterDel.StatusCode)
	}
	rPostMuted, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: muted, Method: http.MethodPost, Path: "/conversations/" + ch.ID + "/messages",
		Body: []byte(`{"content_md":"bypassed mute"}`),
	})
	if rPostMuted.StatusCode != http.StatusForbidden {
		t.Fatalf("SECURITY BYPASS: muted user posted message: status=%d", rPostMuted.StatusCode)
	}

	// Non-muted active member can still leave and rejoin normally
	rActiveLeave, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: activeMember, Method: http.MethodPost, Path: "/conversations/" + ch.ID + "/leave",
	})
	if rActiveLeave.StatusCode != http.StatusOK {
		t.Fatalf("expected active member POST /leave to succeed, got %d (%s)", rActiveLeave.StatusCode, string(rActiveLeave.Body))
	}
	rActiveRejoin, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: activeMember, Method: http.MethodPost, Path: "/conversations/" + ch.ID + "/join",
	})
	if rActiveRejoin.StatusCode != http.StatusOK {
		t.Fatalf("expected active member POST /join after leave to succeed, got %d (%s)", rActiveRejoin.StatusCode, string(rActiveRejoin.Body))
	}

	// 3. POST /conversations/kill-switch MUST fail closed with 403 when OrgID is empty or whitespace
	for name, pr := range map[string]extsdk.Principal{"empty_org": emptyOrgOwner, "whitespace_org": whitespaceOrgAdmin} {
		rKill, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
			Principal: pr, Method: http.MethodPost, Path: "/conversations/kill-switch",
			Body: []byte(`{"reason":"cross-org attempt"}`),
		})
		if rKill.StatusCode != http.StatusForbidden {
			t.Fatalf("SECURITY BYPASS: kill-switch with %s returned %d (expected 403)", name, rKill.StatusCode)
		}
	}
}
