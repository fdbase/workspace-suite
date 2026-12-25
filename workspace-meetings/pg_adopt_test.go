package meetings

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

func TestMeetingsPGStoreSchemaCompatibilityUnits(t *testing.T) {
	adopted := newPGStoreWithMetadata(nil, suitekit.SchemaColumns{
		"meetings":      {"id": true, "org_id": true, "space_id": true},
		"meeting_rules": {"id": true, "org_id": true, "space_id": true},
	}, false)
	if adopted.meetingsHasSpaceSlug || adopted.rulesHasSpaceSlug || adopted.attachmentsAllowAudio {
		t.Fatalf("adopted legacy metadata must disable space_slug and audio CHECK flags")
	}
	if adopted.meetingSpaceSlugExpr() != "''::text" {
		t.Fatalf("expected ''::text fallback expression")
	}

	fresh := newPGStoreWithMetadata(nil, suitekit.SchemaColumns{
		"meetings":      {"id": true, "space_slug": true},
		"meeting_rules": {"id": true, "space_slug": true},
	}, true)
	if !fresh.meetingsHasSpaceSlug || !fresh.rulesHasSpaceSlug || !fresh.attachmentsAllowAudio {
		t.Fatalf("fresh metadata must enable space_slug and audio CHECK flags")
	}
}

