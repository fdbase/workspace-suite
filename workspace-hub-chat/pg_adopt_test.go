package hubchat

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/fdbase/workspace-suite/pkg/suitekit"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestHubChatPGStoreSchemaCompatibilityUnits(t *testing.T) {
	adopted := newPGStoreWithColumns(nil, suitekit.SchemaColumns{
		"conversation_groups": {"id": true, "org_id": true, "space_id": true},
		"conversations":       {"id": true, "org_id": true, "space_id": true},
		"agent_profiles":      {"id": true, "org_id": true, "slug": true, "billing_mode": true},
	})
	if adopted.groupsHasSpaceSlug || adopted.conversationsHasSpaceSlug || adopted.agentProfilesHasSpaceSlug || !adopted.agentProfilesHasBillingMode {
		t.Fatalf("unexpected adopted column flags: %+v", adopted)
	}
	if adopted.conversationSpaceSlugExpr() != "''::text" || adopted.agentProfileSpaceSlugExpr() != "''::text" {
		t.Fatalf("expected ''::text fallback expressions")
	}

	preFabric := newPGStoreWithColumns(nil, suitekit.SchemaColumns{
		"agent_profiles": {"id": true, "org_id": true, "slug": true},
	})
	if preFabric.agentProfilesHasBillingMode || preFabric.agentProfileBillingModeExpr() != "'byok_api'::text" {
		t.Fatalf("expected billing_mode fallback expression for pre-fabric agent_profiles")
	}
}

