-- workspace-meetings: ADR-0011 Step 3 Incremental Migration (12th table: meeting_evidence_links)
-- Strict ADR-0003 / ADR-0006 isolation: lives under app_workspace_meetings with ZERO physical
-- foreign keys referencing public.* tables, 100% aligned with mod-meetings 0007_meeting_evidence_links.sql.

CREATE TABLE IF NOT EXISTS app_workspace_meetings.meeting_evidence_links (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id       UUID NOT NULL,
    space_id     UUID NOT NULL,
    meeting_id   UUID NOT NULL,
    segment_idx  INT NOT NULL DEFAULT 0 CHECK (segment_idx >= 0),
    start_ms     BIGINT NOT NULL DEFAULT 0 CHECK (start_ms >= 0),
    end_ms       BIGINT NOT NULL DEFAULT 0 CHECK (end_ms >= start_ms),
    speaker      TEXT NOT NULL DEFAULT '',
    quote        TEXT NOT NULL,
    deep_link    TEXT NOT NULL,
    target_kind  TEXT NOT NULL
                 CHECK (target_kind IN ('ontology_object', 'ontology_action', 'approval_card')),
    target_type  TEXT NOT NULL,
    target_id    TEXT NOT NULL DEFAULT '',
    approval_id  TEXT NOT NULL DEFAULT '',
    payload_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    status       TEXT NOT NULL DEFAULT 'pending_approval'
                 CHECK (status IN ('pending_approval', 'committed', 'rejected')),
    created_by   UUID,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_ws_meeting_evidence_links_meeting
    ON app_workspace_meetings.meeting_evidence_links (meeting_id, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_ws_meeting_evidence_links_approval
    ON app_workspace_meetings.meeting_evidence_links (approval_id)
    WHERE approval_id <> '';

CREATE INDEX IF NOT EXISTS idx_ws_meeting_evidence_links_space_status
    ON app_workspace_meetings.meeting_evidence_links (space_id, status, created_at DESC);

ALTER TABLE app_workspace_meetings.meeting_evidence_links ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_meetings.meeting_evidence_links FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_meeting_evidence_links_tenant ON app_workspace_meetings.meeting_evidence_links;
CREATE POLICY p_ws_meeting_evidence_links_tenant ON app_workspace_meetings.meeting_evidence_links
    USING (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    )
    WITH CHECK (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    );
