package calendar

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

func TestCalendarPGStoreSchemaCompatibilityUnits(t *testing.T) {
	adopted := newPGStoreWithColumns(nil, suitekit.SchemaColumns{
		"calendars":       {"id": true, "org_id": true, "space_id": true},
		"calendar_events": {"id": true, "org_id": true, "space_id": true, "calendar_id": true},
	})
	if adopted.calendarsHasSpaceSlug || adopted.eventsHasSpaceSlug {
		t.Fatalf("adopted legacy columns must disable space_slug flags")
	}
	if adopted.calendarSpaceSlugExpr() != "''::text" || adopted.eventSpaceSlugExpr() != "''::text" {
		t.Fatalf("expected ''::text fallback expressions")
	}

	fresh := newPGStoreWithColumns(nil, suitekit.SchemaColumns{
		"calendars":       {"id": true, "space_slug": true},
		"calendar_events": {"id": true, "space_slug": true},
	})
	if !fresh.calendarsHasSpaceSlug || !fresh.eventsHasSpaceSlug {
		t.Fatalf("fresh columns must enable space_slug flags")
	}
	if fresh.calendarSpaceSlugExpr() != "space_slug" || fresh.eventSpaceSlugExpr() != "space_slug" {
		t.Fatalf("expected space_slug expressions on fresh schema")
	}
}