func TestHubChatPGStoreAdoptedNonOwnerAndFreshIntegration(t *testing.T) {
	adminDSN := strings.TrimSpace(os.Getenv("WORKSPACE_SUITE_TEST_PG_ADMIN_DSN"))
	if adminDSN == "" {
		t.Skip("set WORKSPACE_SUITE_TEST_PG_ADMIN_DSN to run real PostgreSQL adopt-external compatibility test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	adminPool, err := pgxpool.New(ctx, adminDSN)
	if err != nil {
		t.Fatalf("connect admin pg: %v", err)
	}
	defer adminPool.Close()

	roleName := "role_app_workspace_hub_chat"
	rolePass := "test_adopt_hub_pass_2026"
	roleDSN := rewriteHubChatDSNUser(t, adminDSN, roleName, rolePass)

	resetHubChatTestSchema(t, ctx, adminPool, roleName, rolePass)
	t.Cleanup(func() {
		_, _ = adminPool.Exec(context.Background(), `DROP SCHEMA IF EXISTS app_workspace_hub_chat CASCADE`)
	})

	// Exact legacy adopted schema from fdbase 7f73c12 conversations (0001+0002) & agentrooms (0001+0002): NO space_slug.
	legacyDDL := `
CREATE TABLE app_workspace_hub_chat.conversation_groups (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id UUID NOT NULL,
    space_id UUID NOT NULL,
    slug TEXT NOT NULL,
    name TEXT NOT NULL,
    sort_order INT NOT NULL DEFAULT 0,
    collapsed_default BOOLEAN NOT NULL DEFAULT false,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (space_id, slug)
);
CREATE TABLE app_workspace_hub_chat.conversations (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id UUID NOT NULL,
    space_id UUID NOT NULL,
    project_id UUID,
    group_id UUID REFERENCES app_workspace_hub_chat.conversation_groups(id) ON DELETE SET NULL,
    origin TEXT NOT NULL DEFAULT 'native',
    source_driver TEXT NOT NULL DEFAULT 'fdbase',
    channel_id UUID,
    external_thread_key TEXT,
    contact_key TEXT,
    slug TEXT NOT NULL,
    title TEXT NOT NULL DEFAULT 'New Conversation',
    topic TEXT NOT NULL DEFAULT '',
    description_md TEXT NOT NULL DEFAULT '',
    icon TEXT NOT NULL DEFAULT '',
    kind TEXT NOT NULL DEFAULT 'dm',
    mode TEXT NOT NULL DEFAULT 'direct',
    visibility TEXT NOT NULL DEFAULT 'private',
    posting_policy TEXT NOT NULL DEFAULT 'everyone',
    status TEXT NOT NULL DEFAULT 'active',
    owner_id UUID,
    pinned BOOLEAN NOT NULL DEFAULT false,
    policy JSONB NOT NULL DEFAULT '{}'::jsonb,
    memory_md TEXT NOT NULL DEFAULT '',
    memory_version INT NOT NULL DEFAULT 0,
    summary_text TEXT,
    pinned_message_ids BIGINT[] NOT NULL DEFAULT '{}',
    ingest_state JSONB NOT NULL DEFAULT '{}'::jsonb,
    last_message_at TIMESTAMPTZ,
    last_seq BIGINT NOT NULL DEFAULT 0,
    archived_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (space_id, slug)
);
CREATE TABLE app_workspace_hub_chat.conversation_participants (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    conversation_id UUID NOT NULL REFERENCES app_workspace_hub_chat.conversations(id) ON DELETE CASCADE,
    subject_type TEXT NOT NULL,
    subject_id UUID NOT NULL,
    role TEXT NOT NULL DEFAULT 'member',
    status TEXT NOT NULL DEFAULT 'active',
    notification_level TEXT NOT NULL DEFAULT 'all',
    external_handle TEXT,
    display_name TEXT,
    avatar_ref TEXT,
    last_read_seq BIGINT NOT NULL DEFAULT 0,
    last_read_at TIMESTAMPTZ,
    meta JSONB NOT NULL DEFAULT '{}'::jsonb,
    joined_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    left_at TIMESTAMPTZ,
    UNIQUE (conversation_id, subject_type, subject_id)
);
CREATE TABLE app_workspace_hub_chat.conversation_messages (
    id BIGSERIAL PRIMARY KEY,
    conversation_id UUID NOT NULL REFERENCES app_workspace_hub_chat.conversations(id) ON DELETE CASCADE,
    seq BIGINT NOT NULL,
    external_message_id TEXT,
    external_parent_id TEXT,
    direction TEXT NOT NULL DEFAULT 'internal',
    sent_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    edited_at TIMESTAMPTZ,
    deleted_at TIMESTAMPTZ,
    sender_participant_id UUID REFERENCES app_workspace_hub_chat.conversation_participants(id) ON DELETE SET NULL,
    sender_type TEXT NOT NULL,
    message_kind TEXT NOT NULL DEFAULT 'text',
    content_md TEXT NOT NULL DEFAULT '',
    content_json JSONB,
    mentions UUID[] NOT NULL DEFAULT '{}',
    refs JSONB NOT NULL DEFAULT '[]'::jsonb,
    citations JSONB NOT NULL DEFAULT '[]'::jsonb,
    reactions JSONB NOT NULL DEFAULT '{}'::jsonb,
    tool_meta JSONB NOT NULL DEFAULT '{}'::jsonb,
    run_id UUID,
    status TEXT NOT NULL DEFAULT 'streaming',
    token_usage JSONB NOT NULL DEFAULT '{}'::jsonb,
    error TEXT,
    pinned BOOLEAN NOT NULL DEFAULT false,
    parent_message_id BIGINT REFERENCES app_workspace_hub_chat.conversation_messages(id) ON DELETE SET NULL,
    broadcast_to_channel BOOLEAN NOT NULL DEFAULT false,
    reply_count INT NOT NULL DEFAULT 0,
    last_reply_at TIMESTAMPTZ,
    last_reply_seq BIGINT NOT NULL DEFAULT 0,
    thread_participant_ids UUID[] NOT NULL DEFAULT '{}',
    thread_status TEXT NOT NULL DEFAULT 'open',
    thread_title TEXT NOT NULL DEFAULT '',
    thread_summary TEXT NOT NULL DEFAULT '',
    search_tokens TSVECTOR NOT NULL DEFAULT ''::tsvector,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at TIMESTAMPTZ,
    redacted_at TIMESTAMPTZ,
    UNIQUE (conversation_id, seq)
);
CREATE TABLE app_workspace_hub_chat.conversation_thread_reads (
    conversation_id UUID NOT NULL REFERENCES app_workspace_hub_chat.conversations(id) ON DELETE CASCADE,
    root_message_id BIGINT NOT NULL REFERENCES app_workspace_hub_chat.conversation_messages(id) ON DELETE CASCADE,
    user_id UUID NOT NULL,
    last_read_seq BIGINT NOT NULL DEFAULT 0,
    following BOOLEAN NOT NULL DEFAULT true,
    muted BOOLEAN NOT NULL DEFAULT false,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (conversation_id, root_message_id, user_id)
);
CREATE TABLE app_workspace_hub_chat.agent_profiles (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id UUID NOT NULL,
    space_id UUID,
    slug TEXT NOT NULL,
    name TEXT NOT NULL,
    kind TEXT NOT NULL,
    engine TEXT NOT NULL,
    model_alias TEXT,
    billing_mode TEXT NOT NULL DEFAULT 'byok_api',
    node_selector JSONB NOT NULL DEFAULT '{}'::jsonb,
    persona_md TEXT NOT NULL DEFAULT '',
    avatar_ref TEXT,
    capabilities JSONB NOT NULL DEFAULT '{}'::jsonb,
    tool_scope JSONB NOT NULL DEFAULT '{}'::jsonb,
    default_policy JSONB NOT NULL DEFAULT '{}'::jsonb,
    status TEXT NOT NULL DEFAULT 'active',
    created_by UUID,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (org_id, slug)
);
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA app_workspace_hub_chat TO role_app_workspace_hub_chat;
GRANT USAGE, SELECT, UPDATE ON ALL SEQUENCES IN SCHEMA app_workspace_hub_chat TO role_app_workspace_hub_chat;
`
	if _, err := adminPool.Exec(ctx, legacyDDL); err != nil {
		t.Fatalf("seed adopted legacy hub-chat tables: %v", err)
	}

	orgID := suitekit.NewUUID()
	spaceID := suitekit.NewUUID()
	userID := suitekit.NewUUID()
	legacyConvID := suitekit.NewUUID()
	if _, err := adminPool.Exec(ctx,
		`INSERT INTO app_workspace_hub_chat.conversations (id, org_id, space_id, slug, title, kind, visibility, owner_id) VALUES ($1,$2,$3,'legacy-general','Legacy General','channel','space',$4)`,
		legacyConvID, orgID, spaceID, userID,
	); err != nil {
		t.Fatalf("insert legacy conversation: %v", err)
	}

	store, err := NewPGStore(ctx, roleDSN)
	if err != nil {
		t.Fatalf("NewPGStore on adopted non-owner hub-chat schema failed: %v", err)
	}
	defer store.Close()

	if store.groupsHasSpaceSlug || store.conversationsHasSpaceSlug || store.agentProfilesHasSpaceSlug {
		t.Fatalf("expected space_slug absent on adopted legacy hub-chat tables")
	}

	tenantCtx := suitekit.WithTenantContext(ctx, orgID, "")
	convs, err := store.ListConversations(tenantCtx, "eng")
	if err != nil || len(convs) != 1 || convs[0].ID != legacyConvID {
		t.Fatalf("ListConversations adopted failed: err=%v convs=%+v", err, convs)
	}

	grp, err := store.CreateGroup(tenantCtx, ConversationGroup{OrgID: orgID, SpaceID: spaceID, SpaceSlug: "eng", Name: "Core"})
	if err != nil {
		t.Fatalf("CreateGroup adopted failed: %v", err)
	}
	if grps, err := store.ListGroups(tenantCtx, "eng"); err != nil || len(grps) != 1 {
		t.Fatalf("ListGroups adopted failed: err=%v grps=%+v", err, grps)
	}
	conv, err := store.CreateConversation(tenantCtx, Conversation{
		OrgID: orgID, SpaceID: spaceID, SpaceSlug: "eng", GroupID: grp.ID, Title: "War Room", Kind: "channel", OwnerID: userID,
	}, nil)
	if err != nil {
		t.Fatalf("CreateConversation adopted failed: %v", err)
	}
	msg, err := store.AppendMessage(tenantCtx, Message{ConversationID: conv.ID, SenderType: "user", ContentMD: "hello adopted world"})
	if err != nil || msg.ID == 0 {
		t.Fatalf("AppendMessage adopted failed: err=%v msg=%+v", err, msg)
	}
	if _, err := store.MarkRead(tenantCtx, conv.ID, userID, msg.Seq, msg.ID); err != nil {
		t.Fatalf("MarkRead adopted failed: %v", err)
	}
	if _, err := store.UpsertAgentProfile(tenantCtx, AgentProfile{OrgID: orgID, SpaceID: spaceID, SpaceSlug: "eng", Slug: "architect", Name: "Architect"}); err != nil {
		t.Fatalf("UpsertAgentProfile adopted failed: %v", err)
	}
	if prof, err := store.GetAgentProfileBySlug(tenantCtx, orgID, "architect"); err != nil || prof.Name != "Architect" {
		t.Fatalf("GetAgentProfileBySlug adopted failed: err=%v prof=%+v", err, prof)
	}
	if profs, err := store.ListAgentProfiles(tenantCtx, orgID, "eng"); err != nil || len(profs) != 1 {
		t.Fatalf("ListAgentProfiles adopted failed: err=%v profs=%+v", err, profs)
	}
	if hits, err := store.SearchConversations(tenantCtx, "Legacy", []string{"eng"}, 10); err != nil || len(hits) != 1 {
		t.Fatalf("SearchConversations adopted failed: err=%v hits=%+v", err, hits)
	}
	if removed, err := store.DeleteBySpace(tenantCtx, spaceID, "eng"); err != nil || removed != 4 {
		t.Fatalf("DeleteBySpace adopted failed: err=%v removed=%d", err, removed)
	}
	store.Close()

	// Fresh schema check
	resetHubChatTestSchema(t, ctx, adminPool, roleName, rolePass)
	fresh, err := NewPGStore(ctx, roleDSN)
	if err != nil {
		t.Fatalf("NewPGStore fresh hub-chat failed: %v", err)
	}
	defer fresh.Close()
	if !fresh.groupsHasSpaceSlug || !fresh.conversationsHasSpaceSlug || !fresh.agentProfilesHasSpaceSlug {
		t.Fatalf("expected space_slug enabled on fresh hub-chat schema")
	}
	if _, err := fresh.CreateConversation(tenantCtx, Conversation{OrgID: orgID, SpaceSlug: "eng", Title: "Eng Room", Kind: "channel"}, nil); err != nil {
		t.Fatalf("CreateConversation fresh: %v", err)
	}
	if _, err := fresh.CreateConversation(tenantCtx, Conversation{OrgID: orgID, SpaceSlug: "fin", Title: "Fin Room", Kind: "channel"}, nil); err != nil {
		t.Fatalf("CreateConversation fresh 2: %v", err)
	}
	if list, err := fresh.ListConversations(tenantCtx, "eng"); err != nil || len(list) != 1 {
		t.Fatalf("expected space_slug filter on fresh hub-chat, got err=%v len=%d", err, len(list))
	}
}

func resetHubChatTestSchema(t *testing.T, ctx context.Context, admin *pgxpool.Pool, roleName, rolePass string) {
	t.Helper()
	ddl := fmt.Sprintf(`
BEGIN;
SELECT pg_advisory_xact_lock(7391001);
DROP SCHEMA IF EXISTS app_workspace_hub_chat CASCADE;
CREATE SCHEMA app_workspace_hub_chat;
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '%s') THEN
        CREATE ROLE %s LOGIN PASSWORD '%s' NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT;
    ELSE
        ALTER ROLE %s WITH LOGIN PASSWORD '%s';
    END IF;
END $$;
REVOKE ALL ON SCHEMA public FROM %s;
GRANT USAGE, CREATE ON SCHEMA app_workspace_hub_chat TO %s;
COMMIT;
`, roleName, roleName, rolePass, roleName, rolePass, roleName, roleName)
	if _, err := admin.Exec(ctx, ddl); err != nil {
		t.Fatalf("reset hub-chat test schema: %v", err)
	}
}

func rewriteHubChatDSNUser(t *testing.T, dsn, user, pass string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	u.User = url.UserPassword(user, pass)
	return u.String()
}
