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
		mu          sync.Mutex
		capturedReq HeadlessRunRequest
		gotToken    string
	)
	hostAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/agent/runs" || r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mu.Lock()
		gotToken = r.Header.Get(wireclient.HeaderPluginToken)
		_ = json.NewDecoder(r.Body).Decode(&capturedReq)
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
	reqCopy := capturedReq
	tokCopy := gotToken
	mu.Unlock()

	if tokCopy != "plugin-secret-tok" {
		t.Fatalf("expected X-FDBase-Plugin-Token forwarded, got %q", tokCopy)
	}
	if reqCopy.ConversationVisibility != "space" || reqCopy.GuardPolicy != GuardPolicyDEC20Public {
		t.Fatalf("DECISIONS #20 violation: expected public guard, got %+v", reqCopy)
	}
	if len(reqCopy.EffectivePrincipals) != 1 || reqCopy.EffectivePrincipals[0] != "space:sp-eng" {
		t.Fatalf("DECISIONS #20 VIOLATION: owner in public #channel MUST be narrowed strictly to ['space:sp-eng'], got %v", reqCopy.EffectivePrincipals)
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
