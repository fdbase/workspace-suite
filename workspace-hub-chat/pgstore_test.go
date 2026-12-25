package hubchat

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

func requirePGTestDSN(t *testing.T) string {
	t.Helper()
	for _, key := range []string{"WORKSPACE_TEST_DATABASE_URL", suitekit.EnvPluginDatabaseURL, "TEST_DATABASE_URL"} {
		if dsn := strings.TrimSpace(os.Getenv(key)); dsn != "" {
			return dsn
		}
	}
	if strings.TrimSpace(os.Getenv("WORKSPACE_REQUIRE_PG_TESTS")) == "1" {
		t.Fatal("WORKSPACE_REQUIRE_PG_TESTS=1 is set but no WORKSPACE_TEST_DATABASE_URL was provided")
	}
	t.Skip("skipping PGStore integration test: set WORKSPACE_TEST_DATABASE_URL to run against PostgreSQL 17")
	return ""
}

func TestHubChatPGStoreEndToEnd(t *testing.T) {
	dsn := requirePGTestDSN(t)
	ctx := context.Background()

	// Idempotent migration check.
	st1, err := NewPGStore(ctx, dsn)
	if err != nil {
		t.Fatalf("NewPGStore (1st): %v", err)
	}
	st1.Close()

	store, err := NewPGStore(ctx, dsn)
	if err != nil {
		t.Fatalf("NewPGStore (2nd): %v", err)
	}
	defer store.Close()

	if err := store.Ping(ctx); err != nil {
		t.Fatalf("PGStore.Ping: %v", err)
	}

	// Verify zero cross-public FKs and ZERO agent_runs table in app_workspace_hub_chat.
	var badFKCount, agentRunsTableCount int
	if err := store.pool.QueryRow(ctx, `
SELECT count(*)
FROM pg_constraint c
JOIN pg_class src ON src.oid = c.conrelid
JOIN pg_namespace src_ns ON src_ns.oid = src.relnamespace
JOIN pg_class dst ON dst.oid = c.confrelid
JOIN pg_namespace dst_ns ON dst_ns.oid = dst.relnamespace
WHERE c.contype = 'f'
  AND src_ns.nspname = $1
  AND dst_ns.nspname <> $1`, SchemaName).Scan(&badFKCount); err != nil {
		t.Fatalf("inspect pg_constraint: %v", err)
	}
	if badFKCount != 0 {
		t.Fatalf("expected 0 cross-schema FKs in %s, found %d", SchemaName, badFKCount)
	}
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM pg_tables WHERE schemaname=$1 AND tablename='agent_runs'`, SchemaName).Scan(&agentRunsTableCount); err != nil || agentRunsTableCount != 0 {
		t.Fatalf("agent_runs table MUST NOT exist in %s, err=%v count=%d", SchemaName, err, agentRunsTableCount)
	}

	orgID := suitekit.NewUUID()
	spaceID := suitekit.NewUUID()
	ownerID := suitekit.NewUUID()
	memberID := suitekit.NewUUID()
	attackerID := suitekit.NewUUID()
	spaceSlug := "pg-hub-" + suitekit.NewUUID()[:8]
	t.Cleanup(func() {
		_, _ = store.DeleteBySpace(context.Background(), spaceID, spaceSlug)
	})

	if _, err := store.GetConversation(ctx, "not-a-uuid"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for non-UUID conversation id, got %v", err)
	}
	if _, err := store.ListMessages(ctx, suitekit.NewUUID(), 10); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for ListMessages on missing conversation, got %v", err)
	}

	// Groups & Agent Profiles.
	grp, err := store.CreateGroup(ctx, ConversationGroup{
		OrgID:     orgID,
		SpaceID:   spaceID,
		SpaceSlug: spaceSlug,
		Name:      "Engineering Channels",
		SortOrder: 1,
	})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	groups, err := store.ListGroups(ctx, spaceSlug)
	if err != nil || len(groups) != 1 || groups[0].ID != grp.ID {
		t.Fatalf("ListGroups: err=%v groups=%+v", err, groups)
	}

	agentSlug := "pg-arch-" + suitekit.NewUUID()[:6]
	if _, err := store.UpsertAgentProfile(ctx, AgentProfile{
		OrgID:      orgID,
		SpaceID:    spaceID,
		SpaceSlug:  spaceSlug,
		Slug:       agentSlug,
		Name:       "PG Architect",
		Engine:     "pi",
		ModelAlias: "balanced",
		CreatedBy:  ownerID,
	}); err != nil {
		t.Fatalf("UpsertAgentProfile: %v", err)
	}

	// Public channel & messages + thread reply + read cursor monotonicity.
	ch, err := store.CreateConversation(ctx, Conversation{
		OrgID:      orgID,
		SpaceID:    spaceID,
		SpaceSlug:  spaceSlug,
		GroupID:    grp.ID,
		Title:      "#pg-general",
		Topic:      "PG17 channel topic",
		Kind:       "channel",
		Visibility: "space",
		OwnerID:    ownerID,
	}, []Participant{{SubjectType: "user", SubjectID: memberID, Role: "member", DisplayName: "Bob"}})
	if err != nil {
		t.Fatalf("CreateConversation channel: %v", err)
	}

	m1, err := store.AppendMessage(ctx, Message{
		ConversationID: ch.ID,
		SenderType:     "user",
		SenderID:       ownerID,
		ContentMD:      "Hello PG17 unique keyword NEBULA77",
	})
	if err != nil || m1.Seq != 1 || m1.CompletedAt == nil {
		t.Fatalf("AppendMessage m1: err=%v m1=%+v", err, m1)
	}
	m2, err := store.AppendMessage(ctx, Message{
		ConversationID:  ch.ID,
		SenderType:      "user",
		SenderID:        memberID,
		ContentMD:       "Thread reply on m1",
		ParentMessageID: m1.ID,
	})
	if err != nil || m2.Seq != 2 {
		t.Fatalf("AppendMessage m2: err=%v m2=%+v", err, m2)
	}
	m3, err := store.AppendMessage(ctx, Message{
		ConversationID: ch.ID,
		SenderType:     "user",
		SenderID:       memberID,
		ContentMD:      "Third message",
	})
	if err != nil || m3.Seq != 3 {
		t.Fatalf("AppendMessage m3: err=%v m3=%+v", err, m3)
	}

	// ListMessages(limit=2) must return the LATEST 2 messages in ascending seq order (seq 2, 3).
	latest, err := store.ListMessages(ctx, ch.ID, 2)
	if err != nil || len(latest) != 2 || latest[0].Seq != 2 || latest[1].Seq != 3 {
		t.Fatalf("ListMessages(limit=2) expected seq [2,3], got err=%v msgs=%+v", err, latest)
	}

	// MarkRead at seq 3 -> unread 0; out-of-order MarkRead at seq 1 must keep unread 0 (monotonic cursor).
	unread, err := store.MarkRead(ctx, ch.ID, memberID, 3, m1.ID)
	if err != nil || unread != 0 {
		t.Fatalf("MarkRead(seq=3): unread=%d err=%v", unread, err)
	}
	unreadRegress, err := store.MarkRead(ctx, ch.ID, memberID, 1, m1.ID)
	if err != nil || unreadRegress != 0 {
		t.Fatalf("MarkRead(out-of-order seq=1) must remain unread=0, got unread=%d err=%v", unreadRegress, err)
	}

	// SearchConversations with nil spaceSlugs AND message content match.
	nilHits, err := store.SearchConversations(ctx, "pg-general", nil, 10)
	if err != nil || len(nilHits) == 0 {
		t.Fatalf("SearchConversations(nil spaceSlugs) failed: err=%v hits=%+v", err, nilHits)
	}
	msgHits, err := store.SearchConversations(ctx, "NEBULA77", []string{spaceSlug}, 10)
	if err != nil || len(msgHits) != 1 || msgHits[0].ID != ch.ID {
		t.Fatalf("SearchConversations(message content match) failed: err=%v hits=%+v", err, msgHits)
	}

	// Wire Plugin with PGStore and test Headless Run + agent.run.finished + private DM ACL.
	runID := suitekit.NewUUID()
	hostAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(HeadlessRunResponse{RunID: runID, Status: "queued", Summary: "Running..."})
	}))
	defer hostAPI.Close()

	plug, err := NewPlugin(Config{
		Store:        store,
		HostAPIURL:   hostAPI.URL,
		HostAPIToken: "pg-hub-token",
	})
	if err != nil {
		t.Fatalf("NewPlugin(PGStore): %v", err)
	}

	owner := extsdk.Principal{UserID: ownerID, OrgID: orgID, Role: extsdk.RoleOwner}
	res, err := plug.TriggerAgentRun(ctx, owner, ch.ID, agentSlug, "Summarize PG17 status")
	if err != nil || res.Scope.GuardPolicy != GuardPolicyDEC20Public {
		t.Fatalf("TriggerAgentRun over PGStore failed: err=%v res=%+v", err, res)
	}
	finishRaw, _ := json.Marshal(map[string]any{"run_id": runID, "status": "completed", "content_md": "All PG17 checks green."})
	if err := plug.HandleEvent(ctx, &extsdk.DomainEvent{Type: extsdk.EventAgentRunFinished, Data: finishRaw}); err != nil {
		t.Fatalf("HandleEvent agent.run.finished over PGStore: %v", err)
	}

	// Private DM isolation + non-UUID IsParticipant check.
	dm, err := store.CreateConversation(ctx, Conversation{
		OrgID:      orgID,
		SpaceID:    spaceID,
		SpaceSlug:  spaceSlug,
		Title:      "PG17 Private DM",
		Kind:       "dm",
		Visibility: "private",
		OwnerID:    ownerID,
	}, nil)
	if err != nil {
		t.Fatalf("CreateConversation DM: %v", err)
	}
	if ok, err := store.IsParticipant(ctx, dm.ID, "non-uuid-user"); err != nil || ok {
		t.Fatalf("expected non-UUID userID to return false cleanly, ok=%v err=%v", ok, err)
	}
	attacker := extsdk.Principal{UserID: attackerID, OrgID: orgID, Role: extsdk.RoleMember}
	markArgs, _ := json.Marshal(map[string]any{"conversation_id": dm.ID, "last_read_seq": 1})
	toolRes, err := plug.ExecuteTool(ctx, extsdk.ToolInvocation{ToolName: ToolMarkRead, Arguments: markArgs, Principal: attacker})
	if err != nil || !toolRes.IsError {
		t.Fatalf("expected attacker mark_read rejected on private DM over PGStore, err=%v res=%+v", err, toolRes)
	}

	// DeleteBySpace with non-UUID spaceID cleans up conversations, groups, and agent profiles.
	removed, err := store.DeleteBySpace(ctx, "non-uuid-space", spaceSlug)
	if err != nil || removed < 4 {
		t.Fatalf("DeleteBySpace(non-uuid, slug) expected >=4 rows (2 convs + 1 group + 1 agent), got removed=%d err=%v", removed, err)
	}
	if _, err := store.GetConversation(ctx, ch.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected channel purged after DeleteBySpace, got %v", err)
	}
}
