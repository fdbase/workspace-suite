-- workspace-calendar: Isolated PostgreSQL Schema Migration (5 tables)
-- Strict ADR-0003 / ADR-0006 isolation: all tables live under app_workspace_calendar
-- with ZERO physical foreign keys referencing public.* tables.
-- Cross-domain identity references (org_id, space_id, owner_id, created_by) are logical UUIDs;
-- space deletion cleanup is driven asynchronously by the space.deleted CloudEvent.

CREATE SCHEMA IF NOT EXISTS app_workspace_calendar;

-- 1. calendars
CREATE TABLE IF NOT EXISTS app_workspace_calendar.calendars (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id         UUID NOT NULL,
    space_id       UUID NOT NULL,
    space_slug     TEXT NOT NULL DEFAULT '',
    owner_id       UUID,
    name           TEXT NOT NULL,
    description    TEXT NOT NULL DEFAULT '',
    color_token    TEXT NOT NULL DEFAULT 'accent'
                   CHECK (color_token IN ('accent', 'info', 'success', 'warning', 'danger', 'neutral')),
    external_color TEXT NOT NULL DEFAULT '',
    timezone       TEXT NOT NULL DEFAULT 'UTC',
    visibility     TEXT NOT NULL DEFAULT 'shared'
                   CHECK (visibility IN ('private', 'shared', 'public')),
    provider       TEXT NOT NULL DEFAULT 'local'
                   CHECK (provider IN ('local', 'ics', 'caldav', 'google', 'microsoft', 'feishu')),
    external_id    TEXT NOT NULL DEFAULT '',
    feed_url       TEXT NOT NULL DEFAULT '',
    secret_ref     TEXT NOT NULL DEFAULT '',
    sync_token     TEXT NOT NULL DEFAULT '',
    ctag           TEXT NOT NULL DEFAULT '',
    is_read_only   BOOLEAN NOT NULL DEFAULT false,
    deleted_at     TIMESTAMPTZ,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_ws_calendars_space_active
    ON app_workspace_calendar.calendars (space_id, created_at ASC)
    WHERE deleted_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_ws_calendars_org_active
    ON app_workspace_calendar.calendars (org_id, space_id)
    WHERE deleted_at IS NULL;

-- 2. calendar_events
CREATE TABLE IF NOT EXISTS app_workspace_calendar.calendar_events (
    id                       UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id                   UUID NOT NULL,
    space_id                 UUID NOT NULL,
    space_slug               TEXT NOT NULL DEFAULT '',
    calendar_id              UUID NOT NULL REFERENCES app_workspace_calendar.calendars(id) ON DELETE CASCADE,
    master_event_id          UUID REFERENCES app_workspace_calendar.calendar_events(id) ON DELETE CASCADE,
    recurrence_id            TIMESTAMP WITHOUT TIME ZONE,
    is_cancelled             BOOLEAN NOT NULL DEFAULT false,
    title                    TEXT NOT NULL,
    description              TEXT NOT NULL DEFAULT '',
    location                 TEXT NOT NULL DEFAULT '',
    conference_url           TEXT NOT NULL DEFAULT '',
    dtstart_local            TIMESTAMP WITHOUT TIME ZONE NOT NULL,
    dtend_local              TIMESTAMP WITHOUT TIME ZONE NOT NULL,
    start_tz                 TEXT NOT NULL DEFAULT 'UTC',
    end_tz                   TEXT NOT NULL DEFAULT 'UTC',
    is_floating              BOOLEAN NOT NULL DEFAULT false,
    is_all_day               BOOLEAN NOT NULL DEFAULT false,
    date_span                DATERANGE,
    start_utc                TIMESTAMPTZ NOT NULL,
    end_utc                  TIMESTAMPTZ NOT NULL,
    rrule                    TEXT NOT NULL DEFAULT '',
    exdates                  TIMESTAMP WITHOUT TIME ZONE[] NOT NULL DEFAULT '{}',
    rdates                   TIMESTAMP WITHOUT TIME ZONE[] NOT NULL DEFAULT '{}',
    recurrence_horizon_until TIMESTAMPTZ,
    ical_uid                 TEXT NOT NULL,
    sequence                 INT NOT NULL DEFAULT 0 CHECK (sequence >= 0),
    etag                     TEXT NOT NULL DEFAULT '',
    external_id              TEXT NOT NULL DEFAULT '',
    external_etag            TEXT NOT NULL DEFAULT '',
    sync_origin_hash         TEXT NOT NULL DEFAULT '',
    status                   TEXT NOT NULL DEFAULT 'confirmed'
                             CHECK (status IN ('confirmed', 'tentative', 'cancelled')),
    transparency             TEXT NOT NULL DEFAULT 'opaque'
                             CHECK (transparency IN ('opaque', 'transparent')),
    attendees                JSONB NOT NULL DEFAULT '[]'::jsonb,
    linked_uris              TEXT[] NOT NULL DEFAULT '{}',
    reminder_minutes         INT[] NOT NULL DEFAULT '{15}',
    trust_level              TEXT NOT NULL DEFAULT 'internal'
                             CHECK (trust_level IN ('internal', 'untrusted_external')),
    ical_extra               JSONB NOT NULL DEFAULT '{}'::jsonb,
    idempotency_key          TEXT,
    created_by               UUID,
    deleted_at               TIMESTAMPTZ,
    created_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at               TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_ws_calendar_events_uid_rec
    ON app_workspace_calendar.calendar_events (calendar_id, ical_uid, recurrence_id) NULLS NOT DISTINCT
    WHERE deleted_at IS NULL;

CREATE UNIQUE INDEX IF NOT EXISTS uq_ws_calendar_events_idempotency
    ON app_workspace_calendar.calendar_events (calendar_id, idempotency_key)
    WHERE idempotency_key IS NOT NULL AND deleted_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_ws_calendar_events_cal_active
    ON app_workspace_calendar.calendar_events (calendar_id, start_utc, end_utc)
    WHERE deleted_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_ws_calendar_events_fts
    ON app_workspace_calendar.calendar_events USING GIN (
        to_tsvector('simple', coalesce(title, '') || ' ' || coalesce(description, '') || ' ' || coalesce(location, ''))
    )
    WHERE deleted_at IS NULL;

-- 3. event_occurrences
CREATE TABLE IF NOT EXISTS app_workspace_calendar.event_occurrences (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id          UUID NOT NULL,
    space_id        UUID NOT NULL,
    calendar_id     UUID NOT NULL REFERENCES app_workspace_calendar.calendars(id) ON DELETE CASCADE,
    event_id        UUID NOT NULL REFERENCES app_workspace_calendar.calendar_events(id) ON DELETE CASCADE,
    master_event_id UUID NOT NULL REFERENCES app_workspace_calendar.calendar_events(id) ON DELETE CASCADE,
    recurrence_id   TIMESTAMP WITHOUT TIME ZONE,
    start_utc       TIMESTAMPTZ NOT NULL,
    end_utc         TIMESTAMPTZ NOT NULL,
    is_all_day      BOOLEAN NOT NULL DEFAULT false,
    date_span       DATERANGE,
    status          TEXT NOT NULL DEFAULT 'confirmed'
                    CHECK (status IN ('confirmed', 'tentative', 'cancelled')),
    transparency    TEXT NOT NULL DEFAULT 'opaque'
                    CHECK (transparency IN ('opaque', 'transparent')),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_ws_event_occurrences_cal_time
    ON app_workspace_calendar.event_occurrences (calendar_id, start_utc, end_utc);

CREATE INDEX IF NOT EXISTS idx_ws_event_occurrences_space_time
    ON app_workspace_calendar.event_occurrences (space_id, start_utc, end_utc);

-- 4. calendar_sync_outbox
CREATE TABLE IF NOT EXISTS app_workspace_calendar.calendar_sync_outbox (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id          UUID NOT NULL,
    calendar_id     UUID NOT NULL REFERENCES app_workspace_calendar.calendars(id) ON DELETE CASCADE,
    event_id        UUID REFERENCES app_workspace_calendar.calendar_events(id) ON DELETE CASCADE,
    operation       TEXT NOT NULL CHECK (operation IN ('upsert', 'delete')),
    payload         JSONB NOT NULL DEFAULT '{}'::jsonb,
    attempts        INT NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_error      TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'pending'
                    CHECK (status IN ('pending', 'processing', 'done', 'failed')),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_ws_calendar_sync_outbox_due
    ON app_workspace_calendar.calendar_sync_outbox (status, next_attempt_at ASC)
    WHERE status IN ('pending', 'failed');

-- 5. calendar_reminder_dispatches
CREATE TABLE IF NOT EXISTS app_workspace_calendar.calendar_reminder_dispatches (
    id                   UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id               UUID NOT NULL,
    event_id             UUID NOT NULL REFERENCES app_workspace_calendar.calendar_events(id) ON DELETE CASCADE,
    recurrence_id        TIMESTAMP WITHOUT TIME ZONE,
    lead_minutes         INT NOT NULL CHECK (lead_minutes >= 0),
    occurrence_start_utc TIMESTAMPTZ NOT NULL,
    dispatched_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_ws_calendar_reminder_dispatch
    ON app_workspace_calendar.calendar_reminder_dispatches (event_id, recurrence_id, lead_minutes) NULLS NOT DISTINCT;

-- ============================================================================
-- Multi-Tenant Row-Level Security (ENABLE + FORCE RLS across all 5 tables)
-- ============================================================================
ALTER TABLE app_workspace_calendar.calendars ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_calendar.calendars FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_calendars_tenant ON app_workspace_calendar.calendars;
CREATE POLICY p_ws_calendars_tenant ON app_workspace_calendar.calendars
    USING (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    )
    WITH CHECK (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    );

ALTER TABLE app_workspace_calendar.calendar_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_calendar.calendar_events FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_calendar_events_tenant ON app_workspace_calendar.calendar_events;
CREATE POLICY p_ws_calendar_events_tenant ON app_workspace_calendar.calendar_events
    USING (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    )
    WITH CHECK (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    );

ALTER TABLE app_workspace_calendar.event_occurrences ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_calendar.event_occurrences FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_event_occurrences_tenant ON app_workspace_calendar.event_occurrences;
CREATE POLICY p_ws_event_occurrences_tenant ON app_workspace_calendar.event_occurrences
    USING (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    )
    WITH CHECK (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    );

ALTER TABLE app_workspace_calendar.calendar_sync_outbox ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_calendar.calendar_sync_outbox FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_calendar_sync_outbox_tenant ON app_workspace_calendar.calendar_sync_outbox;
CREATE POLICY p_ws_calendar_sync_outbox_tenant ON app_workspace_calendar.calendar_sync_outbox
    USING (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
    WITH CHECK (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true));

ALTER TABLE app_workspace_calendar.calendar_reminder_dispatches ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_calendar.calendar_reminder_dispatches FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_calendar_reminder_dispatches_tenant ON app_workspace_calendar.calendar_reminder_dispatches;
CREATE POLICY p_ws_calendar_reminder_dispatches_tenant ON app_workspace_calendar.calendar_reminder_dispatches
    USING (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
    WITH CHECK (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true));
