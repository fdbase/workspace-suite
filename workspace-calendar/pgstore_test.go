package calendar

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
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

func TestCalendarPGStoreEndToEnd(t *testing.T) {
	dsn := requirePGTestDSN(t)
	ctx := context.Background()

	// Idempotent migration: calling NewPGStore twice must succeed cleanly.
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

	// Verify zero cross-public FKs in PostgreSQL catalog for app_workspace_calendar.
	var badFKCount int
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

	orgID := suitekit.NewUUID()
	otherOrgID := suitekit.NewUUID()
	spaceID := suitekit.NewUUID()
	ownerID := suitekit.NewUUID()
	otherUserID := suitekit.NewUUID()
	spaceSlug := "pg-cal-" + suitekit.NewUUID()[:8]
	ctx = suitekit.WithTenantContext(ctx, orgID, "")
	t.Cleanup(func() {
		_, _ = store.DeleteBySpace(suitekit.WithTenantContext(context.Background(), orgID, ""), spaceID, spaceSlug)
	})

	// Non-UUID lookup must return ErrNotFound rather than PG cast error.
	if _, err := store.GetCalendar(ctx, "not-a-uuid"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for non-UUID calendar id, got %v", err)
	}
	if _, err := store.GetEvent(ctx, "not-a-uuid"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for non-UUID event id, got %v", err)
	}

	// Create shared + private calendars.
	cal, err := store.CreateCalendar(ctx, Calendar{
		OrgID:       orgID,
		SpaceID:     spaceID,
		SpaceSlug:   spaceSlug,
		OwnerID:     ownerID,
		Name:        "PG Engineering Calendar",
		Description: "Real PG17 integration calendar",
		Timezone:    "Asia/Shanghai",
		Visibility:  VisibilityShared,
	})
	if err != nil {
		t.Fatalf("CreateCalendar: %v", err)
	}
	privCal, err := store.CreateCalendar(ctx, Calendar{
		OrgID:      orgID,
		SpaceID:    spaceID,
		SpaceSlug:  spaceSlug,
		OwnerID:    ownerID,
		Name:       "PG Private Calendar",
		Timezone:   "Asia/Shanghai",
		Visibility: VisibilityPrivate,
	})
	if err != nil {
		t.Fatalf("CreateCalendar private: %v", err)
	}

	// UpdateCalendar metadata.
	newDesc := "Updated PG17 calendar description"
	updCal, err := store.UpdateCalendar(ctx, cal.ID, CalendarPatch{Description: &newDesc})
	if err != nil || updCal.Description != newDesc {
		t.Fatalf("UpdateCalendar failed: err=%v cal=%+v", err, updCal)
	}

	// ListCalendars private ACL & OrgID isolation in SQL.
	ownerCals, err := store.ListCalendars(ctx, CalendarFilter{OrgID: orgID, SpaceSlug: spaceSlug, FilterPrivate: true, ViewerUserID: ownerID})
	if err != nil || len(ownerCals) != 2 {
		t.Fatalf("owner should see 2 calendars, err=%v len=%d", err, len(ownerCals))
	}
	otherCals, err := store.ListCalendars(ctx, CalendarFilter{OrgID: orgID, SpaceSlug: spaceSlug, FilterPrivate: true, ViewerUserID: otherUserID})
	if err != nil || len(otherCals) != 1 || otherCals[0].ID != cal.ID {
		t.Fatalf("other user should see only shared calendar, err=%v cals=%+v", err, otherCals)
	}
	crossOrgCals, err := store.ListCalendars(suitekit.WithTenantContext(ctx, otherOrgID, ""), CalendarFilter{OrgID: otherOrgID, SpaceSlug: spaceSlug, FilterPrivate: true, ViewerUserID: ownerID})
	if err != nil || len(crossOrgCals) != 0 {
		t.Fatalf("cross-org query must return 0 calendars, err=%v cals=%+v", err, crossOrgCals)
	}

	// Create events & verify dtstart_local/dtend_local stored in Asia/Shanghai (UTC+8), NOT UTC!
	t0 := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC) // 09:00 Asia/Shanghai
	ev1, err := store.CreateEvent(ctx, Event{
		CalendarID:      cal.ID,
		Title:           "PG17 Architecture Review",
		Description:     "Verify isolated app_workspace_calendar schema",
		Location:        "Room 401",
		ConferenceURL:   "https://meet.example.com/pg17",
		StartUTC:        t0,
		EndUTC:          t0.Add(time.Hour),
		StartTZ:         "Asia/Shanghai",
		ReminderMinutes: []int{15},
		CreatedBy:       ownerID,
	})
	if err != nil {
		t.Fatalf("CreateEvent ev1: %v", err)
	}
	var dbDTStartLocal string
	if err := store.pool.QueryRow(ctx, `SELECT to_char(dtstart_local, 'YYYY-MM-DD"T"HH24:MI:SS') FROM app_workspace_calendar.calendar_events WHERE id=$1::uuid`, ev1.ID).Scan(&dbDTStartLocal); err != nil {
		t.Fatalf("query dtstart_local: %v", err)
	}
	if dbDTStartLocal != "2026-12-26T09:00:00" {
		t.Fatalf("expected dtstart_local in Asia/Shanghai (2026-12-26T09:00:00), got %q", dbDTStartLocal)
	}

	// Create secret event in private calendar for SearchEvents ACL check.
	if _, err := store.CreateEvent(ctx, Event{
		CalendarID: privCal.ID,
		Title:      "PG17 Confidential Architecture Salary",
		StartUTC:   t0.Add(2 * time.Hour),
		EndUTC:     t0.Add(3 * time.Hour),
		CreatedBy:  ownerID,
	}); err != nil {
		t.Fatalf("CreateEvent private: %v", err)
	}

	// SearchEvents enforces private owner & OrgID isolation in SQL!
	ownerHits, err := store.SearchEvents(ctx, SearchFilter{OrgID: orgID, Query: "Architecture", SpaceSlugs: []string{spaceSlug}, FilterPrivate: true, ViewerUserID: ownerID, Limit: 10})
	if err != nil || len(ownerHits) != 2 {
		t.Fatalf("owner should see 2 Architecture hits, err=%v len=%d", err, len(ownerHits))
	}
	otherHits, err := store.SearchEvents(ctx, SearchFilter{OrgID: orgID, Query: "Architecture", SpaceSlugs: []string{spaceSlug}, FilterPrivate: true, ViewerUserID: otherUserID, Limit: 10})
	if err != nil || len(otherHits) != 1 || otherHits[0].ID != ev1.ID {
		t.Fatalf("non-owner must NOT see private event in SearchEvents, err=%v hits=%+v", err, otherHits)
	}
	crossOrgHits, err := store.SearchEvents(suitekit.WithTenantContext(ctx, otherOrgID, ""), SearchFilter{OrgID: otherOrgID, Query: "Architecture", Limit: 10})
	if err != nil || len(crossOrgHits) != 0 {
		t.Fatalf("cross-org SearchEvents must return 0 hits, err=%v hits=%+v", err, crossOrgHits)
	}
	// Blank OrgID with FilterPrivate=true MUST fail closed in PGStore SQL.
	blankOrgCals, err := store.ListCalendars(ctx, CalendarFilter{OrgID: "", FilterPrivate: true, ViewerUserID: ownerID})
	if err != nil || len(blankOrgCals) != 0 {
		t.Fatalf("blank OrgID PG ListCalendars must fail closed, err=%v len=%d", err, len(blankOrgCals))
	}
	blankOrgHits, err := store.SearchEvents(ctx, SearchFilter{OrgID: "", Query: "Architecture", FilterPrivate: true, ViewerUserID: ownerID, Limit: 10})
	if err != nil || len(blankOrgHits) != 0 {
		t.Fatalf("blank OrgID PG SearchEvents must fail closed, err=%v len=%d", err, len(blankOrgHits))
	}
	// Literal '%' in query must be escaped and NOT act as wildcard matching all events.
	pctHits, err := store.SearchEvents(ctx, SearchFilter{OrgID: orgID, Query: "%", SpaceSlugs: []string{spaceSlug}, FilterPrivate: true, ViewerUserID: ownerID, Limit: 10})
	if err != nil || len(pctHits) != 0 {
		t.Fatalf("escaped ILIKE '%%' must return 0 hits when no event contains '%%', err=%v hits=%+v", err, pctHits)
	}
	// Empty CalendarIDs in PGStore.FreeBusy MUST return empty (zero cross-calendar leak).
	fbEmpty, err := store.FreeBusy(ctx, FreeBusyQuery{OrgID: orgID, CalendarIDs: []string{}, Start: t0.Add(-time.Hour), End: t0.Add(4 * time.Hour), Timezone: "UTC"})
	if err != nil || len(fbEmpty.Calendars) != 0 || len(fbEmpty.MergedBusy) != 0 {
		t.Fatalf("PGStore.FreeBusy with empty CalendarIDs must return empty, err=%v fb=%+v", err, fbEmpty)
	}

	// Recurring event + single occurrence override + single delete + this_and_following split in PG17.
	recEv, err := store.CreateEvent(ctx, Event{
		CalendarID: cal.ID,
		Title:      "Daily Standup",
		StartUTC:   t0.Add(24 * time.Hour),
		EndUTC:     t0.Add(24*time.Hour + 30*time.Minute),
		StartTZ:    "Asia/Shanghai",
		RRule:      "FREQ=DAILY;COUNT=5",
		CreatedBy:  ownerID,
	})
	if err != nil {
		t.Fatalf("CreateEvent recurring: %v", err)
	}
	var matCount int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM app_workspace_calendar.event_occurrences WHERE master_event_id=$1::uuid`, recEv.ID).Scan(&matCount); err != nil || matCount != 5 {
		t.Fatalf("expected 5 materialized recurring occurrences in PG, err=%v count=%d", err, matCount)
	}

	// Single occurrence override on day 2 (2026-12-28T09:00:00).
	ovTitle := "Daily Standup (Demo Day)"
	ovEv, err := store.UpdateEvent(ctx, recEv.ID, EventUpdatePatch{
		Scope:        ScopeSingle,
		RecurrenceID: "2026-12-28T09:00:00",
		Title:        &ovTitle,
	})
	if err != nil || ovEv.MasterEventID != recEv.ID {
		t.Fatalf("single occurrence override failed: err=%v ov=%+v", err, ovEv)
	}
	// Single occurrence delete on day 3 (2026-12-29T09:00:00).
	if err := store.DeleteEvent(ctx, recEv.ID, ScopeSingle, "2026-12-29T09:00:00"); err != nil {
		t.Fatalf("single occurrence delete failed: %v", err)
	}
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM app_workspace_calendar.event_occurrences WHERE master_event_id=$1::uuid`, recEv.ID).Scan(&matCount); err != nil || matCount != 4 {
		t.Fatalf("expected 4 materialized occurrences after deleting 1 slot, err=%v count=%d", err, matCount)
	}

	// UpdateEvent updates conference_url, dtstart_local in start_tz, occurrences, and outbox.
	newTitle := "PG17 Architecture Review v2"
	newConf := "https://meet.example.com/pg17-v2"
	newStatus := StatusTentative
	newStart := t0.Add(30 * time.Minute)
	newEnd := t0.Add(90 * time.Minute)
	updated, err := store.UpdateEvent(ctx, ev1.ID, EventUpdatePatch{
		Title:         &newTitle,
		ConferenceURL: &newConf,
		StartUTC:      &newStart,
		EndUTC:        &newEnd,
		Status:        &newStatus,
	})
	if err != nil {
		t.Fatalf("UpdateEvent: %v", err)
	}
	if updated.Sequence != 1 || updated.DTStartLocal != "2026-12-26T09:30:00" || updated.ConferenceURL != newConf {
		t.Fatalf("UpdateEvent returned unexpected state: %+v", updated)
	}

	// Reminder dispatch idempotency in PG17.
	remNow := newStart.Add(-10 * time.Minute)
	rem1, err := store.ClaimDueReminders(ctx, remNow, 20)
	if err != nil || len(rem1) == 0 {
		t.Fatalf("expected due reminder claimed in PG, err=%v rem=%+v", err, rem1)
	}
	rem2, err := store.ClaimDueReminders(ctx, remNow, 20)
	if err != nil || len(rem2) != 0 {
		t.Fatalf("expected 0 duplicate reminders on second claim, err=%v rem=%+v", err, rem2)
	}

	// Sync outbox consumer lifecycle in PG17.
	batch, err := store.ClaimSyncOutboxBatch(ctx, time.Now().UTC().Add(time.Minute), 20)
	if err != nil || len(batch) == 0 {
		t.Fatalf("expected outbox batch claimed in PG, err=%v len=%d", err, len(batch))
	}
	for _, entry := range batch {
		if err := store.CompleteSyncOutbox(ctx, entry.ID, nil); err != nil {
			t.Fatalf("CompleteSyncOutbox: %v", err)
		}
	}

	// Wire Plugin with PGStore and verify HTTP ICS export with sanitized header.
	plug, err := NewPlugin(Config{Store: store})
	if err != nil {
		t.Fatalf("NewPlugin(PGStore): %v", err)
	}
	principal := extsdk.Principal{UserID: ownerID, OrgID: orgID, Role: extsdk.RoleMember}
	icsRes, err := plug.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: principal,
		Method:    http.MethodGet,
		Path:      "/calendars/" + cal.ID + "/export.ics",
	})
	if err != nil || icsRes.StatusCode != http.StatusOK {
		t.Fatalf("HTTP ICS export over PGStore failed: err=%v res=%+v", err, icsRes)
	}
	icsBytes, err := suitekit.DecodeTransparentBody(icsRes)
	if err != nil || !strings.Contains(string(icsBytes), "PG17 Architecture Review v2") {
		t.Fatalf("unexpected ICS export from PGStore: err=%v body=%s", err, string(icsBytes))
	}

	// DeleteCalendar soft-deletes calendar + events + occurrences.
	if err := store.DeleteCalendar(ctx, privCal.ID); err != nil {
		t.Fatalf("DeleteCalendar: %v", err)
	}
	if _, err := store.GetCalendar(ctx, privCal.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after DeleteCalendar, got %v", err)
	}

	// DeleteBySpace with non-UUID spaceID must still succeed via spaceSlug without UUID cast error.
	removed, err := store.DeleteBySpace(ctx, "non-uuid-space-id", spaceSlug)
	if err != nil || removed < 1 {
		t.Fatalf("DeleteBySpace(non-uuid, slug) failed: removed=%d err=%v", removed, err)
	}
	if _, err := store.GetCalendar(ctx, cal.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected calendar deleted after DeleteBySpace, got %v", err)
	}
}

func TestCalendarPGStoreFailsClosedWithoutTenantContext(t *testing.T) {
	store := &PGStore{pool: suitekit.NewTenantPool(nil)}
	if _, err := store.GetCalendar(context.Background(), suitekit.NewUUID()); !errors.Is(err, suitekit.ErrMissingTenantOrgID) {
		t.Fatalf("expected ErrMissingTenantOrgID without tenant context, got %v", err)
	}
}
