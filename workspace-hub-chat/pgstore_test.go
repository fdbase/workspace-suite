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
	"time"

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
	if err := store.pool.RawPool().QueryRow(ctx, `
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
	if err := store.pool.RawPool().QueryRow(ctx, `SELECT count(*) FROM pg_tables WHERE schemaname=$1 AND tablename='agent_runs'`, SchemaName).Scan(&agentRunsTableCount); err != nil || agentRunsTableCount != 0 {
		t.Fatalf("agent_runs table MUST NOT exist in %s, err=%v count=%d", SchemaName, err, agentRunsTableCount)
	}

	orgID := suitekit.NewUUID()
	spaceID := suitekit.NewUUID()
	ownerID := suitekit.NewUUID()
	memberID := suitekit.NewUUID()
	attackerID := suitekit.NewUUID()
	spaceSlug := "pg-hub-" + suitekit.NewUUID()[:8]
	ctx = suitekit.WithTenantContext(ctx, orgID, "")
	t.Cleanup(func() {
		_, _ = store.DeleteBySpace(suitekit.WithTenantContext(context.Background(), orgID, ""), spaceID, spaceSlug)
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

func TestHubChatPGStoreSecurityPaginationSearchAndListenNotify(t *testing.T) {
	dsn := requirePGTestDSN(t)
	ctx := context.Background()

	store1, err := NewPGStore(ctx, dsn)
	if err != nil {
		t.Fatalf("NewPGStore 1: %v", err)
	}
	defer store1.Close()

	store2, err := NewPGStore(ctx, dsn)
	if err != nil {
		t.Fatalf("NewPGStore 2: %v", err)
	}
	defer store2.Close()

	org1 := suitekit.NewUUID()
	org2 := suitekit.NewUUID()
	space1 := suitekit.NewUUID()
	space2 := suitekit.NewUUID()
	owner1 := suitekit.NewUUID()
	member1 := suitekit.NewUUID()
	slug1 := "pg-sec1-" + suitekit.NewUUID()[:8]
	slug2 := "pg-sec2-" + suitekit.NewUUID()[:8]
	ctx = suitekit.WithTenantContext(ctx, org1, "")
	org2Ctx := suitekit.WithTenantContext(context.Background(), org2, "")
	t.Cleanup(func() {
		_, _ = store1.DeleteBySpace(suitekit.WithTenantContext(context.Background(), org1, ""), space1, slug1)
		_, _ = store1.DeleteBySpace(suitekit.WithTenantContext(context.Background(), org2, ""), space2, slug2)
	})

	// 1. GetAgentProfileBySlug strict org_id isolation (same slug across 2 orgs)
	sharedSlug := "arch-" + suitekit.NewUUID()[:6]
	p1, err := store1.UpsertAgentProfile(ctx, AgentProfile{
		OrgID: org1, SpaceID: space1, SpaceSlug: slug1, Slug: sharedSlug, Name: "Org1 Arch", Engine: "pi",
	})
	if err != nil {
		t.Fatalf("UpsertAgentProfile org1: %v", err)
	}
	p2, err := store1.UpsertAgentProfile(org2Ctx, AgentProfile{
		OrgID: org2, SpaceID: space2, SpaceSlug: slug2, Slug: sharedSlug, Name: "Org2 Arch", Engine: "pi",
	})
	if err != nil {
		t.Fatalf("UpsertAgentProfile org2: %v", err)
	}
	if p1.ID == p2.ID {
		t.Fatalf("expected distinct agent profile IDs across orgs")
	}
	got1, err := store1.GetAgentProfileBySlug(ctx, org1, sharedSlug)
	if err != nil || got1.Name != "Org1 Arch" {
		t.Fatalf("org1 lookup failed: err=%v got=%+v", err, got1)
	}
	got2, err := store1.GetAgentProfileBySlug(org2Ctx, org2, sharedSlug)
	if err != nil || got2.Name != "Org2 Arch" {
		t.Fatalf("org2 lookup failed: err=%v got=%+v", err, got2)
	}
	unrelatedOrg := suitekit.NewUUID()
	if _, err := store1.GetAgentProfileBySlug(suitekit.WithTenantContext(context.Background(), unrelatedOrg, ""), unrelatedOrg, sharedSlug); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for unrelated org, got %v", err)
	}

	// 2. AppendMessage persists SenderID (UUID + non-UUID slug) & ListMessages paginates latest 100 of 125
	ch, err := store1.CreateConversation(ctx, Conversation{
		OrgID: org1, SpaceID: space1, SpaceSlug: slug1,
		Title: "#pg-pagination", Kind: "channel", Visibility: "space", OwnerID: owner1,
	}, []Participant{{SubjectType: "user", SubjectID: member1, Role: "member"}})
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	// Start PG LISTEN/NOTIFY listener on store2 before appending messages on store1
	notifCh := make(chan PGNotifyPayload, 16)
	listenCtx, listenCancel := context.WithCancel(ctx)
	defer listenCancel()
	go func() {
		_ = store2.StartListener(listenCtx, func(n PGNotifyPayload) {
			if n.ConversationID == ch.ID {
				select {
				case notifCh <- n:
				default:
				}
			}
		})
	}()
	// Give LISTEN a moment to attach
	mFirst, err := store1.AppendMessage(ctx, Message{
		ConversationID: ch.ID, SenderType: "user", SenderID: owner1, ContentMD: "Message 1 with token QUANTUM99",
	})
	if err != nil {
		t.Fatalf("AppendMessage 1: %v", err)
	}
	if _, err := store1.AppendMessage(ctx, Message{
		ConversationID: ch.ID, SenderType: "agent", SenderID: sharedSlug, ContentMD: "Agent reply 2",
	}); err != nil {
		t.Fatalf("AppendMessage 2: %v", err)
	}
	for i := 3; i <= 125; i++ {
		if _, err := store1.AppendMessage(ctx, Message{
			ConversationID: ch.ID, SenderType: "user", SenderID: member1, ContentMD: "Bulk message",
		}); err != nil {
			t.Fatalf("AppendMessage %d: %v", i, err)
		}
	}

	// Verify latest 100 returns seq 26..125 AND persists SenderID
	latest100, err := store1.ListMessages(ctx, ch.ID, 100)
	if err != nil || len(latest100) != 100 || latest100[0].Seq != 26 || latest100[99].Seq != 125 {
		t.Fatalf("expected latest 100 seq [26..125], got err=%v len=%d", err, len(latest100))
	}
	if latest100[99].SenderID != member1 {
		t.Fatalf("PGStore.AppendMessage dropped SenderID: want %s got %q", member1, latest100[99].SenderID)
	}
	// Verify cursor pagination BeforeSeq=26 returns 1..25 with both UUID & agent slug SenderID preserved
	older, err := store1.ListMessagesPage(ctx, ch.ID, MessageListFilter{BeforeSeq: 26, Limit: 50})
	if err != nil || len(older) != 25 || older[0].Seq != 1 || older[0].SenderID != owner1 || older[1].SenderID != sharedSlug {
		t.Fatalf("BeforeSeq pagination/SenderID failed: err=%v len=%d first=%+v second=%+v", err, len(older), older[0], older[1])
	}

	// Verify PG LISTEN/NOTIFY cross-instance notification arrived on store2
	select {
	case n := <-notifCh:
		if n.ConversationID != ch.ID || n.EventType != "message.created" {
			t.Fatalf("unexpected PG NOTIFY payload: %+v", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for PG LISTEN/NOTIFY event")
	}

	// 3. SearchConversationsAuthorized: uses search_tokens AND filters authorization BEFORE LIMIT
	// Create 3 newer private conversations belonging to owner1 that match QUANTUM99 (member1 is NOT a participant)
	for i := 0; i < 3; i++ {
		priv, err := store1.CreateConversation(ctx, Conversation{
			OrgID: org1, SpaceID: space1, SpaceSlug: slug1,
			Title: "Private QUANTUM99", Kind: "dm", Visibility: "private", OwnerID: owner1,
		}, nil)
		if err != nil {
			t.Fatalf("CreateConversation priv %d: %v", i, err)
		}
		_, _ = store1.AppendMessage(ctx, Message{
			ConversationID: priv.ID, SenderType: "user", SenderID: owner1, ContentMD: "Top secret QUANTUM99",
		})
	}
	hits, err := store1.SearchConversationsAuthorized(ctx, ConversationSearchFilter{
		Query:      "QUANTUM99",
		OrgID:      org1,
		UserID:     member1,
		SpaceSlugs: []string{slug1},
		Limit:      1,
	})
	if err != nil || len(hits) != 1 || hits[0].ID != ch.ID {
		t.Fatalf("PGStore SearchConversationsAuthorized failed (LIMIT before auth or search_tokens broken): err=%v hits=%+v", err, hits)
	}

	// 4. Edit, Reactions, Pin, Retract, UnreadSummary, DSAR Export + Erase on PG17
	if edited, err := store1.EditMessage(ctx, ch.ID, mFirst.ID, "Edited QUANTUM99"); err != nil || edited.EditedAt == nil || edited.ContentMD != "Edited QUANTUM99" {
		t.Fatalf("PGStore.EditMessage failed: err=%v edited=%+v", err, edited)
	}
	if reacted, err := store1.ToggleReaction(ctx, ch.ID, mFirst.ID, "+1", member1); err != nil || len(reacted.Reactions["+1"]) != 1 {
		t.Fatalf("PGStore.ToggleReaction failed: err=%v reacted=%+v", err, reacted)
	}
	if pinned, err := store1.SetMessagePinned(ctx, ch.ID, mFirst.ID, true); err != nil || !pinned.Pinned {
		t.Fatalf("PGStore.SetMessagePinned failed: err=%v pinned=%+v", err, pinned)
	}
	if summary, err := store1.UnreadSummary(ctx, org1, member1, slug1); err != nil || summary.TotalUnread == 0 {
		t.Fatalf("PGStore.UnreadSummary failed: err=%v summary=%+v", err, summary)
	}
	if dsarExp, err := store1.ExportUserDSAR(ctx, org1, owner1); err != nil || len(dsarExp.Messages) == 0 {
		t.Fatalf("PGStore.ExportUserDSAR failed: err=%v exp=%+v", err, dsarExp)
	}
	if dsarErase, err := store1.EraseUserDSAR(ctx, org1, owner1); err != nil || dsarErase.MessagesRedacted == 0 {
		t.Fatalf("PGStore.EraseUserDSAR failed: err=%v res=%+v", err, dsarErase)
	}
	// After DSAR erase, QUANTUM99 search_tokens were cleared -> must no longer match!
	afterEraseHits, err := store1.SearchConversationsAuthorized(ctx, ConversationSearchFilter{
		Query:      "QUANTUM99",
		OrgID:      org1,
		UserID:     member1,
		SpaceSlugs: []string{slug1},
		Limit:      10,
	})
	if err != nil || len(afterEraseHits) != 0 {
		t.Fatalf("expected 0 hits after DSAR erase cleared search_tokens, got err=%v hits=%+v", err, afterEraseHits)
	}

	// 5. Blocker 4 PGStore regressions: empty/invalid OrgID fails closed & ILIKE wildcards are escaped!
	if emptyAgents, err := store1.ListAgentProfiles(ctx, "", ""); err != nil || len(emptyAgents) != 0 {
		t.Fatalf("BLOCKER 4: PGStore.ListAgentProfiles with empty orgID leaked rows: err=%v len=%d", err, len(emptyAgents))
	}
	if emptyUnread, err := store1.UnreadSummary(ctx, "", member1, ""); err != nil || len(emptyUnread.Conversations) != 0 {
		t.Fatalf("BLOCKER 4: PGStore.UnreadSummary with empty orgID leaked rows: err=%v res=%+v", err, emptyUnread)
	}
	if emptySearch, err := store1.SearchConversationsAuthorized(ctx, ConversationSearchFilter{Query: "", OrgID: "", UserID: member1, Limit: 10}); err != nil || len(emptySearch) != 0 {
		t.Fatalf("BLOCKER 4: PGStore.SearchConversationsAuthorized with empty orgID leaked rows: err=%v len=%d", err, len(emptySearch))
	}
	// Wildcard '%' in query MUST NOT act as wildcard matching unrelated conversations!
	wildcardHits, err := store1.SearchConversationsAuthorized(ctx, ConversationSearchFilter{
		Query:      "%%%",
		OrgID:      org1,
		UserID:     member1,
		SpaceSlugs: []string{slug1},
		Limit:      10,
	})
	if err != nil || len(wildcardHits) != 0 {
		t.Fatalf("BLOCKER 4: unescaped ILIKE wildcard matched %d conversations (err=%v)", len(wildcardHits), err)
	}
}

func TestHubChatPGStoreFailsClosedWithoutTenantContext(t *testing.T) {
	store := &PGStore{pool: suitekit.NewTenantPool(nil)}
	if _, err := store.GetConversation(context.Background(), suitekit.NewUUID()); !errors.Is(err, suitekit.ErrMissingTenantOrgID) {
		t.Fatalf("expected ErrMissingTenantOrgID without tenant context, got %v", err)
	}
}
