package meetings

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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

	// Verify zero cross-public FKs in app_workspace_meetings.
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
	spaceSlug := "pg-mtg-" + suitekit.NewUUID()[:8]
	ctx = suitekit.WithTenantContext(ctx, orgID, "")
	t.Cleanup(func() {
		_, _ = store.DeleteBySpace(suitekit.WithTenantContext(context.Background(), orgID, ""), spaceID, spaceSlug)
	})

	// PGStore MUST reject missing/invalid OrgID or SpaceID (zero random UUID fabrication).
	if _, err := store.CreateMeeting(ctx, Meeting{Title: "No Tenant"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput when OrgID/SpaceID missing on CreateMeeting, got %v", err)
	}
	if _, err := store.CreateRule(ctx, MeetingRule{Name: "No Tenant Rule", Kind: RuleKindRecipe}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput when OrgID/SpaceID missing on CreateRule, got %v", err)
	}
	if _, err := store.GetMeeting(ctx, "not-a-uuid"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for non-UUID meeting id, got %v", err)
	}

	t0 := time.Now().UTC().Add(-26 * time.Hour)
	mt, err := store.CreateMeeting(ctx, Meeting{
		OrgID:           orgID,
		SpaceID:         spaceID,
		SpaceSlug:       spaceSlug,
		Title:           "PG17 Architecture Kickoff",
		Source:          SourceUpload,
		AudioFilename:   "kickoff.wav",
		AudioMimeType:   "audio/wav",
		RetentionPolicy: RetentionBurn24h,
		CreatedBy:       ownerID,
		CreatedAt:       t0,
	})
	if err != nil {
		t.Fatalf("CreateMeeting: %v", err)
	}

	// Update notes & verify pointer-based field clearing!
	if _, err := store.UpdateNotes(ctx, mt.ID, UpdateNotesInput{
		TranscriptMD: strPtr("[00:00:05] Speaker A: Ship PGStore tests."),
		UserNotesMD:  strPtr("User notes to keep"),
		EnhancedMD:   strPtr("## Summary\nShipped PG17 suite."),
	}); err != nil {
		t.Fatalf("UpdateNotes (set): %v", err)
	}
	cleared, err := store.UpdateNotes(ctx, mt.ID, UpdateNotesInput{
		EnhancedMD: strPtr(""), // explicit clear!
	})
	if err != nil {
		t.Fatalf("UpdateNotes (clear): %v", err)
	}
	if cleared.EnhancedMD != "" || cleared.UserNotesMD != "User notes to keep" || cleared.TranscriptMD == "" {
		t.Fatalf("pointer-based UpdateNotes failed in PG17: %+v", cleared)
	}

	// Action items, attachments, and rules CRUD.
	mtUpd, err := store.UpsertActionItems(ctx, mt.ID, []ActionItem{
		{Title: "Verify signed .fdbpkg", Owner: ownerID, Priority: "high"},
	})
	if err != nil || len(mtUpd.ActionItems) != 1 {
		t.Fatalf("UpsertActionItems: err=%v mt=%+v", err, mtUpd)
	}

	att, err := store.AddAttachment(ctx, MeetingAttachment{
		MeetingID:     mt.ID,
		Filename:      "architecture.pdf",
		MimeType:      "application/pdf",
		SizeBytes:     2048,
		ExtractedText: "ADR-0006 isolated schemas",
		CreatedBy:     ownerID,
	})
	if err != nil || att.ID == "" || att.FileID != "" {
		t.Fatalf("AddAttachment(empty file_id): err=%v att=%+v", err, att)
	}
	// PGStore MUST reject non-UUID rel_path passed as file_id (HTTP 400 ErrInvalidInput).
	if _, badErr := store.AddAttachment(ctx, MeetingAttachment{
		MeetingID: mt.ID,
		Filename:  "audio.wav",
		MimeType:  "audio/wav",
		SizeBytes: 1024,
		Kind:      AttachmentKindAudio,
		FileID:    "meetings/" + mt.ID + "/audio.wav",
		CreatedBy: ownerID,
	}); !errors.Is(badErr, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for non-UUID rel_path file_id, got %v", badErr)
	}
	atts, err := store.ListAttachments(ctx, mt.ID)
	if err != nil || len(atts) != 1 || atts[0].Filename != "architecture.pdf" {
		t.Fatalf("ListAttachments: err=%v atts=%+v", err, atts)
	}

	rule, err := store.CreateRule(ctx, MeetingRule{
		OrgID:          orgID,
		SpaceID:        spaceID,
		SpaceSlug:      spaceSlug,
		Kind:           RuleKindRecipe,
		Name:           "Action Item Extractor",
		PromptTemplate: "Extract owners and dates",
		AutoExtract:    true,
		Enabled:        true,
	})
	if err != nil || rule.ID == "" {
		t.Fatalf("CreateRule: err=%v rule=%+v", err, rule)
	}
	if _, err := store.UpdateRule(ctx, rule.ID, UpdateRuleInput{Name: strPtr("Renamed Extractor")}); err != nil {
		t.Fatalf("UpdateRule: %v", err)
	}
	rules, err := store.ListRules(ctx, orgID, spaceSlug, RuleKindRecipe)
	if err != nil || len(rules) != 1 || rules[0].Name != "Renamed Extractor" {
		t.Fatalf("ListRules: err=%v rules=%+v", err, rules)
	}
	// Cross-org ListRules must return 0.
	otherRules, err := store.ListRules(suitekit.WithTenantContext(ctx, otherOrgID, ""), otherOrgID, spaceSlug, "")
	if err != nil || len(otherRules) != 0 {
		t.Fatalf("cross-org ListRules leaked rows: err=%v len=%d", err, len(otherRules))
	}

	// Search with orgID isolation & fail-closed empty orgID & escaped ILIKE wildcards.
	if emptyMts, err := store.ListMeetings(ctx, ListMeetingsFilter{OrgID: ""}); err != nil || len(emptyMts) != 0 {
		t.Fatalf("PGStore.ListMeetings('') must fail closed, got err=%v len=%d", err, len(emptyMts))
	}
	if emptyRules, err := store.ListRules(ctx, "", spaceSlug, ""); err != nil || len(emptyRules) != 0 {
		t.Fatalf("PGStore.ListRules('') must fail closed, got err=%v len=%d", err, len(emptyRules))
	}
	if emptyPurge, err := store.PurgeExpiredRaw(ctx, "", time.Now().UTC()); err != nil || emptyPurge.PurgedCount != 0 {
		t.Fatalf("PGStore.PurgeExpiredRaw('') must fail closed, got err=%v purged=%d", err, emptyPurge.PurgedCount)
	}
	if wildHits, err := store.ListMeetings(ctx, ListMeetingsFilter{OrgID: orgID, Query: "%_%"}); err != nil || len(wildHits) != 0 {
		t.Fatalf("PGStore.ListMeetings unescaped ILIKE wildcard matched unexpected rows: err=%v len=%d", err, len(wildHits))
	}
	scopedHits, err := store.SearchMeetings(ctx, orgID, "PG17", []string{spaceSlug}, 10)
	if err != nil || len(scopedHits) != 1 || scopedHits[0].ID != mt.ID {
		t.Fatalf("SearchMeetings(scoped) failed: err=%v hits=%+v", err, scopedHits)
	}
	otherHits, err := store.SearchMeetings(suitekit.WithTenantContext(ctx, otherOrgID, ""), otherOrgID, "PG17", []string{spaceSlug}, 10)
	if err != nil || len(otherHits) != 0 {
		t.Fatalf("cross-org SearchMeetings leaked hits: err=%v hits=%+v", err, otherHits)
	}

	// Wire Plugin with PGStore + mock host DECISIONS #26 server and test ticket + enhancement + IDOR + purge.
	hostSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(HostScopedFileTicketResponse{
			Ticket:    "fdft_v1.pg_ticket.sig",
			ExpiresAt: time.Now().Add(5 * time.Minute),
			Mode:      "write",
			SpaceSlug: spaceSlug,
			RelPath:   "meetings/" + mt.ID + "/kickoff.wav",
			PluginID:  DefaultSlug,
			StreamURL: "/api/v1/ext/vfs-stream/fdft_v1.pg_ticket.sig",
		})
	}))
	defer hostSrv.Close()

	plug, err := NewPlugin(Config{
		Store:      store,
		VFSBaseURL: hostSrv.URL,
		Token:      "pg-plug-token",
		TicketTTL:  5 * time.Minute,
	})
	if err != nil {
		t.Fatalf("NewPlugin(PGStore): %v", err)
	}
	principal := extsdk.Principal{
		UserID:     ownerID,
		OrgID:      orgID,
		Role:       extsdk.RoleAdmin,
		SpaceSlug:  spaceSlug,
		SpaceRoles: map[string]string{spaceID: "admin", spaceSlug: "admin"},
	}
	otherPrincipal := extsdk.Principal{
		UserID: suitekit.NewUUID(),
		OrgID:  otherOrgID,
		Role:   extsdk.RoleOwner,
	}

	// Negative cross-tenant IDOR over PGStore (fail-closed PG17 RLS hides cross-org rows as 404 or ACL returns 403).
	if deny, _ := plug.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: otherPrincipal, Method: http.MethodGet, Path: "/meetings/" + mt.ID}); deny.StatusCode != http.StatusForbidden && deny.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 403/404 cross-tenant GET over PGStore, got %d", deny.StatusCode)
	}

	// DECISIONS #26 host scoped audio ticket over PGStore.
	ticketBody, _ := json.Marshal(map[string]string{"operation": AudioOpUpload})
	httpRes, err := plug.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: principal,
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt.ID + "/audio/ticket",
		Body:      ticketBody,
	})
	if err != nil || httpRes.StatusCode != http.StatusOK || !strings.Contains(string(httpRes.Body), "/api/v1/ext/vfs-stream/") {
		t.Fatalf("HTTP issue audio ticket over PGStore failed: err=%v res=%+v", err, httpRes)
	}

	// Enhance meeting over PGStore and verify user_notes_md preserved.
	if enhRes, err := plug.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: principal, Method: http.MethodPost, Path: "/meetings/" + mt.ID + "/enhance", Body: json.RawMessage(`{"template_key":"review"}`)}); err != nil || enhRes.StatusCode != http.StatusOK {
		t.Fatalf("enhance over PGStore failed: err=%v res=%+v", err, enhRes)
	}
	resolved, err := plug.ResolveResource(ctx, principal, MeetingURI(spaceSlug, mt.ID))
	if err != nil || resolved.Metadata["template_key"] != TemplateReview {
		t.Fatalf("ResolveResource over PGStore failed: err=%v res=%+v", err, resolved)
	}

	// PurgeExpiredRaw over PGStore clears transcript & audio while keeping user_notes_md & enhanced_md.
	purgeRes, err := store.PurgeExpiredRaw(ctx, orgID, time.Now().UTC())
	if err != nil || purgeRes.PurgedCount != 1 {
		t.Fatalf("PGStore PurgeExpiredRaw failed: err=%v res=%+v", err, purgeRes)
	}
	purgedMt, err := store.GetMeeting(ctx, mt.ID)
	if err != nil || purgedMt.TranscriptMD != "" || purgedMt.RawPurgedAt == nil || purgedMt.UserNotesMD != "User notes to keep" || purgedMt.EnhancedMD == "" {
		t.Fatalf("unexpected post-purge PG meeting state: err=%v mt=%+v", err, purgedMt)
	}

	// Delete attachment & DeleteBySpace cleanup.
	if err := store.DeleteAttachment(ctx, mt.ID, att.ID); err != nil {
		t.Fatalf("DeleteAttachment: %v", err)
	}
	removed, err := store.DeleteBySpace(ctx, "non-uuid-space", spaceSlug)
	if err != nil || removed != 2 {
		t.Fatalf("DeleteBySpace(non-uuid, slug) expected 2 rows (1 meeting + 1 rule), got removed=%d err=%v", removed, err)
	}
	if _, err := store.GetMeeting(ctx, mt.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected meeting removed after DeleteBySpace, got %v", err)
	}
}