func TestCalendarPGStoreAdoptedNonOwnerAndFreshIntegration(t *testing.T) {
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

	roleName := "role_app_workspace_calendar"
	rolePass := "test_adopt_cal_pass_2026"
	roleDSN := rewriteDSNUser(t, adminDSN, roleName, rolePass)

	resetCalendarTestSchema(t, ctx, adminPool, roleName, rolePass)
	t.Cleanup(func() {
		_, _ = adminPool.Exec(context.Background(), `DROP SCHEMA IF EXISTS app_workspace_calendar CASCADE`)
	})

	// 1. Simulate fdbase migrate-adopt-external: legacy tables WITHOUT space_slug owned by admin,
	//    with least-privilege DML/sequence grants to role_app_workspace_calendar.
	legacyDDL := `
CREATE TABLE app_workspace_calendar.calendars (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id UUID NOT NULL,
    space_id UUID NOT NULL,
    owner_id UUID,
    name TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    color_token TEXT NOT NULL DEFAULT 'accent',
    external_color TEXT NOT NULL DEFAULT '',
    timezone TEXT NOT NULL DEFAULT 'UTC',
    visibility TEXT NOT NULL DEFAULT 'shared',
    provider TEXT NOT NULL DEFAULT 'local',
    external_id TEXT NOT NULL DEFAULT '',
    feed_url TEXT NOT NULL DEFAULT '',
    secret_ref TEXT NOT NULL DEFAULT '',
    sync_token TEXT NOT NULL DEFAULT '',
    ctag TEXT NOT NULL DEFAULT '',
    is_read_only BOOLEAN NOT NULL DEFAULT false,
    deleted_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE app_workspace_calendar.calendar_events (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id UUID NOT NULL,
    space_id UUID NOT NULL,
    calendar_id UUID NOT NULL REFERENCES app_workspace_calendar.calendars(id) ON DELETE CASCADE,
    master_event_id UUID REFERENCES app_workspace_calendar.calendar_events(id) ON DELETE CASCADE,
    recurrence_id TIMESTAMP WITHOUT TIME ZONE,
    is_cancelled BOOLEAN NOT NULL DEFAULT false,
    title TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    location TEXT NOT NULL DEFAULT '',
    conference_url TEXT NOT NULL DEFAULT '',
    dtstart_local TIMESTAMP WITHOUT TIME ZONE NOT NULL,
    dtend_local TIMESTAMP WITHOUT TIME ZONE NOT NULL,
    start_tz TEXT NOT NULL DEFAULT 'UTC',
    end_tz TEXT NOT NULL DEFAULT 'UTC',
    is_floating BOOLEAN NOT NULL DEFAULT false,
    is_all_day BOOLEAN NOT NULL DEFAULT false,
    date_span DATERANGE,
    start_utc TIMESTAMPTZ NOT NULL,
    end_utc TIMESTAMPTZ NOT NULL,
    rrule TEXT NOT NULL DEFAULT '',
    exdates TIMESTAMP WITHOUT TIME ZONE[] NOT NULL DEFAULT '{}',
    rdates TIMESTAMP WITHOUT TIME ZONE[] NOT NULL DEFAULT '{}',
    recurrence_horizon_until TIMESTAMPTZ,
    ical_uid TEXT NOT NULL,
    sequence INT NOT NULL DEFAULT 0,
    etag TEXT NOT NULL DEFAULT '',
    external_id TEXT NOT NULL DEFAULT '',
    external_etag TEXT NOT NULL DEFAULT '',
    sync_origin_hash TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'confirmed',
    transparency TEXT NOT NULL DEFAULT 'opaque',
    attendees JSONB NOT NULL DEFAULT '[]'::jsonb,
    linked_uris TEXT[] NOT NULL DEFAULT '{}',
    reminder_minutes INT[] NOT NULL DEFAULT '{15}',
    trust_level TEXT NOT NULL DEFAULT 'internal',
    ical_extra JSONB NOT NULL DEFAULT '{}'::jsonb,
    idempotency_key TEXT,
    created_by UUID,
    deleted_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE app_workspace_calendar.event_occurrences (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id UUID NOT NULL,
    space_id UUID NOT NULL,
    calendar_id UUID NOT NULL REFERENCES app_workspace_calendar.calendars(id) ON DELETE CASCADE,
    event_id UUID NOT NULL REFERENCES app_workspace_calendar.calendar_events(id) ON DELETE CASCADE,
    master_event_id UUID NOT NULL REFERENCES app_workspace_calendar.calendar_events(id) ON DELETE CASCADE,
    recurrence_id TIMESTAMP WITHOUT TIME ZONE,
    start_utc TIMESTAMPTZ NOT NULL,
    end_utc TIMESTAMPTZ NOT NULL,
    is_all_day BOOLEAN NOT NULL DEFAULT false,
    date_span DATERANGE,
    status TEXT NOT NULL DEFAULT 'confirmed',
    transparency TEXT NOT NULL DEFAULT 'opaque',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE app_workspace_calendar.calendar_sync_outbox (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id UUID NOT NULL,
    calendar_id UUID NOT NULL REFERENCES app_workspace_calendar.calendars(id) ON DELETE CASCADE,
    event_id UUID REFERENCES app_workspace_calendar.calendar_events(id) ON DELETE CASCADE,
    operation TEXT NOT NULL,
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    attempts INT NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_error TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'pending',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE app_workspace_calendar.calendar_reminder_dispatches (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id UUID NOT NULL,
    event_id UUID NOT NULL REFERENCES app_workspace_calendar.calendar_events(id) ON DELETE CASCADE,
    recurrence_id TIMESTAMP WITHOUT TIME ZONE,
    lead_minutes INT NOT NULL,
    occurrence_start_utc TIMESTAMPTZ NOT NULL,
    dispatched_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA app_workspace_calendar TO role_app_workspace_calendar;
GRANT USAGE, SELECT, UPDATE ON ALL SEQUENCES IN SCHEMA app_workspace_calendar TO role_app_workspace_calendar;
`
	if _, err := adminPool.Exec(ctx, legacyDDL); err != nil {
		t.Fatalf("seed adopted legacy calendar tables: %v", err)
	}

	legacyOrgID := suitekit.NewUUID()
	legacySpaceID := suitekit.NewUUID()
	legacyCalID := suitekit.NewUUID()
	if _, err := adminPool.Exec(ctx,
		`INSERT INTO app_workspace_calendar.calendars (id, org_id, space_id, name) VALUES ($1,$2,$3,'Adopted Team Cal')`,
		legacyCalID, legacyOrgID, legacySpaceID,
	); err != nil {
		t.Fatalf("insert legacy calendar row: %v", err)
	}

	// 2. Open PGStore as non-owner role_app_workspace_calendar: must NOT crash with 42501 or 42703.
	store, err := NewPGStore(ctx, roleDSN)
	if err != nil {
		t.Fatalf("NewPGStore on adopted non-owner schema failed: %v", err)
	}
	defer store.Close()

	if store.calendarsHasSpaceSlug || store.eventsHasSpaceSlug {
		t.Fatalf("expected space_slug absent on adopted legacy tables")
	}

	tenantCtx := suitekit.WithTenantContext(ctx, legacyOrgID, "")
	cals, err := store.ListCalendars(tenantCtx, CalendarFilter{SpaceSlug: "engineering"})
	if err != nil || len(cals) != 1 || cals[0].ID != legacyCalID {
		t.Fatalf("ListCalendars on adopted schema failed: err=%v cals=%+v", err, cals)
	}

	newCal, err := store.CreateCalendar(tenantCtx, Calendar{OrgID: legacyOrgID, SpaceID: legacySpaceID, SpaceSlug: "engineering", Name: "New Cal"})
	if err != nil {
		t.Fatalf("CreateCalendar on adopted schema failed: %v", err)
	}
	start := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	ev, err := store.CreateEvent(tenantCtx, Event{
		CalendarID: newCal.ID,
		SpaceSlug:  "engineering",
		Title:      "Adopted Standup",
		StartUTC:   start,
		EndUTC:     start.Add(30 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateEvent on adopted schema failed: %v", err)
	}
	if got, err := store.GetEvent(tenantCtx, ev.ID); err != nil || got.Title != "Adopted Standup" {
		t.Fatalf("GetEvent on adopted schema failed: err=%v got=%+v", err, got)
	}
	if evs, err := store.ListEvents(tenantCtx, EventFilter{SpaceSlug: "engineering", CalendarID: newCal.ID}); err != nil || len(evs) != 1 {
		t.Fatalf("ListEvents on adopted schema failed: err=%v evs=%+v", err, evs)
	}
	if hits, err := store.SearchEvents(tenantCtx, SearchFilter{Query: "Standup", SpaceSlugs: []string{"engineering"}, Limit: 10}); err != nil || len(hits) != 1 {
		t.Fatalf("SearchEvents on adopted schema failed: err=%v hits=%+v", err, hits)
	}
	if removed, err := store.DeleteBySpace(tenantCtx, legacySpaceID, "engineering"); err != nil || removed != 2 {
		t.Fatalf("DeleteBySpace on adopted schema failed: err=%v removed=%d", err, removed)
	}
	store.Close()

	// 3. Fresh 0001_init.sql schema under least-privilege role_app_workspace_calendar.
	resetCalendarTestSchema(t, ctx, adminPool, roleName, rolePass)
	freshStore, err := NewPGStore(ctx, roleDSN)
	if err != nil {
		t.Fatalf("NewPGStore on fresh schema failed: %v", err)
	}
	defer freshStore.Close()
	if !freshStore.calendarsHasSpaceSlug || !freshStore.eventsHasSpaceSlug {
		t.Fatalf("expected space_slug present on fresh schema")
	}
	c1, err := freshStore.CreateCalendar(tenantCtx, Calendar{OrgID: legacyOrgID, SpaceSlug: "eng", Name: "Eng"})
	if err != nil {
		t.Fatalf("CreateCalendar fresh: %v", err)
	}
	if _, err := freshStore.CreateCalendar(tenantCtx, Calendar{OrgID: legacyOrgID, SpaceSlug: "fin", Name: "Fin"}); err != nil {
		t.Fatalf("CreateCalendar fresh 2: %v", err)
	}
	engCals, err := freshStore.ListCalendars(tenantCtx, CalendarFilter{SpaceSlug: "eng"})
	if err != nil || len(engCals) != 1 || engCals[0].ID != c1.ID {
		t.Fatalf("expected space_slug filtering on fresh schema, got err=%v cals=%+v", err, engCals)
	}
}

func resetCalendarTestSchema(t *testing.T, ctx context.Context, admin *pgxpool.Pool, roleName, rolePass string) {
	t.Helper()
	ddl := fmt.Sprintf(`
BEGIN;
SELECT pg_advisory_xact_lock(7391001);
DROP SCHEMA IF EXISTS app_workspace_calendar CASCADE;
CREATE SCHEMA app_workspace_calendar;
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '%s') THEN
        CREATE ROLE %s LOGIN PASSWORD '%s' NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT;
    ELSE
        ALTER ROLE %s WITH LOGIN PASSWORD '%s';
    END IF;
END $$;
REVOKE ALL ON SCHEMA public FROM %s;
GRANT USAGE, CREATE ON SCHEMA app_workspace_calendar TO %s;
COMMIT;
`, roleName, roleName, rolePass, roleName, rolePass, roleName, roleName)
	if _, err := admin.Exec(ctx, ddl); err != nil {
		t.Fatalf("reset calendar test schema: %v", err)
	}
}

func rewriteDSNUser(t *testing.T, dsn, user, pass string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	u.User = url.UserPassword(user, pass)
	return u.String()
}
