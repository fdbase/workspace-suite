package calendar

import (
	"context"
	"encoding/json"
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
	if err := store.pool.QueryRow(ctx, `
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
	spaceID := suitekit.NewUUID()
	ownerID := suitekit.NewUUID()
	spaceSlug := "pg-cal-" + suitekit.NewUUID()[:8]
	t.Cleanup(func() {
		_, _ = store.DeleteBySpace(context.Background(), spaceID, spaceSlug)
	})

	// Non-UUID lookup must return ErrNotFound rather than PG cast error.
	if _, err := store.GetCalendar(ctx, "not-a-uuid"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for non-UUID calendar id, got %v", err)
	}
	if _, err := store.GetEvent(ctx, "not-a-uuid"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for non-UUID event id, got %v", err)
	}

	// Create & read calendar.
	cal, err := store.CreateCalendar(ctx, Calendar{
		OrgID:       orgID,
		SpaceID:     spaceID,
		SpaceSlug:   spaceSlug,
		OwnerID:     ownerID,
		Name:        "PG Engineering Calendar",
		Description: "Real PG17 integration calendar",
		Timezone:    "Asia/Shanghai",
	})
	if err != nil {
		t.Fatalf("CreateCalendar: %v", err)
	}
	gotCal, err := store.GetCalendar(ctx, cal.ID)
	if err != nil || gotCal.Name != cal.Name || gotCal.OwnerID != ownerID {
		t.Fatalf("GetCalendar mismatch: err=%v cal=%+v", err, gotCal)
	}
	cals, err := store.ListCalendars(ctx, spaceSlug)
	if err != nil || len(cals) != 1 {
		t.Fatalf("ListCalendars: err=%v len=%d", err, len(cals))
	}

	// Create events, test filtering (including FromUTC/ToUTC) and nil-spaceSlugs search.
	t0 := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	ev1, err := store.CreateEvent(ctx, Event{
		CalendarID:    cal.ID,
		Title:         "PG17 Architecture Review",
		Description:   "Verify isolated app_workspace_calendar schema",
		Location:      "Room 401",
		ConferenceURL: "https://meet.example.com/pg17",
		StartUTC:      t0,
		EndUTC:        t0.Add(time.Hour),
		CreatedBy:     ownerID,
	})
	if err != nil {
		t.Fatalf("CreateEvent ev1: %v", err)
	}
	ev2, err := store.CreateEvent(ctx, Event{
		CalendarID: cal.ID,
		Title:      "Next Week Retro",
		StartUTC:   t0.Add(7 * 24 * time.Hour),
		EndUTC:     t0.Add(7*24*time.Hour + time.Hour),
		CreatedBy:  ownerID,
	})
	if err != nil {
		t.Fatalf("CreateEvent ev2: %v", err)
	}

	// ListEvents with time window must filter out ev2.
	from := t0.Add(-time.Hour)
	to := t0.Add(2 * time.Hour)
	windowEvs, err := store.ListEvents(ctx, EventFilter{
		SpaceSlug:  spaceSlug,
		CalendarID: cal.ID,
		FromUTC:    &from,
		ToUTC:      &to,
	})
	if err != nil || len(windowEvs) != 1 || windowEvs[0].ID != ev1.ID {
		t.Fatalf("ListEvents window filter failed: err=%v evs=%+v", err, windowEvs)
	}

	// SearchEvents with nil spaceSlugs MUST match (tests PG cardinality(NULL) fix).
	allHits, err := store.SearchEvents(ctx, "Architecture", nil, 10)
	if err != nil || len(allHits) == 0 {
		t.Fatalf("SearchEvents(nil spaceSlugs) failed: err=%v hits=%+v", err, allHits)
	}
	scopedHits, err := store.SearchEvents(ctx, "Architecture", []string{spaceSlug}, 10)
	if err != nil || len(scopedHits) != 1 || scopedHits[0].ID != ev1.ID {
		t.Fatalf("SearchEvents(scoped) failed: err=%v hits=%+v", err, scopedHits)
	}

	// UpdateEvent updates fields, increments sequence, updates occurrences & enqueues outbox.
	updated, err := store.UpdateEvent(ctx, Event{
		ID:            ev1.ID,
		Title:         "PG17 Architecture Review v2",
		ConferenceURL: "https://meet.example.com/pg17-v2",
		StartUTC:      t0.Add(30 * time.Minute),
		EndUTC:        t0.Add(90 * time.Minute),
		Status:        "tentative",
	})
	if err != nil {
		t.Fatalf("UpdateEvent: %v", err)
	}
	if updated.Sequence != 1 || updated.Title != "PG17 Architecture Review v2" || updated.ConferenceURL != "https://meet.example.com/pg17-v2" {
		t.Fatalf("UpdateEvent returned unexpected state: %+v", updated)
	}

	// Verify occurrences & outbox rows in PG.
	var occCount, outboxCount int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM app_workspace_calendar.event_occurrences WHERE event_id=$1::uuid AND status='tentative'`, ev1.ID).Scan(&occCount); err != nil || occCount != 1 {
		t.Fatalf("expected updated occurrence row, err=%v count=%d", err, occCount)
	}
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM app_workspace_calendar.calendar_sync_outbox WHERE event_id=$1::uuid`, ev1.ID).Scan(&outboxCount); err != nil || outboxCount < 2 {
		t.Fatalf("expected >=2 outbox rows after create+update, err=%v count=%d", err, outboxCount)
	}

	// Wire Plugin with PGStore and verify HTTP ICS export + DeleteEvent.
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
	var icsBody string
	if err := json.Unmarshal(icsRes.Body, &icsBody); err != nil || !strings.Contains(icsBody, "PG17 Architecture Review v2") {
		t.Fatalf("unexpected ICS export from PGStore: err=%v body=%s", err, icsBody)
	}

	if err := store.DeleteEvent(ctx, ev2.ID); err != nil {
		t.Fatalf("DeleteEvent ev2: %v", err)
	}
	if err := store.DeleteEvent(ctx, ev2.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound deleting already-deleted event, got %v", err)
	}

	// DeleteBySpace with non-UUID spaceID must still succeed via spaceSlug without UUID cast error.
	removed, err := store.DeleteBySpace(ctx, "non-uuid-space-id", spaceSlug)
	if err != nil || removed != 1 {
		t.Fatalf("DeleteBySpace(non-uuid, slug) failed: removed=%d err=%v", removed, err)
	}
	if _, err := store.GetCalendar(ctx, cal.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected calendar deleted after DeleteBySpace, got %v", err)
	}
}