func TestMeetingsPGStoreFailsClosedWithoutTenantContext(t *testing.T) {
	store := &PGStore{pool: suitekit.NewTenantPool(nil)}
	if _, err := store.GetMeeting(context.Background(), suitekit.NewUUID()); !errors.Is(err, suitekit.ErrMissingTenantOrgID) {
		t.Fatalf("expected ErrMissingTenantOrgID without tenant context, got %v", err)
	}
}

func TestMeetingsAddAttachmentFileIDValidation(t *testing.T) {
	ctx := context.Background()
	orgID := suitekit.NewUUID()
	spaceID := suitekit.NewUUID()
	meetingID := suitekit.NewUUID()
	tenantCtx := suitekit.WithTenantContext(ctx, orgID, "")

	// PGStore.AddAttachment must reject non-UUID rel_path in file_id with ErrInvalidInput (HTTP 400).
	pgStore := &PGStore{pool: suitekit.NewTenantPool(nil), attachmentsAllowAudio: true}
	_, err := pgStore.AddAttachment(tenantCtx, MeetingAttachment{
		MeetingID: meetingID,
		OrgID:     orgID,
		SpaceID:   spaceID,
		FileID:    "meetings/" + meetingID + "/audio.wav",
		Filename:  "audio.wav",
		MimeType:  "audio/wav",
		SizeBytes: 512,
		Kind:      AttachmentKindAudio,
	})
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for non-UUID rel_path file_id, got %v", err)
	}
	if mapped := mapMeetingErr(err); mapped.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 for non-UUID file_id, got %d", mapped.StatusCode)
	}

	// HTTP POST /meetings/{id}/attachments with empty file_id must succeed cleanly (NULL in PG).
	p, err := NewPlugin(Config{Token: "test-tok"})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()
	admin := extsdk.Principal{
		UserID:     suitekit.NewUUID(),
		OrgID:      orgID,
		Role:       extsdk.RoleAdmin,
		SpaceSlug:  "eng",
		SpaceRoles: map[string]string{spaceID: "admin", "eng": "admin"},
	}
	mt, err := p.Store().CreateMeeting(ctx, Meeting{
		OrgID:     orgID,
		SpaceID:   spaceID,
		SpaceSlug: "eng",
		Title:     "Audio Attachment Contract",
	})
	if err != nil {
		t.Fatalf("CreateMeeting: %v", err)
	}
	res, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: admin,
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt.ID + "/attachments",
		Body:      json.RawMessage(`{"file_id":"","filename":"demo.wav","mime_type":"audio/wav","size_bytes":1024,"kind":"audio"}`),
	})
	if err != nil || res.StatusCode != http.StatusCreated {
		t.Fatalf("POST /attachments with empty file_id failed: err=%v status=%d body=%s", err, res.StatusCode, string(res.Body))
	}
	var created MeetingAttachment
	if err := json.Unmarshal(res.Body, &created); err != nil {
		t.Fatalf("unmarshal attachment: %v", err)
	}
	if created.FileID != "" || created.Filename != "demo.wav" || created.Kind != AttachmentKindAudio {
		t.Fatalf("unexpected created attachment: %+v", created)
	}
}
