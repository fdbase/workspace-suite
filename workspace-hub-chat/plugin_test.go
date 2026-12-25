package hubchat

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

func TestHubChatManifestAndZeroAgentRunsCoupling(t *testing.T) {
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	if p.Manifest().Storage.SchemaName != SchemaName {
		t.Fatalf("expected schema %q, got %q", SchemaName, p.Manifest().Storage.SchemaName)
	}
	for _, forbidden := range []string{
		"REFERENCES organizations",
		"REFERENCES spaces",
		"REFERENCES users",
		"REFERENCES agent_runs",
		"REFERENCES public.",
		"CREATE TABLE IF NOT EXISTS app_workspace_hub_chat.agent_runs",
		"CREATE TABLE IF NOT EXISTS agent_runs",
	} {
		if strings.Contains(embeddedMigrationSQL, forbidden) {
			t.Fatalf("migration violates isolation redline (%q)", forbidden)
		}
	}
}

func TestHubChatDECISIONS20PublicChannelGuardAndHeadlessRunAPI(t *testing.T) {
	ctx := context.Background()

	var (
		mu             sync.Mutex
		capturedBody   createAgentRunWireBody
		gotToken       string
		gotVisibility  string
		gotGuardPolicy string
		gotPrincipals  string
	)
	hostAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/agent/runs" || r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var wire createAgentRunWireBody
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&wire); err != nil {
			http.Error(w, "unknown or invalid field: "+err.Error(), http.StatusUnprocessableEntity)
			return
		}
		mu.Lock()
		gotToken = r.Header.Get(wireclient.HeaderPluginToken)
		gotVisibility = r.Header.Get(HeaderConversationVisibility)
		gotGuardPolicy = r.Header.Get(HeaderGuardPolicy)
		gotPrincipals = r.Header.Get(HeaderEffectivePrincipals)
		capturedBody = wire
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(HeadlessRunResponse{
			RunID:   "run-headless-001",
			Status:  "queued",
			Summary: "Thinking...",
		})
	}))
	defer hostAPI.Close()

	p, err := NewPlugin(Config{
		HostAPIURL:   hostAPI.URL,
		HostAPIToken: "plugin-secret-tok",
	})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	owner := extsdk.Principal{
		UserID: "u-owner",
		OrgID:  "org-1",
		Role:   extsdk.RoleOwner,
		Scopes: []string{"*"},
	}

	// Register an agent profile
	if _, err := p.Store().UpsertAgentProfile(ctx, AgentProfile{
		OrgID:      "org-1",
		SpaceID:    "sp-eng",
		SpaceSlug:  "eng",
		Slug:       "architect",
		Name:       "Chief Architect",
		Engine:     "pi",
		ModelAlias: "balanced",
	}); err != nil {
		t.Fatalf("UpsertAgentProfile: %v", err)
	}

	// Create a PUBLIC #channel (visibility == "space")
	ch, err := p.Store().CreateConversation(ctx, Conversation{
		OrgID:      "org-1",
		SpaceID:    "sp-eng",
		SpaceSlug:  "eng",
		Title:      "#general",
		Kind:       "channel",
		Visibility: "space",
		OwnerID:    owner.UserID,
	}, nil)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	// Trigger Headless Agent Run as OWNER inside a public #channel -> DECISIONS #20 MUST narrow principals!
	body, _ := json.Marshal(map[string]string{
		"agent_slug": "architect",
		"prompt":     "Summarize Q4 architecture milestones",
	})
	httpRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: owner,
		Method:    http.MethodPost,
		Path:      "/conversations/" + ch.ID + "/trigger-run",
		Body:      body,
	})
	if err != nil || httpRes.StatusCode != http.StatusAccepted {
		t.Fatalf("trigger-run failed: err=%v res=%+v", err, httpRes)
	}

	mu.Lock()
	bodyCopy := capturedBody
	tokCopy := gotToken
	visCopy := gotVisibility
	guardCopy := gotGuardPolicy
	princCopy := gotPrincipals
	mu.Unlock()

	if tokCopy != "plugin-secret-tok" {
		t.Fatalf("expected X-FDBase-Plugin-Token forwarded, got %q", tokCopy)
	}
	if bodyCopy.SpaceID != "sp-eng" || bodyCopy.ConversationID != ch.ID {
		t.Fatalf("unexpected wire body: %+v", bodyCopy)
	}
	if visCopy != "space" || guardCopy != GuardPolicyDEC20Public {
		t.Fatalf("DECISIONS #20 violation: expected public guard headers, got vis=%q guard=%q", visCopy, guardCopy)
	}
	if princCopy != "space:sp-eng" {
		t.Fatalf("DECISIONS #20 VIOLATION: owner in public #channel MUST be narrowed strictly to 'space:sp-eng', got %q", princCopy)
	}
	var triggerOut TriggerAgentRunResult
	if err := json.Unmarshal(httpRes.Body, &triggerOut); err != nil {
		t.Fatalf("unmarshal trigger-run response: %v", err)
	}
	if triggerOut.Scope.GuardPolicy != GuardPolicyDEC20Public || len(triggerOut.Scope.EffectivePrincipals) != 1 || triggerOut.Scope.EffectivePrincipals[0] != "space:sp-eng" {
		t.Fatalf("DECISIONS #20 VIOLATION in response scope: %+v", triggerOut.Scope)
	}

	// Deliver agent.run.finished CloudEvent -> completes soft-referenced run message
	finishData, _ := json.Marshal(map[string]any{
		"run_id":     "run-headless-001",
		"status":     "completed",
		"content_md": "All four Workspace Suite sidecars passed conformance.",
	})
	if err := p.HandleEvent(ctx, &extsdk.DomainEvent{
		Type: extsdk.EventAgentRunFinished,
		Data: finishData,
	}); err != nil {
		t.Fatalf("HandleEvent agent.run.finished: %v", err)
	}
	msgs, err := p.Store().ListMessages(ctx, ch.ID, 10)
	if err != nil || len(msgs) != 1 || msgs[0].Status != "complete" || !strings.Contains(msgs[0].ContentMD, "conformance") {
		t.Fatalf("expected completed run message, got err=%v msgs=%+v", err, msgs)
	}

	// Unread count & mark read
	unreadBefore, _ := p.Store().GetUnreadCount(ctx, ch.ID, "u-member")
	if unreadBefore != 1 {
		t.Fatalf("expected unread=1 before mark read, got %d", unreadBefore)
	}
	unreadAfter, err := p.Store().MarkRead(ctx, ch.ID, "u-member", msgs[0].Seq, msgs[0].ID)
	if err != nil || unreadAfter != 0 {
		t.Fatalf("expected unread=0 after mark read, got unread=%d err=%v", unreadAfter, err)
	}

	// Private DM isolation check
	dm, err := p.Store().CreateConversation(ctx, Conversation{
		OrgID:      "org-1",
		SpaceID:    "sp-eng",
		SpaceSlug:  "eng",
		Title:      "Private DM",
		Kind:       "dm",
		Visibility: "private",
		OwnerID:    owner.UserID,
	}, nil)
	if err != nil {
		t.Fatalf("CreateConversation DM: %v", err)
	}
	outsider := extsdk.Principal{UserID: "u-outsider", OrgID: "org-1", Role: extsdk.RoleMember}
	if _, err := p.ResolveResource(ctx, outsider, ConversationURI("eng", dm.ID)); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for outsider resolving private DM, got %v", err)
	}
	resolvedCh, err := p.ResolveResource(ctx, outsider, ConversationURI("eng", ch.ID))
	if err != nil || resolvedCh.Metadata["guard_policy"] != GuardPolicyDEC20Public {
		t.Fatalf("expected public channel resolvable with dec20 guard, got err=%v res=%+v", err, resolvedCh)
	}
	resolvedAgent, err := p.ResolveResource(ctx, outsider, AgentProfileURI("eng", "architect"))
	if err != nil || resolvedAgent.Kind != "agent" {
		t.Fatalf("expected agent profile resolvable, got err=%v res=%+v", err, resolvedAgent)
	}

	// Space deleted purges channels, groups, agents
	delRaw, _ := json.Marshal(map[string]string{"space_id": "sp-eng", "space_slug": "eng"})
	if err := p.HandleEvent(ctx, &extsdk.DomainEvent{Type: extsdk.EventSpaceDeleted, Data: delRaw}); err != nil {
		t.Fatalf("HandleEvent space.deleted: %v", err)
	}
	if _, err := p.Store().GetConversation(ctx, ch.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected conversation purged after space.deleted, got %v", err)
	}
}

