-- workspace-meetings: Isolated PostgreSQL Schema Migration (3 tables)
-- Strict ADR-0003 / ADR-0006 isolation: all tables live under app_workspace_meetings
-- with ZERO physical foreign keys referencing public.* tables.
-- Compliance guardrail: NO cross-meeting biometric voiceprint / speaker table exists by design (BIPA/GDPR/PIPL).

CREATE SCHEMA IF NOT EXISTS app_workspace_meetings;

-- 1. meetings
CREATE TABLE IF NOT EXISTS app_workspace_meetings.meetings (
    id                 UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id             UUID NOT NULL,
    space_id           UUID NOT NULL,
    space_slug         TEXT NOT NULL DEFAULT '',
    title              TEXT NOT NULL,
    source             TEXT NOT NULL DEFAULT 'upload'
                       CHECK (source IN ('desktop_dual_track', 'upload', 'im_import', 'audio_ingest')),
    status             TEXT NOT NULL DEFAULT 'ready'
                       CHECK (status IN ('uploaded', 'transcribing', 'analyzing', 'ready', 'audio_only', 'failed')),
    progress_pct       INT NOT NULL DEFAULT 100 CHECK (progress_pct >= 0 AND progress_pct <= 100),
    stage_message      TEXT NOT NULL DEFAULT '',
    error_message      TEXT NOT NULL DEFAULT '',
    asr_model          TEXT NOT NULL DEFAULT '',
    audio_file_id      UUID,
    audio_filename     TEXT NOT NULL DEFAULT '',
    audio_mime_type    TEXT NOT NULL DEFAULT '',
    audio_size_bytes   BIGINT NOT NULL DEFAULT 0 CHECK (audio_size_bytes >= 0),
    transcript_md_path TEXT NOT NULL DEFAULT '',
    transcript_md      TEXT NOT NULL DEFAULT '',
    user_notes_md      TEXT NOT NULL DEFAULT '',
    enhanced_md        TEXT NOT NULL DEFAULT '',
    summary_json       JSONB NOT NULL DEFAULT '{}'::jsonb,
    action_items       JSONB NOT NULL DEFAULT '[]'::jsonb,
    segments_json      JSONB NOT NULL DEFAULT '[]'::jsonb,
    chapters_json      JSONB NOT NULL DEFAULT '[]'::jsonb,
    keywords_json      JSONB NOT NULL DEFAULT '[]'::jsonb,
    template_key       TEXT NOT NULL DEFAULT 'general',
    project_id         UUID,
    consent_mode       TEXT NOT NULL DEFAULT 'explicit_banner'
                       CHECK (consent_mode IN ('explicit_banner', 'announced_notice', 'local_private', 'none')),
    consent_ack_at     TIMESTAMPTZ,
    retention_policy   TEXT NOT NULL DEFAULT 'keep'
                       CHECK (retention_policy IN ('keep', 'burn_24h', 'burn_7d')),
    purge_raw_at       TIMESTAMPTZ,
    raw_purged_at      TIMESTAMPTZ,
    duration_sec       INT NOT NULL DEFAULT 0 CHECK (duration_sec >= 0),
    created_by         UUID,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_ws_meetings_space_created
    ON app_workspace_meetings.meetings (space_id, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_ws_meetings_space_status
    ON app_workspace_meetings.meetings (space_id, status, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_ws_meetings_fts
    ON app_workspace_meetings.meetings USING GIN (
        to_tsvector('simple', coalesce(title, '') || ' ' || coalesce(transcript_md, '') || ' ' || coalesce(user_notes_md, '') || ' ' || coalesce(enhanced_md, ''))
    );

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
