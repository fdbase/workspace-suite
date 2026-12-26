-- workspace-meetings: Isolated PostgreSQL Schema Migration (11 tables, ADR-0011 Step 1-3)
-- Strict ADR-0003 / ADR-0006 / ADR-0011 isolation: all tables live under app_workspace_meetings
-- with ZERO physical foreign keys referencing public.* tables.
-- Tenant-governed voiceprint compliance (Decision 1A): org_voiceprint_policies defaults to 'disabled'
-- so biometric storage/matching remains fail-closed until explicitly opted in by an org admin/owner.

CREATE SCHEMA IF NOT EXISTS app_workspace_meetings;

-- 1. meetings
CREATE TABLE IF NOT EXISTS app_workspace_meetings.meetings (
    id                       UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id                   UUID NOT NULL,
    space_id                 UUID NOT NULL,
    space_slug               TEXT NOT NULL DEFAULT '',
    title                    TEXT NOT NULL,
    source                   TEXT NOT NULL DEFAULT 'upload'
                             CHECK (source IN (
                                 'desktop_dual_track',
                                 'upload',
                                 'im_import',
                                 'audio_ingest',
                                 'tencent_meeting',
                                 'external_sync'
                             )),
    status                   TEXT NOT NULL DEFAULT 'ready'
                             CHECK (status IN ('uploaded', 'transcribing', 'analyzing', 'ready', 'audio_only', 'failed')),
    progress_pct             INT NOT NULL DEFAULT 100 CHECK (progress_pct >= 0 AND progress_pct <= 100),
    stage_message            TEXT NOT NULL DEFAULT '',
    error_message            TEXT NOT NULL DEFAULT '',
    asr_model                TEXT NOT NULL DEFAULT '',
    audio_file_id            UUID,
    audio_filename           TEXT NOT NULL DEFAULT '',
    audio_mime_type          TEXT NOT NULL DEFAULT '',
    audio_size_bytes         BIGINT NOT NULL DEFAULT 0 CHECK (audio_size_bytes >= 0),
    transcript_md_path       TEXT NOT NULL DEFAULT '',
    transcript_md            TEXT NOT NULL DEFAULT '',
    user_notes_md            TEXT NOT NULL DEFAULT '',
    enhanced_md              TEXT NOT NULL DEFAULT '',
    summary_json             JSONB NOT NULL DEFAULT '{}'::jsonb,
    action_items             JSONB NOT NULL DEFAULT '[]'::jsonb,
    segments_json            JSONB NOT NULL DEFAULT '[]'::jsonb,
    chapters_json            JSONB NOT NULL DEFAULT '[]'::jsonb,
    keywords_json            JSONB NOT NULL DEFAULT '[]'::jsonb,
    search_tokens            TSVECTOR,
    raw_segments_json        JSONB NOT NULL DEFAULT '[]'::jsonb,
    speaker_centroids_json   JSONB NOT NULL DEFAULT '{}'::jsonb,
    speaker_matches_json     JSONB NOT NULL DEFAULT '{}'::jsonb,
    template_key             TEXT NOT NULL DEFAULT 'general',
    project_id               UUID,
    consent_mode             TEXT NOT NULL DEFAULT 'explicit_banner'
                             CHECK (consent_mode IN ('explicit_banner', 'announced_notice', 'local_private', 'none')),
    consent_ack_at           TIMESTAMPTZ,
    retention_policy         TEXT NOT NULL DEFAULT 'keep'
                             CHECK (retention_policy IN ('keep', 'burn_24h', 'burn_7d')),
    purge_raw_at             TIMESTAMPTZ,
    raw_purged_at            TIMESTAMPTZ,
    duration_sec             INT NOT NULL DEFAULT 0 CHECK (duration_sec >= 0),
    created_by               UUID,
    promoted_from_meeting_id UUID,
    promoted_by              UUID,
    promoted_at              TIMESTAMPTZ,
    capture_session_id       UUID,
    created_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at               TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Idempotent column upgrades for pre-existing owned workspace-meetings schemas
-- (safely skipped on SQLSTATE 42501 when non-owner role adopts legacy host tables).
ALTER TABLE app_workspace_meetings.meetings
    ADD COLUMN IF NOT EXISTS search_tokens            TSVECTOR,
    ADD COLUMN IF NOT EXISTS raw_segments_json        JSONB NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN IF NOT EXISTS speaker_centroids_json   JSONB NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN IF NOT EXISTS speaker_matches_json     JSONB NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN IF NOT EXISTS promoted_from_meeting_id UUID,
    ADD COLUMN IF NOT EXISTS promoted_by              UUID,
    ADD COLUMN IF NOT EXISTS promoted_at              TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS capture_session_id       UUID;

CREATE INDEX IF NOT EXISTS idx_ws_meetings_space_created
    ON app_workspace_meetings.meetings (space_id, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_ws_meetings_space_status
    ON app_workspace_meetings.meetings (space_id, status, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_ws_meetings_fts
    ON app_workspace_meetings.meetings USING GIN (
        to_tsvector('simple', coalesce(title, '') || ' ' || coalesce(transcript_md, '') || ' ' || coalesce(user_notes_md, '') || ' ' || coalesce(enhanced_md, ''))
    );

CREATE INDEX IF NOT EXISTS idx_ws_meetings_search_tokens_gin
    ON app_workspace_meetings.meetings USING GIN (search_tokens);

CREATE INDEX IF NOT EXISTS idx_ws_meetings_promoted_from
    ON app_workspace_meetings.meetings (promoted_from_meeting_id)
    WHERE promoted_from_meeting_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_ws_meetings_capture_session
    ON app_workspace_meetings.meetings (capture_session_id)
    WHERE capture_session_id IS NOT NULL;

-- 2. meeting_rules
CREATE TABLE IF NOT EXISTS app_workspace_meetings.meeting_rules (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id          UUID NOT NULL,
    space_id        UUID NOT NULL,
    space_slug      TEXT NOT NULL DEFAULT '',
    kind            TEXT NOT NULL CHECK (kind IN ('template', 'recipe')),
    name            TEXT NOT NULL,
    prompt_template TEXT NOT NULL DEFAULT '',
    target_table_id UUID,
    auto_extract    BOOLEAN NOT NULL DEFAULT false,
    enabled         BOOLEAN NOT NULL DEFAULT true,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_ws_meeting_rules_space_kind
    ON app_workspace_meetings.meeting_rules (space_id, kind, enabled, created_at DESC);

-- 3. meeting_attachments
CREATE TABLE IF NOT EXISTS app_workspace_meetings.meeting_attachments (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    meeting_id     UUID NOT NULL REFERENCES app_workspace_meetings.meetings(id) ON DELETE CASCADE,
    org_id         UUID NOT NULL,
    space_id       UUID NOT NULL,
    file_id        UUID,
    filename       TEXT NOT NULL,
    mime_type      TEXT NOT NULL DEFAULT '',
    size_bytes     BIGINT NOT NULL DEFAULT 0 CHECK (size_bytes >= 0),
    kind           TEXT NOT NULL DEFAULT 'document'
                   CHECK (kind IN ('document', 'transcript', 'slides', 'notes', 'audio')),
    parse_status   TEXT NOT NULL DEFAULT 'ready'
                   CHECK (parse_status IN ('pending', 'ready', 'fallback', 'failed')),
    parse_error    TEXT NOT NULL DEFAULT '',
    extracted_text TEXT NOT NULL DEFAULT '',
    char_count     INT NOT NULL DEFAULT 0 CHECK (char_count >= 0),
    created_by     UUID,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_ws_meeting_attachments_meeting
    ON app_workspace_meetings.meeting_attachments (meeting_id, created_at DESC);

-- 4. org_voiceprint_policies (ADR-0011 Step 1, Decision 1A)
CREATE TABLE IF NOT EXISTS app_workspace_meetings.org_voiceprint_policies (
    org_id      UUID PRIMARY KEY,
    policy      TEXT NOT NULL DEFAULT 'disabled'
                CHECK (policy IN ('disabled', 'personal_only', 'org_opt_in')),
    updated_by  UUID,
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 5. speaker_voiceprints (ADR-0011 Step 1)
CREATE TABLE IF NOT EXISTS app_workspace_meetings.speaker_voiceprints (
    id                 UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id             UUID NOT NULL,
    owner_user_id      UUID,
    linked_user_id     UUID,
    display_name       TEXT NOT NULL,
    role               TEXT NOT NULL DEFAULT 'contact'
                       CHECK (role IN ('me', 'contact')),
    aliases            JSONB NOT NULL DEFAULT '[]'::jsonb,
    embedding_model_id TEXT NOT NULL DEFAULT 'campp-192-v1',
    centroid_vec       BYTEA NOT NULL,
    auto_update        BOOLEAN NOT NULL DEFAULT true,
    consent_source     TEXT NOT NULL DEFAULT 'explicit_enroll'
                       CHECK (consent_source IN ('explicit_enroll', 'meeting_claim')),
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_ws_speaker_voiceprints_org
    ON app_workspace_meetings.speaker_voiceprints (org_id, updated_at DESC);

CREATE INDEX IF NOT EXISTS idx_ws_speaker_voiceprints_org_owner
    ON app_workspace_meetings.speaker_voiceprints (org_id, owner_user_id)
    WHERE owner_user_id IS NOT NULL;

-- 6. voiceprint_prototypes (ADR-0011 Step 1, <= 12 cross-environment prototypes per speaker)
CREATE TABLE IF NOT EXISTS app_workspace_meetings.voiceprint_prototypes (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    voiceprint_id UUID NOT NULL REFERENCES app_workspace_meetings.speaker_voiceprints(id) ON DELETE CASCADE,
    org_id        UUID NOT NULL,
    source_tag    TEXT NOT NULL DEFAULT '',
    proto_vec     BYTEA NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_ws_voiceprint_prototypes_vp
    ON app_workspace_meetings.voiceprint_prototypes (voiceprint_id, created_at ASC);

-- 7. asr_glossary_terms (ADR-0011 Step 1)
CREATE TABLE IF NOT EXISTS app_workspace_meetings.asr_glossary_terms (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id        UUID NOT NULL,
    space_id      UUID,
    space_slug    TEXT NOT NULL DEFAULT '',
    kind          TEXT NOT NULL DEFAULT 'hotword'
                  CHECK (kind IN ('hotword', 'correction')),
    term          TEXT NOT NULL DEFAULT '',
    wrong_pattern TEXT NOT NULL DEFAULT '',
    right_text    TEXT NOT NULL DEFAULT '',
    match_mode    TEXT NOT NULL DEFAULT 'literal'
                  CHECK (match_mode IN ('literal', 'ignorecase', 'regex')),
    weight        DOUBLE PRECISION NOT NULL DEFAULT 1.0,
    hits          INT NOT NULL DEFAULT 0 CHECK (hits >= 0),
    enabled       BOOLEAN NOT NULL DEFAULT true,
    created_by    UUID,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_ws_asr_glossary_org_space
    ON app_workspace_meetings.asr_glossary_terms (org_id, space_id, kind, enabled);

-- 8. asr_evolution_candidates (ADR-0011 Step 1 & Step 3 evolve-diff flywheel)
CREATE TABLE IF NOT EXISTS app_workspace_meetings.asr_evolution_candidates (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id       UUID NOT NULL,
    space_id     UUID,
    space_slug   TEXT NOT NULL DEFAULT '',
    meeting_id   UUID,
    wrong_text   TEXT NOT NULL,
    right_text   TEXT NOT NULL,
    occurrences  INT NOT NULL DEFAULT 1 CHECK (occurrences >= 1),
    pinyin_match BOOLEAN NOT NULL DEFAULT false,
    pinyin_near  BOOLEAN NOT NULL DEFAULT false,
    status       TEXT NOT NULL DEFAULT 'pending'
                 CHECK (status IN ('pending', 'applied', 'rejected')),
    reviewed_by  UUID,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_ws_asr_evolution_org_status
    ON app_workspace_meetings.asr_evolution_candidates (org_id, status, updated_at DESC);

-- 9. capture_sessions (ADR-0011 Step 2 & Step 3 coverage_gaps)
CREATE TABLE IF NOT EXISTS app_workspace_meetings.capture_sessions (
    id                 UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id             UUID NOT NULL,
    space_id           UUID NOT NULL,
    space_slug         TEXT NOT NULL DEFAULT '',
    user_id            UUID,
    device_id          TEXT NOT NULL DEFAULT '',
    source_type        TEXT NOT NULL DEFAULT 'webhook'
                       CHECK (source_type IN (
                           'desktop_dual_track',
                           'mobile_ios',
                           'mobile_android',
                           'usb_watch',
                           'omi_ble',
                           'webhook'
                       )),
    channel_layout     TEXT NOT NULL DEFAULT 'mono'
                       CHECK (channel_layout IN ('mono', 'stereo', 'dual_track', 'dual_track_lr')),
    started_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    ended_at           TIMESTAMPTZ,
    status             TEXT NOT NULL DEFAULT 'recording'
                       CHECK (status IN ('recording', 'finalized', 'merged', 'cancelled')),
    meeting_id         UUID,
    dedup_group_id     UUID,
    primary_session_id UUID REFERENCES app_workspace_meetings.capture_sessions(id) ON DELETE SET NULL,
    quality_score      DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (quality_score >= 0),
    coverage_gaps      JSONB NOT NULL DEFAULT '[]'::jsonb,
    metadata_json      JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);

ALTER TABLE app_workspace_meetings.capture_sessions
    ADD COLUMN IF NOT EXISTS coverage_gaps JSONB NOT NULL DEFAULT '[]'::jsonb;

CREATE INDEX IF NOT EXISTS idx_ws_capture_sessions_org_space_time
    ON app_workspace_meetings.capture_sessions (org_id, space_id, started_at DESC);

CREATE INDEX IF NOT EXISTS idx_ws_capture_sessions_org_time
    ON app_workspace_meetings.capture_sessions (org_id, started_at DESC);

CREATE INDEX IF NOT EXISTS idx_ws_capture_sessions_dedup_group
    ON app_workspace_meetings.capture_sessions (dedup_group_id)
    WHERE dedup_group_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_ws_capture_sessions_meeting
    ON app_workspace_meetings.capture_sessions (meeting_id)
    WHERE meeting_id IS NOT NULL;

-- 10. audio_segments (ADR-0011 Step 2 L1/L3 audio fingerprint deduplication)
CREATE TABLE IF NOT EXISTS app_workspace_meetings.audio_segments (
    id                      UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    session_id              UUID NOT NULL REFERENCES app_workspace_meetings.capture_sessions(id) ON DELETE CASCADE,
    org_id                  UUID NOT NULL,
    seq_no                  INT NOT NULL CHECK (seq_no >= 0),
    start_ms                BIGINT NOT NULL DEFAULT 0 CHECK (start_ms >= 0),
    end_ms                  BIGINT NOT NULL DEFAULT 0 CHECK (end_ms >= start_ms),
    sha256                  TEXT NOT NULL,
    audio_fingerprint       TEXT NOT NULL DEFAULT '',
    vfs_file_id             UUID,
    duration_ms             BIGINT NOT NULL DEFAULT 0 CHECK (duration_ms >= 0),
    size_bytes              BIGINT NOT NULL DEFAULT 0 CHECK (size_bytes >= 0),
    dedup_status            TEXT NOT NULL DEFAULT 'unique'
                            CHECK (dedup_status IN ('unique', 'dup_exact')),
    duplicate_of_segment_id UUID REFERENCES app_workspace_meetings.audio_segments(id) ON DELETE SET NULL,
    created_at              TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_ws_audio_segments_session_seq
    ON app_workspace_meetings.audio_segments (session_id, seq_no);

CREATE INDEX IF NOT EXISTS idx_ws_audio_segments_org_sha256
    ON app_workspace_meetings.audio_segments (org_id, sha256);

CREATE INDEX IF NOT EXISTS idx_ws_audio_segments_session_seq
    ON app_workspace_meetings.audio_segments (session_id, seq_no ASC);

-- 11. meeting_action_proposals (ADR-0011 Step 3 HITL Ontology Action Proposals)
CREATE TABLE IF NOT EXISTS app_workspace_meetings.meeting_action_proposals (
    id                    UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id                UUID NOT NULL,
    space_id              UUID NOT NULL,
    space_slug            TEXT NOT NULL DEFAULT '',
    meeting_id            UUID NOT NULL,
    created_by            UUID,
    decided_by            UUID,
    title                 TEXT NOT NULL DEFAULT '',
    summary               TEXT NOT NULL DEFAULT '',
    evidence_uri          TEXT NOT NULL,
    evidence_start_ms     BIGINT NOT NULL DEFAULT 0 CHECK (evidence_start_ms >= 0),
    evidence_end_ms       BIGINT NOT NULL DEFAULT 0 CHECK (evidence_end_ms >= evidence_start_ms),
    playback_start_ms     BIGINT NOT NULL DEFAULT 0 CHECK (playback_start_ms >= 0),
    playback_end_ms       BIGINT NOT NULL DEFAULT 0 CHECK (playback_end_ms >= playback_start_ms),
    action_uri            TEXT NOT NULL,
    risk_level            TEXT NOT NULL DEFAULT 'high'
                          CHECK (risk_level IN ('low', 'medium', 'high', 'critical')),
    payload_json          JSONB NOT NULL DEFAULT '{}'::jsonb,
    tone_card_json        JSONB NOT NULL DEFAULT '{}'::jsonb,
    approval_id           UUID,
    status                TEXT NOT NULL DEFAULT 'draft'
                          CHECK (status IN ('draft', 'pending_approval', 'approved', 'executed', 'rejected', 'failed')),
    execution_result_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    error_message         TEXT NOT NULL DEFAULT '',
    decided_at            TIMESTAMPTZ,
    executed_at           TIMESTAMPTZ,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_ws_meeting_action_proposals_meeting
    ON app_workspace_meetings.meeting_action_proposals (meeting_id, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_ws_meeting_action_proposals_org_space_status
    ON app_workspace_meetings.meeting_action_proposals (org_id, space_id, status, created_at DESC);

CREATE UNIQUE INDEX IF NOT EXISTS uq_ws_meeting_action_proposals_approval
    ON app_workspace_meetings.meeting_action_proposals (approval_id)
    WHERE approval_id IS NOT NULL;

-- ============================================================================
-- Multi-Tenant Row-Level Security (ENABLE + FORCE RLS across all 11 tables)
-- ============================================================================
ALTER TABLE app_workspace_meetings.meetings ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_meetings.meetings FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_meetings_tenant ON app_workspace_meetings.meetings;
CREATE POLICY p_ws_meetings_tenant ON app_workspace_meetings.meetings
    USING (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    )
    WITH CHECK (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    );

ALTER TABLE app_workspace_meetings.meeting_rules ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_meetings.meeting_rules FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_meeting_rules_tenant ON app_workspace_meetings.meeting_rules;
CREATE POLICY p_ws_meeting_rules_tenant ON app_workspace_meetings.meeting_rules
    USING (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    )
    WITH CHECK (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    );

ALTER TABLE app_workspace_meetings.meeting_attachments ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_meetings.meeting_attachments FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_meeting_attachments_tenant ON app_workspace_meetings.meeting_attachments;
CREATE POLICY p_ws_meeting_attachments_tenant ON app_workspace_meetings.meeting_attachments
    USING (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    )
    WITH CHECK (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    );

ALTER TABLE app_workspace_meetings.org_voiceprint_policies ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_meetings.org_voiceprint_policies FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_org_voiceprint_policies_tenant ON app_workspace_meetings.org_voiceprint_policies;
CREATE POLICY p_ws_org_voiceprint_policies_tenant ON app_workspace_meetings.org_voiceprint_policies
    USING (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
    WITH CHECK (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true));

ALTER TABLE app_workspace_meetings.speaker_voiceprints ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_meetings.speaker_voiceprints FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_speaker_voiceprints_tenant ON app_workspace_meetings.speaker_voiceprints;
CREATE POLICY p_ws_speaker_voiceprints_tenant ON app_workspace_meetings.speaker_voiceprints
    USING (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
    WITH CHECK (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true));

ALTER TABLE app_workspace_meetings.voiceprint_prototypes ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_meetings.voiceprint_prototypes FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_voiceprint_prototypes_tenant ON app_workspace_meetings.voiceprint_prototypes;
CREATE POLICY p_ws_voiceprint_prototypes_tenant ON app_workspace_meetings.voiceprint_prototypes
    USING (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
    WITH CHECK (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true));

ALTER TABLE app_workspace_meetings.asr_glossary_terms ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_meetings.asr_glossary_terms FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_asr_glossary_terms_tenant ON app_workspace_meetings.asr_glossary_terms;
CREATE POLICY p_ws_asr_glossary_terms_tenant ON app_workspace_meetings.asr_glossary_terms
    USING (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    )
    WITH CHECK (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    );

ALTER TABLE app_workspace_meetings.asr_evolution_candidates ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_meetings.asr_evolution_candidates FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_asr_evolution_candidates_tenant ON app_workspace_meetings.asr_evolution_candidates;
CREATE POLICY p_ws_asr_evolution_candidates_tenant ON app_workspace_meetings.asr_evolution_candidates
    USING (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    )
    WITH CHECK (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    );

ALTER TABLE app_workspace_meetings.capture_sessions ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_meetings.capture_sessions FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_capture_sessions_tenant ON app_workspace_meetings.capture_sessions;
CREATE POLICY p_ws_capture_sessions_tenant ON app_workspace_meetings.capture_sessions
    USING (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    )
    WITH CHECK (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    );

ALTER TABLE app_workspace_meetings.audio_segments ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_meetings.audio_segments FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_audio_segments_tenant ON app_workspace_meetings.audio_segments;
CREATE POLICY p_ws_audio_segments_tenant ON app_workspace_meetings.audio_segments
    USING (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
    WITH CHECK (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true));

ALTER TABLE app_workspace_meetings.meeting_action_proposals ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_meetings.meeting_action_proposals FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_meeting_action_proposals_tenant ON app_workspace_meetings.meeting_action_proposals;
CREATE POLICY p_ws_meeting_action_proposals_tenant ON app_workspace_meetings.meeting_action_proposals
    USING (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    )
    WITH CHECK (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    );