func TestHubChatMarkReadCannotSelfJoinPrivateConversation(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	alice := extsdk.Principal{UserID: "u-alice", OrgID: "org-1", Role: extsdk.RoleMember}
	attacker := extsdk.Principal{UserID: "u-attacker", OrgID: "org-1", Role: extsdk.RoleMember}

	dm, err := p.Store().CreateConversation(ctx, Conversation{
		OrgID:      "org-1",
		SpaceID:    "sp-sec",
		SpaceSlug:  "sec",
		Title:      "Executive DM",
		Kind:       "dm",
		Visibility: "private",
		OwnerID:    alice.UserID,
	}, nil)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	// Attacker tries hub.mark_read on private DM -> MUST fail and MUST NOT insert attacker into participants
	args, _ := json.Marshal(map[string]any{"conversation_id": dm.ID, "last_read_seq": 1})
	res, err := p.ExecuteTool(ctx, extsdk.ToolInvocation{
		ToolName:  ToolMarkRead,
		Arguments: args,
		Principal: attacker,
	})
	if err != nil {
		t.Fatalf("ExecuteTool hub.mark_read unexpected err: %v", err)
	}
	if !res.IsError {
		t.Fatalf("PRIVILEGE ESCALATION: non-member hub.mark_read succeeded on private DM: %+v", res)
	}

	// Attacker must still NOT be a participant and MUST remain blocked from resolving or posting
	isPart, _ := p.Store().IsParticipant(ctx, dm.ID, attacker.UserID)
	if isPart {
		t.Fatalf("PRIVILEGE ESCALATION: attacker became participant via hub.mark_read")
	}
	if _, err := p.ResolveResource(ctx, attacker, ConversationURI("sec", dm.ID)); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden after blocked mark_read, got %v", err)
	}

	// Anonymous principal (empty UserID) must also be rejected on hub.mark_read and HTTP /read
	anon := extsdk.Principal{OrgID: "org-1"}
	anonRes, err := p.ExecuteTool(ctx, extsdk.ToolInvocation{
		ToolName:  ToolMarkRead,
		Arguments: args,
		Principal: anon,
	})
	if err != nil || !anonRes.IsError {
		t.Fatalf("expected anonymous hub.mark_read to be rejected, err=%v res=%+v", err, anonRes)
	}
}

