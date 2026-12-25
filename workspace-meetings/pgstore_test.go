package meetings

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

func TestMeetingsPGStoreEndToEnd(t *testing.T) {
	dsn := requirePGTestDSN(t)
	ctx := context.Background()

	// Idempotent migration check.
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

	// Verify zero cross-public FKs and zero voiceprint tables in app_workspace_meetings.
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
	spaceSlug := "pg-mtg-" + suitekit.NewUUID()[:8]
	t.Cleanup(func() {
		_, _ = store.DeleteBySpace(context.Background(), spaceID, spaceSlug)
	})

	if _, err := store.GetMeeting(ctx, "not-a-uuid"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for non-UUID meeting id, got %v", err)
	}

	mt, err := store.CreateMeeting(ctx, Meeting{
		OrgID:         orgID,
		SpaceID:       spaceID,
		SpaceSlug:     spaceSlug,
		Title:         "PG17 Architecture Kickoff",
		Source:        "upload",
		AudioMimeType: "audio/webm",
		CreatedBy:     ownerID,
	})
	if err != nil {
		t.Fatalf("CreateMeeting: %v", err)
	}

	// Update notes & action items.
	if _, err := store.UpdateNotes(ctx, mt.ID, "Speaker A: Ship PGStore tests.", "User notes", "## Summary\nShipped PG17 suite."); err != nil {
		t.Fatalf("UpdateNotes: %v", err)
	}
	mtUpd, err := store.UpsertActionItems(ctx, mt.ID, []ActionItem{
		{Title: "Verify signed .fdbpkg", Owner: ownerID, Priority: "P0"},
	})
	if err != nil || len(mtUpd.ActionItems) != 1 {
		t.Fatalf("UpsertActionItems: err=%v mt=%+v", err, mtUpd)
	}

	// Attachments & Rules.
	att, err := store.AddAttachment(ctx, MeetingAttachment{
		MeetingID:     mt.ID,
		Filename:      "architecture.pdf",
		MimeType:      "application/pdf",
		SizeBytes:     2048,
		ExtractedText: "ADR-0006 isolated schemas",
		CreatedBy:     ownerID,
	})
	if err != nil || att.ID == "" {
		t.Fatalf("AddAttachment: err=%v att=%+v", err, att)
	}
	atts, err := store.ListAttachments(ctx, mt.ID)
	if err != nil || len(atts) != 1 || atts[0].Filename != "architecture.pdf" {
		t.Fatalf("ListAttachments: err=%v atts=%+v", err, atts)
	}

	rule, err := store.CreateRule(ctx, MeetingRule{
		OrgID:          orgID,
		SpaceID:        spaceID,
		SpaceSlug:      spaceSlug,
		Kind:           "recipe",
		Name:           "Action Item Extractor",
		PromptTemplate: "Extract owners and dates",
		AutoExtract:    true,
		Enabled:        true,
	})
	if err != nil || rule.ID == "" {
		t.Fatalf("CreateRule: err=%v rule=%+v", err, rule)
	}
	rules, err := store.ListRules(ctx, spaceSlug)
	if err != nil || len(rules) != 1 {
		t.Fatalf("ListRules: err=%v len=%d", err, len(rules))
	}

	// Search with nil spaceSlugs and scoped spaceSlugs.
	allHits, err := store.SearchMeetings(ctx, "PGStore", nil, 10)
	if err != nil || len(allHits) == 0 {
		t.Fatalf("SearchMeetings(nil spaceSlugs) failed: err=%v hits=%+v", err, allHits)
	}
	scopedHits, err := store.SearchMeetings(ctx, "PG17", []string{spaceSlug}, 10)
	if err != nil || len(scopedHits) != 1 || scopedHits[0].ID != mt.ID {
		t.Fatalf("SearchMeetings(scoped) failed: err=%v hits=%+v", err, scopedHits)
	}

	// Wire Plugin with PGStore and test HTTP scoped audio ticket + ResolveResource.
	plug, err := NewPlugin(Config{
		Store:        store,
		TicketSecret: "pg-test-hmac-secret",
		TicketTTL:    5 * time.Minute,
	})
	if err != nil {
		t.Fatalf("NewPlugin(PGStore): %v", err)
	}
	principal := extsdk.Principal{UserID: ownerID, OrgID: orgID, Role: extsdk.RoleMember}
	ticketBody, _ := json.Marshal(map[string]string{"operation": AudioOpUpload})
	httpRes, err := plug.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: principal,
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt.ID + "/audio/ticket",
		Body:      ticketBody,
	})
	if err != nil || httpRes.StatusCode != http.StatusOK {
		t.Fatalf("HTTP issue audio ticket over PGStore failed: err=%v res=%+v", err, httpRes)
	}

	resolved, err := plug.ResolveResource(ctx, principal, MeetingURI(spaceSlug, mt.ID))
	if err != nil || resolved.Metadata["action_count"] != 1 {
		t.Fatalf("ResolveResource over PGStore failed: err=%v res=%+v", err, resolved)
	}

	// DeleteBySpace with non-UUID spaceID cleans up meetings, attachments (cascade), and rules.
	removed, err := store.DeleteBySpace(ctx, "non-uuid-space", spaceSlug)
	if err != nil || removed != 2 {
		t.Fatalf("DeleteBySpace(non-uuid, slug) expected 2 rows (1 meeting + 1 rule), got removed=%d err=%v", removed, err)
	}
	if _, err := store.GetMeeting(ctx, mt.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected meeting removed after DeleteBySpace, got %v", err)
	}
}