func TestMeetingsPGStoreAdoptedNonOwnerAndFreshIntegration(t *testing.T) {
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

	roleName := "role_app_workspace_meetings"
	rolePass := "test_adopt_mtg_pass_2026"
	roleDSN := rewriteMeetingsDSNUser(t, adminDSN, roleName, rolePass)

	resetMeetingsTestSchema(t, ctx, adminPool, roleName, rolePass)
	t.Cleanup(func() {
		_, _ = adminPool.Exec(context.Background(), `DROP SCHEMA IF EXISTS app_workspace_meetings CASCADE`)
	})

	// 1. Simulate adopted legacy tables (0001+0002+0003: NO space_slug, legacy CHECK without 'audio', owned by admin).
	legacyDDL := `
CREATE TABLE app_workspace_meetings.meetings (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id UUID NOT NULL,
    space_id UUID NOT NULL,
    title TEXT NOT NULL,
    source TEXT NOT NULL DEFAULT 'upload',
    status TEXT NOT NULL DEFAULT 'ready',
    progress_pct INT NOT NULL DEFAULT 100,
    stage_message TEXT NOT NULL DEFAULT '',
    error_message TEXT NOT NULL DEFAULT '',
    asr_model TEXT NOT NULL DEFAULT '',
    audio_file_id UUID,
    audio_file_uri TEXT,
    target_table_uri TEXT,
    audio_filename TEXT NOT NULL DEFAULT '',
    audio_mime_type TEXT NOT NULL DEFAULT '',
    audio_size_bytes BIGINT NOT NULL DEFAULT 0,
    transcript_md_path TEXT NOT NULL DEFAULT '',
    transcript_md TEXT NOT NULL DEFAULT '',
    user_notes_md TEXT NOT NULL DEFAULT '',
    enhanced_md TEXT NOT NULL DEFAULT '',
    summary_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    action_items JSONB NOT NULL DEFAULT '[]'::jsonb,
    segments_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    chapters_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    keywords_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    template_key TEXT NOT NULL DEFAULT 'general',
    project_id UUID,
    consent_mode TEXT NOT NULL DEFAULT 'explicit_banner',
    consent_ack_at TIMESTAMPTZ,
    retention_policy TEXT NOT NULL DEFAULT 'keep',
    purge_raw_at TIMESTAMPTZ,
    raw_purged_at TIMESTAMPTZ,
    duration_sec INT NOT NULL DEFAULT 0,
    created_by UUID,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE app_workspace_meetings.meeting_rules (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id UUID NOT NULL,
    space_id UUID NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('template', 'recipe')),
    name TEXT NOT NULL,
    prompt_template TEXT NOT NULL DEFAULT '',
    target_table_id UUID,
    target_table_uri TEXT,
    auto_extract BOOLEAN NOT NULL DEFAULT false,
    enabled BOOLEAN NOT NULL DEFAULT true,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE app_workspace_meetings.meeting_attachments (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    meeting_id UUID NOT NULL REFERENCES app_workspace_meetings.meetings(id) ON DELETE CASCADE,
    org_id UUID NOT NULL,
    space_id UUID NOT NULL,
    file_id UUID,
    file_uri TEXT,
    filename TEXT NOT NULL,
    mime_type TEXT NOT NULL DEFAULT '',
    size_bytes BIGINT NOT NULL DEFAULT 0 CHECK (size_bytes >= 0),
    kind TEXT NOT NULL DEFAULT 'document' CHECK (kind IN ('document', 'transcript', 'slides', 'notes')),
    parse_status TEXT NOT NULL DEFAULT 'ready',
    parse_error TEXT NOT NULL DEFAULT '',
    extracted_text TEXT NOT NULL DEFAULT '',
    char_count INT NOT NULL DEFAULT 0,
    created_by UUID,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA app_workspace_meetings TO role_app_workspace_meetings;
GRANT USAGE, SELECT, UPDATE ON ALL SEQUENCES IN SCHEMA app_workspace_meetings TO role_app_workspace_meetings;
`
	if _, err := adminPool.Exec(ctx, legacyDDL); err != nil {
		t.Fatalf("seed adopted legacy meetings tables: %v", err)
	}

	orgID := suitekit.NewUUID()
	spaceID := suitekit.NewUUID()
	legacyMeetingID := suitekit.NewUUID()
	if _, err := adminPool.Exec(ctx,
		`INSERT INTO app_workspace_meetings.meetings (id, org_id, space_id, title, enhanced_md) VALUES ($1,$2,$3,'Legacy Weekly Sync','Adopted notes')`,
		legacyMeetingID, orgID, spaceID,
	); err != nil {
		t.Fatalf("insert legacy meeting: %v", err)
	}

	store, err := NewPGStore(ctx, roleDSN)
	if err != nil {
		t.Fatalf("NewPGStore on adopted non-owner meetings schema failed: %v", err)
	}
	defer store.Close()

	if store.meetingsHasSpaceSlug || store.rulesHasSpaceSlug || store.attachmentsAllowAudio {
		t.Fatalf("expected legacy metadata flags false: %+v", store)
	}

	mts, err := store.ListMeetings(ctx, ListMeetingsFilter{OrgID: orgID, SpaceSlug: "product", Limit: 10})
	if err != nil || len(mts) != 1 || mts[0].ID != legacyMeetingID {
		t.Fatalf("ListMeetings adopted failed: err=%v mts=%+v", err, mts)
	}

	created, err := store.CreateMeeting(ctx, Meeting{OrgID: orgID, SpaceID: spaceID, SpaceSlug: "product", Title: "Post-Adopt Review"})
	if err != nil {
		t.Fatalf("CreateMeeting adopted failed: %v", err)
	}
	// Audio upload from UI must degrade cleanly to 'document' on legacy CHECK constraint without 23514.
	att, err := store.AddAttachment(ctx, MeetingAttachment{
		MeetingID: created.ID,
		Filename:  "recording.mp3",
		MimeType:  "audio/mpeg",
		SizeBytes: 1024,
		Kind:      "audio",
	})
	if err != nil || att.Kind != "document" {
		t.Fatalf("AddAttachment audio fallback on adopted table failed: err=%v att=%+v", err, att)
	}
	if _, err := store.CreateRule(ctx, MeetingRule{OrgID: orgID, SpaceID: spaceID, SpaceSlug: "product", Kind: "template", Name: "Standup"}); err != nil {
		t.Fatalf("CreateRule adopted failed: %v", err)
	}
	if rules, err := store.ListRules(ctx, orgID, "product", ""); err != nil || len(rules) != 1 {
		t.Fatalf("ListRules adopted failed: err=%v rules=%+v", err, rules)
	}
	if hits, err := store.SearchMeetings(ctx, orgID, "Legacy", []string{"product"}, 10); err != nil || len(hits) != 1 {
		t.Fatalf("SearchMeetings adopted failed: err=%v hits=%+v", err, hits)
	}
	if removed, err := store.DeleteBySpace(ctx, spaceID, "product"); err != nil || removed != 3 {
		t.Fatalf("DeleteBySpace adopted failed: err=%v removed=%d", err, removed)
	}
	store.Close()

	// 2. Fresh 0001_init.sql schema must natively allow kind='audio' and space_slug filtering.
	resetMeetingsTestSchema(t, ctx, adminPool, roleName, rolePass)
	fresh, err := NewPGStore(ctx, roleDSN)
	if err != nil {
		t.Fatalf("NewPGStore fresh meetings failed: %v", err)
	}
	defer fresh.Close()
	if !fresh.meetingsHasSpaceSlug || !fresh.rulesHasSpaceSlug || !fresh.attachmentsAllowAudio {
		t.Fatalf("expected fresh meetings metadata flags true")
	}
	mt, err := fresh.CreateMeeting(ctx, Meeting{OrgID: orgID, SpaceID: spaceID, SpaceSlug: "eng", Title: "Fresh Audio Sync"})
	if err != nil {
		t.Fatalf("CreateMeeting fresh: %v", err)
	}
	freshAtt, err := fresh.AddAttachment(ctx, MeetingAttachment{
		MeetingID: mt.ID,
		Filename:  "fresh.mp3",
		MimeType:  "audio/mpeg",
		SizeBytes: 2048,
		Kind:      "audio",
	})
	if err != nil || freshAtt.Kind != "audio" {
		t.Fatalf("expected native kind=audio on fresh schema, got err=%v att=%+v", err, freshAtt)
	}
}

func resetMeetingsTestSchema(t *testing.T, ctx context.Context, admin *pgxpool.Pool, roleName, rolePass string) {
	t.Helper()
	ddl := fmt.Sprintf(`
BEGIN;
SELECT pg_advisory_xact_lock(7391001);
DROP SCHEMA IF EXISTS app_workspace_meetings CASCADE;
CREATE SCHEMA app_workspace_meetings;
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '%s') THEN
        CREATE ROLE %s LOGIN PASSWORD '%s' NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT;
    ELSE
        ALTER ROLE %s WITH LOGIN PASSWORD '%s';
    END IF;
END $$;
REVOKE ALL ON SCHEMA public FROM %s;
GRANT USAGE, CREATE ON SCHEMA app_workspace_meetings TO %s;
COMMIT;
`, roleName, roleName, rolePass, roleName, rolePass, roleName, roleName)
	if _, err := admin.Exec(ctx, ddl); err != nil {
		t.Fatalf("reset meetings test schema: %v", err)
	}
}

func rewriteMeetingsDSNUser(t *testing.T, dsn, user, pass string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	u.User = url.UserPassword(user, pass)
	return u.String()
}
