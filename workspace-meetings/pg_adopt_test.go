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

	tenantCtx := suitekit.WithTenantContext(ctx, orgID, "")
	mts, err := store.ListMeetings(tenantCtx, ListMeetingsFilter{OrgID: orgID, SpaceSlug: "product", Limit: 10})
	if err != nil || len(mts) != 1 || mts[0].ID != legacyMeetingID {
		t.Fatalf("ListMeetings adopted failed: err=%v mts=%+v", err, mts)
	}

	created, err := store.CreateMeeting(tenantCtx, Meeting{OrgID: orgID, SpaceID: spaceID, SpaceSlug: "product", Title: "Post-Adopt Review"})
	if err != nil {
		t.Fatalf("CreateMeeting adopted failed: %v", err)
	}
	// Audio upload from UI must degrade cleanly to 'document' on legacy CHECK constraint without 23514.
	att, err := store.AddAttachment(tenantCtx, MeetingAttachment{
		MeetingID: created.ID,
		Filename:  "recording.mp3",
		MimeType:  "audio/mpeg",
		SizeBytes: 1024,
		Kind:      "audio",
	})
	if err != nil || att.Kind != "document" {
		t.Fatalf("AddAttachment audio fallback on adopted table failed: err=%v att=%+v", err, att)
	}
	if _, err := store.CreateRule(tenantCtx, MeetingRule{OrgID: orgID, SpaceID: spaceID, SpaceSlug: "product", Kind: "template", Name: "Standup"}); err != nil {
		t.Fatalf("CreateRule adopted failed: %v", err)
	}
	if rules, err := store.ListRules(tenantCtx, orgID, "product", ""); err != nil || len(rules) != 1 {
		t.Fatalf("ListRules adopted failed: err=%v rules=%+v", err, rules)
	}
	if hits, err := store.SearchMeetings(tenantCtx, orgID, "Legacy", []string{"product"}, 10); err != nil || len(hits) != 1 {
		t.Fatalf("SearchMeetings adopted failed: err=%v hits=%+v", err, hits)
	}
	if removed, err := store.DeleteBySpace(tenantCtx, spaceID, "product"); err != nil || removed != 3 {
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
	mt, err := fresh.CreateMeeting(tenantCtx, Meeting{OrgID: orgID, SpaceID: spaceID, SpaceSlug: "eng", Title: "Fresh Audio Sync"})
	if err != nil {
		t.Fatalf("CreateMeeting fresh: %v", err)
	}
	freshAtt, err := fresh.AddAttachment(tenantCtx, MeetingAttachment{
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

func TestMeetingsPGStoreAdoptedFullADR0011NonOwnerAndFreshIntegration(t *testing.T) {
	adminDSN := strings.TrimSpace(os.Getenv("WORKSPACE_SUITE_TEST_PG_ADMIN_DSN"))
	if adminDSN == "" {
		t.Skip("set WORKSPACE_SUITE_TEST_PG_ADMIN_DSN to run real PostgreSQL ADR-0011 adopt-external compatibility test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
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

	// 1. Simulate host `migrate-adopt-external` moving all 11 tables (0001..0006) owned by admin WITHOUT space_slug,
	//    and granting DML-only privileges to non-owner role_app_workspace_meetings.
	adoptedFullDDL := `
CREATE TABLE app_workspace_meetings.meetings (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id UUID NOT NULL,
    space_id UUID NOT NULL,
    title TEXT NOT NULL,
    source TEXT NOT NULL DEFAULT 'upload' CHECK (source IN ('desktop_dual_track','upload','im_import','audio_ingest','tencent_meeting','external_sync')),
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
    raw_segments_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    speaker_centroids_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    speaker_matches_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    promoted_from_meeting_id UUID REFERENCES app_workspace_meetings.meetings(id) ON DELETE SET NULL,
    promoted_by UUID,
    promoted_at TIMESTAMPTZ,
    capture_session_id UUID,
    search_tokens TSVECTOR,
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
    size_bytes BIGINT NOT NULL DEFAULT 0,
    kind TEXT NOT NULL DEFAULT 'document',
    parse_status TEXT NOT NULL DEFAULT 'ready',
    parse_error TEXT NOT NULL DEFAULT '',
    extracted_text TEXT NOT NULL DEFAULT '',
    char_count INT NOT NULL DEFAULT 0,
    created_by UUID,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE app_workspace_meetings.org_voiceprint_policies (
    org_id UUID PRIMARY KEY,
    policy TEXT NOT NULL DEFAULT 'disabled' CHECK (policy IN ('disabled', 'personal_only', 'org_opt_in')),
    updated_by UUID,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE app_workspace_meetings.speaker_voiceprints (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id UUID NOT NULL,
    owner_user_id UUID,
    linked_user_id UUID,
    display_name TEXT NOT NULL,
    role TEXT NOT NULL DEFAULT 'contact' CHECK (role IN ('me', 'contact')),
    aliases JSONB NOT NULL DEFAULT '[]'::jsonb,
    embedding_model_id TEXT NOT NULL DEFAULT 'campp-192-v1',
    centroid_vec BYTEA NOT NULL,
    auto_update BOOLEAN NOT NULL DEFAULT true,
    consent_source TEXT NOT NULL DEFAULT 'explicit_enroll' CHECK (consent_source IN ('explicit_enroll', 'meeting_claim')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE app_workspace_meetings.voiceprint_prototypes (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    voiceprint_id UUID NOT NULL REFERENCES app_workspace_meetings.speaker_voiceprints(id) ON DELETE CASCADE,
    org_id UUID NOT NULL,
    source_tag TEXT NOT NULL DEFAULT '',
    proto_vec BYTEA NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE app_workspace_meetings.asr_glossary_terms (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id UUID NOT NULL,
    space_id UUID,
    kind TEXT NOT NULL CHECK (kind IN ('hotword', 'correction')),
    term TEXT NOT NULL DEFAULT '',
    wrong_pattern TEXT NOT NULL DEFAULT '',
    right_text TEXT NOT NULL DEFAULT '',
    match_mode TEXT NOT NULL DEFAULT 'literal' CHECK (match_mode IN ('literal', 'ignorecase', 'regex')),
    weight DOUBLE PRECISION NOT NULL DEFAULT 1.0,
    hits INT NOT NULL DEFAULT 0,
    enabled BOOLEAN NOT NULL DEFAULT true,
    created_by UUID,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE app_workspace_meetings.asr_evolution_candidates (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id UUID NOT NULL,
    space_id UUID,
    meeting_id UUID REFERENCES app_workspace_meetings.meetings(id) ON DELETE SET NULL,
    wrong_text TEXT NOT NULL,
    right_text TEXT NOT NULL,
    occurrences INT NOT NULL DEFAULT 1,
    pinyin_match BOOLEAN NOT NULL DEFAULT false,
    pinyin_near BOOLEAN NOT NULL DEFAULT false,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'applied', 'rejected')),
    reviewed_by UUID,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE app_workspace_meetings.capture_sessions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id UUID NOT NULL,
    space_id UUID NOT NULL,
    user_id UUID,
    device_id TEXT NOT NULL DEFAULT '',
    source_type TEXT NOT NULL,
    channel_layout TEXT NOT NULL DEFAULT 'mono',
    started_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    ended_at TIMESTAMPTZ,
    status TEXT NOT NULL DEFAULT 'recording',
    meeting_id UUID REFERENCES app_workspace_meetings.meetings(id) ON DELETE SET NULL,
    dedup_group_id UUID,
    primary_session_id UUID REFERENCES app_workspace_meetings.capture_sessions(id) ON DELETE SET NULL,
    quality_score DOUBLE PRECISION NOT NULL DEFAULT 0,
    coverage_gaps JSONB NOT NULL DEFAULT '[]'::jsonb,
    metadata_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE app_workspace_meetings.audio_segments (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    session_id UUID NOT NULL REFERENCES app_workspace_meetings.capture_sessions(id) ON DELETE CASCADE,
    org_id UUID NOT NULL,
    seq_no INT NOT NULL,
    start_ms BIGINT NOT NULL DEFAULT 0,
    end_ms BIGINT NOT NULL DEFAULT 0,
    sha256 TEXT NOT NULL,
    audio_fingerprint TEXT NOT NULL DEFAULT '',
    vfs_file_id UUID,
    duration_ms BIGINT NOT NULL DEFAULT 0,
    size_bytes BIGINT NOT NULL DEFAULT 0,
    dedup_status TEXT NOT NULL DEFAULT 'unique',
    duplicate_of_segment_id UUID REFERENCES app_workspace_meetings.audio_segments(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (session_id, seq_no)
);
CREATE TABLE app_workspace_meetings.meeting_action_proposals (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id UUID NOT NULL,
    space_id UUID NOT NULL,
    meeting_id UUID NOT NULL REFERENCES app_workspace_meetings.meetings(id) ON DELETE CASCADE,
    created_by UUID,
    decided_by UUID,
    title TEXT NOT NULL,
    summary TEXT NOT NULL DEFAULT '',
    evidence_uri TEXT NOT NULL,
    evidence_start_ms BIGINT NOT NULL DEFAULT 0,
    evidence_end_ms BIGINT NOT NULL DEFAULT 0,
    playback_start_ms BIGINT NOT NULL DEFAULT 0,
    playback_end_ms BIGINT NOT NULL DEFAULT 0,
    action_uri TEXT NOT NULL,
    risk_level TEXT NOT NULL DEFAULT 'high' CHECK (risk_level IN ('low', 'medium', 'high', 'critical')),
    payload_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    tone_card_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    approval_id UUID,
    status TEXT NOT NULL DEFAULT 'draft',
    execution_result_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    error_message TEXT NOT NULL DEFAULT '',
    decided_at TIMESTAMPTZ,
    executed_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE app_workspace_meetings.meeting_evidence_links (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id UUID NOT NULL,
    space_id UUID NOT NULL,
    meeting_id UUID NOT NULL REFERENCES app_workspace_meetings.meetings(id) ON DELETE CASCADE,
    segment_idx INT NOT NULL DEFAULT 0 CHECK (segment_idx >= 0),
    start_ms BIGINT NOT NULL DEFAULT 0 CHECK (start_ms >= 0),
    end_ms BIGINT NOT NULL DEFAULT 0 CHECK (end_ms >= start_ms),
    speaker TEXT NOT NULL DEFAULT '',
    quote TEXT NOT NULL,
    deep_link TEXT NOT NULL,
    target_kind TEXT NOT NULL CHECK (target_kind IN ('ontology_object', 'ontology_action', 'approval_card')),
    target_type TEXT NOT NULL,
    target_id TEXT NOT NULL DEFAULT '',
    approval_id TEXT NOT NULL DEFAULT '',
    payload_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    status TEXT NOT NULL DEFAULT 'pending_approval' CHECK (status IN ('pending_approval', 'committed', 'rejected')),
    created_by UUID,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA app_workspace_meetings TO role_app_workspace_meetings;
GRANT USAGE, SELECT, UPDATE ON ALL SEQUENCES IN SCHEMA app_workspace_meetings TO role_app_workspace_meetings;
`
	if _, err := adminPool.Exec(ctx, adoptedFullDDL); err != nil {
		t.Fatalf("seed adopted 0001..0006 meetings tables: %v", err)
	}

	exerciseADR0011PGStore := func(t *testing.T, label string, store *PGStore, expectSpaceSlug bool) {
		t.Helper()
		if store.meetingsHasSpaceSlug != expectSpaceSlug || store.glossaryHasSpaceSlug != expectSpaceSlug || store.captureHasSpaceSlug != expectSpaceSlug || store.proposalsHasSpaceSlug != expectSpaceSlug {
			t.Fatalf("[%s] unexpected space_slug metadata flags: mt=%t gl=%t cap=%t prop=%t (want %t)",
				label, store.meetingsHasSpaceSlug, store.glossaryHasSpaceSlug, store.captureHasSpaceSlug, store.proposalsHasSpaceSlug, expectSpaceSlug)
		}
		if !store.meetingsHasADR0011Cols || !store.meetingsHasPromoteCols || !store.meetingsAllowExtendedSources || !store.captureHasCoverageGaps {
			t.Fatalf("[%s] expected ADR-0011 column flags true: %+v", label, store)
		}

		orgID := suitekit.NewUUID()
		spaceID := suitekit.NewUUID()
		userID := suitekit.NewUUID()
		ctx := suitekit.WithTenantContext(ctx, orgID, "")

		// Step 1: Voiceprint Policy + Voiceprint + Prototype + Hard Delete
		pol, err := store.SetVoiceprintPolicy(ctx, orgID, VoiceprintPolicyOrgOptIn, userID, time.Now().UTC())
		if err != nil || pol.Policy != VoiceprintPolicyOrgOptIn {
			t.Fatalf("[%s] SetVoiceprintPolicy: err=%v pol=%+v", label, err, pol)
		}
		vp, err := store.CreateVoiceprint(ctx, SpeakerVoiceprint{
			OrgID:            orgID,
			OwnerUserID:      userID,
			DisplayName:      "PG Alice",
			Role:             VoiceprintRoleMe,
			Aliases:          []string{"Alice"},
			EmbeddingModelID: "campp-v1",
			Centroid:         makeUnitVector(32, 1),
			CentroidDim:      32,
			PrototypeCount:   1,
			AutoUpdate:       true,
			ConsentSource:    VoiceprintConsentEnroll,
		}, "mic_a")
		if err != nil || vp.ID == "" {
			t.Fatalf("[%s] CreateVoiceprint: err=%v vp=%+v", label, err, vp)
		}
		if _, err := store.AddVoiceprintPrototype(ctx, orgID, vp.ID, "mic_b", makeUnitVector(32, 2), DefaultVoiceprintEMAAlpha, time.Now().UTC()); err != nil {
			t.Fatalf("[%s] AddVoiceprintPrototype: %v", label, err)
		}
		if err := store.DeleteVoiceprint(ctx, orgID, vp.ID); err != nil {
			t.Fatalf("[%s] DeleteVoiceprint: %v", label, err)
		}

		// Step 1: Glossary + Evolution Candidates
		term, err := store.CreateGlossaryTerm(ctx, GlossaryTerm{
			OrgID:     orgID,
			SpaceID:   spaceID,
			SpaceSlug: "eng",
			Kind:      GlossaryKindHotword,
			Term:      "星核境舟",
			MatchMode: GlossaryModeLiteral,
			Weight:    2.0,
			Enabled:   true,
			CreatedBy: userID,
		})
		if err != nil || term.ID == "" {
			t.Fatalf("[%s] CreateGlossaryTerm: err=%v", label, err)
		}
		cand, err := store.UpsertEvolutionCandidate(ctx, orgID, spaceID, "eng", "", ASRPluginDiffCandidate{
			Wrong:       "星河竞舟",
			Right:       "星核境舟",
			Occurrences: 2,
		}, time.Now().UTC())
		if err != nil || cand.ID == "" {
			t.Fatalf("[%s] UpsertEvolutionCandidate: err=%v", label, err)
		}

		// Step 2: Capture Session + Segment + Finalize + Tencent Meeting
		cs, err := store.CreateCaptureSession(ctx, CaptureSession{
			OrgID:         orgID,
			SpaceID:       spaceID,
			SpaceSlug:     "eng",
			UserID:        userID,
			DeviceID:      "mac-1",
			SourceType:    CaptureSourceDesktopDualTrack,
			ChannelLayout: CaptureChannelDualTrack,
			StartedAt:     time.Now().UTC().Add(-5 * time.Minute),
			Status:        CaptureStatusRecording,
			IsPrimary:     true,
			CoverageGaps:  []CoverageGap{{StartUTCMS: 1000, EndUTCMS: 2000, Reason: "mic_muted"}},
		})
		if err != nil || cs.ID == "" {
			t.Fatalf("[%s] CreateCaptureSession: err=%v", label, err)
		}
		seg, err := store.AddCaptureSegment(ctx, spaceID, AudioSegment{
			SessionID:        cs.ID,
			OrgID:            orgID,
			SeqNo:            0,
			StartMS:          0,
			EndMS:            30000,
			SHA256:           strings.Repeat("b", 64),
			AudioFingerprint: ComputeEnv32V1([]float32{100, 200, 300, 400, 500, 600, 700, 800}),
			DurationMS:       30000,
			DedupStatus:      SegmentDedupUnique,
		}, nil)
		if err != nil || seg.ID == "" {
			t.Fatalf("[%s] AddCaptureSegment: err=%v", label, err)
		}

		mt, err := store.CreateMeeting(ctx, Meeting{
			OrgID:            orgID,
			SpaceID:          spaceID,
			SpaceSlug:        "eng",
			Title:            "PG17 Tencent Meeting Sync",
			Source:           SourceTencentMeeting,
			RetentionPolicy:  RetentionBurn24h,
			CreatedAt:        time.Now().UTC().Add(-26 * time.Hour),
			CaptureSessionID: cs.ID,
			TranscriptMD:     "[00:00:10] Alice: 星核境舟架构确认发布",
			UserNotesMD:      "Keep user notes",
			EnhancedMD:       "## Summary\n星核境舟架构确认发布",
			Segments: []TranscriptSegment{
				{ID: "s1", StartMS: 10000, EndMS: 20000, Timestamp: "00:00:10", Speaker: "Alice", SpeakerName: "Alice", Text: "星核境舟架构确认发布"},
			},
			RawSegments:      []ASRPluginSegment{{StartMS: 10000, EndMS: 20000, SpeakerID: "S0", Text: "星核境舟架构确认发布"}},
			SpeakerCentroids: map[string][]float32{"S0": makeUnitVector(32, 0)},
			SpeakerMatches:   map[string]ASRPluginSpeakerMatch{"S0": {Status: "confirmed", Matched: true, Name: "Alice"}},
		})
		if err != nil || mt.Source != SourceTencentMeeting {
			t.Fatalf("[%s] CreateMeeting(tencent_meeting): err=%v mt=%+v", label, err, mt)
		}

		// Step 3: Action Proposal + Atomic Claim
		approvalID := suitekit.NewUUID()
		prop, err := store.CreateActionProposal(ctx, MeetingActionProposal{
			OrgID:           orgID,
			SpaceID:         spaceID,
			SpaceSlug:       "eng",
			MeetingID:       mt.ID,
			CreatedBy:       userID,
			Title:           "PG17 Proposal",
			EvidenceURI:     BuildCanonicalEvidenceURI("eng", mt.ID, 10000, 20000),
			EvidenceStartMS: 10000,
			EvidenceEndMS:   20000,
			PlaybackStartMS: 7500,
			PlaybackEndMS:   22500,
			ActionURI:       "action://ontology/update_milestone",
			RiskLevel:       "high",
			ApprovalID:      approvalID,
			Status:          ProposalStatusPendingApproval,
			ToneCard:        map[string]any{"schema": "tone.blocks/v1"},
		})
		if err != nil || prop.ID == "" {
			t.Fatalf("[%s] CreateActionProposal: err=%v", label, err)
		}
		_, claimed1, err := store.ClaimPendingProposalByApproval(ctx, approvalID, spaceID, ProposalStatusApproved, userID, "", time.Now().UTC())
		if err != nil || !claimed1 {
			t.Fatalf("[%s] first ClaimPendingProposalByApproval should succeed: err=%v claimed=%t", label, err, claimed1)
		}
		_, claimed2, err := store.ClaimPendingProposalByApproval(ctx, approvalID, spaceID, ProposalStatusApproved, userID, "", time.Now().UTC())
		if err != nil || claimed2 {
			t.Fatalf("[%s] second ClaimPendingProposalByApproval must be idempotent false: err=%v claimed=%t", label, err, claimed2)
		}

		// Millisecond evidence link persistence (12th table: meeting_evidence_links).
		evLink, err := store.CreateEvidenceLink(ctx, MeetingEvidenceLink{
			OrgID:       orgID,
			SpaceID:     spaceID,
			MeetingID:   mt.ID,
			SegmentIdx:  0,
			StartMS:     10000,
			EndMS:       20000,
			Speaker:     "Alice",
			Quote:       "PG17 evidence quote",
			DeepLink:    FormatEvidenceDeepLink(mt.ID, 10000, 20000),
			TargetKind:  TargetKindOntologyAction,
			TargetType:  "ProposeDecisionFromTranscript",
			ApprovalID:  "apr_" + suitekit.NewUUID(),
			PayloadJSON: map[string]any{"risk_level": "medium"},
			Status:      EvidenceLinkStatusPendingApproval,
			CreatedBy:   userID,
			CreatedAt:   time.Now().UTC(),
			UpdatedAt:   time.Now().UTC(),
		})
		if err != nil || evLink.ID == "" {
			t.Fatalf("[%s] CreateEvidenceLink: err=%v", label, err)
		}
		evLinks, err := store.ListEvidenceLinks(ctx, mt.ID)
		if err != nil || len(evLinks) != 1 || evLinks[0].ID != evLink.ID {
			t.Fatalf("[%s] ListEvidenceLinks: err=%v links=%+v", label, err, evLinks)
		}

		// Cascade raw purge must clear raw_segments_json / speaker_centroids_json / speaker_matches_json.
		pr, err := store.PurgeExpiredRaw(ctx, orgID, time.Now().UTC())
		if err != nil || pr.PurgedCount != 1 {
			t.Fatalf("[%s] PurgeExpiredRaw: err=%v pr=%+v", label, err, pr)
		}
		purged, err := store.GetMeeting(ctx, mt.ID)
		if err != nil || len(purged.RawSegments) != 0 || len(purged.SpeakerCentroids) != 0 || len(purged.SpeakerMatches) != 0 || purged.UserNotesMD != "Keep user notes" {
			t.Fatalf("[%s] post-purge meeting state unexpected: err=%v mt=%+v", label, err, purged)
		}
	}

	// Run on adopted non-owner 0001..0006 schema (NO space_slug, NO ownership -> 42501 skipped cleanly!).
	adoptedStore, err := NewPGStore(ctx, roleDSN)
	if err != nil {
		t.Fatalf("NewPGStore on adopted 0001..0006 non-owner failed: %v", err)
	}
	exerciseADR0011PGStore(t, "adopted-0001..0006-non-owner", adoptedStore, false)
	adoptedStore.Close()

	// Run on fresh 0001_init.sql schema and verify 11 tables + 0 cross-schema FKs.
	resetMeetingsTestSchema(t, ctx, adminPool, roleName, rolePass)
	freshStore, err := NewPGStore(ctx, roleDSN)
	if err != nil {
		t.Fatalf("NewPGStore on fresh 0001_init.sql failed: %v", err)
	}
	defer freshStore.Close()

	var tableCount, crossFKCount int
	if err := adminPool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'app_workspace_meetings' AND table_type = 'BASE TABLE' AND table_name <> 'schema_migrations'`).Scan(&tableCount); err != nil {
		t.Fatalf("count tables: %v", err)
	}
	if tableCount != 12 {
		t.Fatalf("expected 12 tables in app_workspace_meetings, got %d", tableCount)
	}
	if err := adminPool.QueryRow(ctx, `
SELECT count(*)
FROM pg_constraint c
JOIN pg_class src ON src.oid = c.conrelid
JOIN pg_namespace src_ns ON src_ns.oid = src.relnamespace
JOIN pg_class dst ON dst.oid = c.confrelid
JOIN pg_namespace dst_ns ON dst_ns.oid = dst.relnamespace
WHERE c.contype = 'f' AND src_ns.nspname = 'app_workspace_meetings' AND dst_ns.nspname <> 'app_workspace_meetings'`).Scan(&crossFKCount); err != nil {
		t.Fatalf("count cross FKs: %v", err)
	}
	if crossFKCount != 0 {
		t.Fatalf("expected 0 cross-schema FKs, got %d", crossFKCount)
	}
	exerciseADR0011PGStore(t, "fresh-0001_init", freshStore, true)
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