func TestHubChatStaticUICSPAndAPIProxyContract(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	htmlRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method: http.MethodGet,
		Path:   "/apps/workspace-hub-chat/index.html",
	})
	if err != nil || htmlRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /apps/workspace-hub-chat/index.html failed: err=%v res=%+v", err, htmlRes)
	}
	if htmlRes.Headers["Content-Security-Policy"] != suitekit.StaticAssetCSP {
		t.Fatalf("unexpected CSP: %q", htmlRes.Headers["Content-Security-Policy"])
	}
	htmlBytes, err := suitekit.DecodeTransparentBody(htmlRes)
	if err != nil {
		t.Fatalf("decode HTML: %v", err)
	}
	html := string(htmlBytes)
	for _, want := range []string{`href="./tone.css"`, `src="./suite-bridge.js"`, `src="./app.js"`, `message-list`, `agent-run-form`, `unread-badge`} {
		if !strings.Contains(html, want) {
			t.Fatalf("hub-chat HTML missing %q", want)
		}
	}
	for _, forbidden := range []string{"https://", "http://", "onclick="} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("hub-chat HTML violates zero-CDN / CSP rule (%q)", forbidden)
		}
	}

	jsRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method: http.MethodGet,
		Path:   "/apps/workspace-hub-chat/app.js",
	})
	if err != nil || jsRes.StatusCode != http.StatusOK {
		t.Fatalf("GET app.js failed: err=%v res=%+v", err, jsRes)
	}
	jsBytes, _ := suitekit.DecodeTransparentBody(jsRes)
	js := string(jsBytes)
	for _, want := range []string{`createClient("workspace-hub-chat")`, `/conversations`, `/messages`, `/read`, `/trigger-run`} {
		if !strings.Contains(js, want) {
			t.Fatalf("hub-chat app.js missing %q", want)
		}
	}
	if strings.Contains(js, "fetch(") {
		t.Fatalf("hub-chat app.js must use MessageChannel api_proxy instead of direct fetch()")
	}
}
