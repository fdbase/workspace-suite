package meetings

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

func strPtr(s string) *string { return &s }
func boolPtr(b bool) *bool    { return &b }

func TestMeetingsManifestAndSchemaIsolation(t *testing.T) {
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	if p.Manifest().Storage.SchemaName != SchemaName {
		t.Fatalf("expected schema %q, got %q", SchemaName, p.Manifest().Storage.SchemaName)
	}
	if strings.Contains(string(embeddedManifest), "ticket_signing_secret") {
		t.Fatalf("manifest must not contain removed fabricated ticket_signing_secret")
	}
	for _, forbidden := range []string{"REFERENCES organizations", "REFERENCES spaces", "REFERENCES users", "REFERENCES public."} {
		if strings.Contains(embeddedMigrationSQL, forbidden) {
			t.Fatalf("migration contains forbidden cross-public FK %q", forbidden)
		}
	}
	if !strings.Contains(embeddedMigrationSQL, "'audio'") {
		t.Fatalf("0001_init.sql meeting_attachments CHECK must allow 'audio' to match UI app.js")
	}
	for _, sub := range p.Manifest().Events.Subscribes {
		lower := strings.ToLower(strings.TrimSpace(sub))
		if strings.Contains(lower, "*") || lower == "core" || strings.HasPrefix(lower, "core.") || lower == "approval" || strings.HasPrefix(lower, "approval.") {
			t.Fatalf("manifest events.subscribes contains host-reserved or wildcard event pattern %q (targeted approval.decided callbacks are delivered automatically via BindCordisWireApprovals)", sub)
		}
	}
}

func TestMeetingsHostScopedTicketDECISIONS26Contract(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

	var (
		mu             sync.Mutex
		gotPath        string
		gotBody        map[string]any
		gotAuthHeader  string
		gotPluginToken string
	)
	hostSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		gotPath = r.URL.Path
		gotAuthHeader = r.Header.Get("Authorization")
		gotPluginToken = r.Header.Get(wireclient.HeaderPluginToken)
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)

		mode, _ := gotBody["mode"].(string)
		relPath, _ := gotBody["rel_path"].(string)
		ticket := "fdft_v1.host_payload_" + mode + ".host_sig"
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(HostScopedFileTicketResponse{
			Ticket:           ticket,
			ExpiresAt:        now.Add(5 * time.Minute),
			Mode:             mode,
			SpaceSlug:        "product",
			RelPath:          relPath,
			PluginID:         DefaultSlug,
			SHA256:           "abc123sha",
			SizeBytes:        4096,
			MimeType:         "audio/webm",
			StreamURL:        "/api/v1/ext/vfs-stream/" + ticket,
			PreviewStreamURL: "/api/v1/spaces/product/files/preview-stream/" + ticket,
			PreviewUploadURL: "/api/v1/ext/preview-stream/" + ticket,
		})
	}))
	defer hostSrv.Close()

	p, err := NewPlugin(Config{
		VFSBaseURL: hostSrv.URL,
		Token:      "plugin-wire-token-123",
		TicketTTL:  5 * time.Minute,
		Now:        func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	member := extsdk.Principal{
		UserID:     "u-alice",
		OrgID:      "org-1",
		Role:       extsdk.RoleMember,
		SpaceSlug:  "product",
		Scopes:     []string{"space:read", "space:write"},
		SpaceRoles: map[string]string{"product": "write", "sp-prod": "write"},
	}
	viewer := extsdk.Principal{
		UserID:     "u-viewer",
		OrgID:      "org-1",
		Role:       extsdk.RoleViewer,
		SpaceSlug:  "product",
		Scopes:     []string{"space:read"},
		SpaceRoles: map[string]string{"product": "read"},
	}

	createArgs, _ := json.Marshal(map[string]any{
		"space_slug":     "product",
		"space_id":       "sp-prod",
		"title":          "Q1 Roadmap Sync",
		"audio_filename": "roadmap.webm",
	})
	res, err := p.ExecuteTool(ctx, extsdk.ToolInvocation{
		ToolName:  ToolCreateMeeting,
		Arguments: createArgs,
		Principal: member,
		SpaceSlug: "product",
	})
	if err != nil || res.IsError {
		t.Fatalf("create meeting failed: err=%v res=%+v", err, res)
	}
	var mt Meeting
	if err := json.Unmarshal(res.Data, &mt); err != nil {
		t.Fatalf("unmarshal meeting: %v", err)
	}

	// 1. Issue upload ticket via HTTP -> delegates to host POST /api/v1/spaces/product/files/scoped-ticket
	ticketBody, _ := json.Marshal(map[string]string{
		"operation": AudioOpUpload,
		"rel_path":  "meetings/" + mt.ID + "/roadmap.webm",
		"mime_type": "audio/webm",
	})
	httpRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: member,
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt.ID + "/audio/ticket",
		Headers:   map[string]string{"Authorization": "Bearer user-jwt-xyz"},
		Body:      ticketBody,
	})
	if err != nil || httpRes.StatusCode != http.StatusOK {
		t.Fatalf("issue audio ticket HTTP failed: err=%v res=%+v", err, httpRes)
	}
	var issued IssuedAudioTicket
	if err := json.Unmarshal(httpRes.Body, &issued); err != nil {
		t.Fatalf("unmarshal issued ticket: %v", err)
	}
	if issued.Contract != ScopedTicketContract {
		t.Fatalf("unexpected contract %q", issued.Contract)
	}
	if !strings.HasPrefix(issued.StreamURL, "/api/v1/ext/vfs-stream/fdft_v1.") {
		t.Fatalf("expected DECISIONS #26 host /api/v1/ext/vfs-stream/ URL, got %q", issued.StreamURL)
	}
	if strings.Contains(issued.StreamURL, "/vfs/stream/meetings/") {
		t.Fatalf("fabricated legacy stream path must not be returned: %q", issued.StreamURL)
	}
	if issued.Attachment.StreamURL != issued.StreamURL {
		t.Fatalf("attachment.stream_url mismatch: %q vs %q", issued.Attachment.StreamURL, issued.StreamURL)
	}
	mu.Lock()
	if gotPath != "/api/v1/spaces/product/files/scoped-ticket" {
		t.Fatalf("expected host endpoint /api/v1/spaces/product/files/scoped-ticket, got %q", gotPath)
	}
	if gotBody["mode"] != "write" || gotBody["plugin_id"] != DefaultSlug {
		t.Fatalf("unexpected host ticket payload: %+v", gotBody)
	}
	if gotAuthHeader != "Bearer user-jwt-xyz" || gotPluginToken != "plugin-wire-token-123" {
		t.Fatalf("unexpected auth headers: auth=%q plugin=%q", gotAuthHeader, gotPluginToken)
	}
	mu.Unlock()

	// 2. Viewer is forbidden from issuing audio_upload (write) ticket, but allowed audio_download (read) ticket.
	denyRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: viewer,
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt.ID + "/audio/ticket",
		Body:      ticketBody,
	})
	if err != nil || denyRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer upload ticket, got err=%v res=%+v", err, denyRes)
	}

	dlBody, _ := json.Marshal(map[string]string{"operation": AudioOpDownload})
	dlRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: viewer,
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt.ID + "/audio/ticket",
		Body:      dlBody,
	})
	if err != nil || dlRes.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for viewer download ticket, got err=%v res=%+v", err, dlRes)
	}

	// 3. Path traversal in rel_path must be rejected with 400.
	badRel, _ := json.Marshal(map[string]string{"operation": AudioOpDownload, "rel_path": "../../etc/passwd"})
	badRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: member,
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt.ID + "/audio/ticket",
		Body:      badRel,
	})
	if err != nil || badRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on path traversal rel_path, got err=%v res=%+v", err, badRes)
	}
}

func TestMeetingsNegativeIDORAndSpaceACL(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	org1ID := suitekit.NewUUID()
	org2ID := suitekit.NewUUID()
	spaceAID := suitekit.NewUUID()
	spaceBID := suitekit.NewUUID()

	aliceOrg1SpaceA := extsdk.Principal{
		UserID:     suitekit.NewUUID(),
		OrgID:      org1ID,
		Role:       extsdk.RoleMember,
		SpaceSlug:  "space-a",
		Scopes:     []string{"space:read", "space:write"},
		SpaceRoles: map[string]string{spaceAID: "write", "space-a": "write"},
	}
	bobOrg1SpaceB := extsdk.Principal{
		UserID:     suitekit.NewUUID(),
		OrgID:      org1ID,
		Role:       extsdk.RoleMember,
		SpaceSlug:  "space-b",
		Scopes:     []string{"space:read", "space:write"},
		SpaceRoles: map[string]string{spaceBID: "write", "space-b": "write"},
	}
	malloryOrg2 := extsdk.Principal{
		UserID:     suitekit.NewUUID(),
		OrgID:      org2ID,
		Role:       extsdk.RoleOwner,
		SpaceSlug:  "space-a",
		Scopes:     []string{"*"},
		SpaceRoles: map[string]string{spaceAID: "owner", "space-a": "owner"},
	}
	viewerOrg1SpaceA := extsdk.Principal{
		UserID:     suitekit.NewUUID(),
		OrgID:      org1ID,
		Role:       extsdk.RoleViewer,
		SpaceSlug:  "space-a",
		Scopes:     []string{"space:read"},
		SpaceRoles: map[string]string{spaceAID: "read", "space-a": "read"},
	}
	publicChanPrincipal := extsdk.DerivePublicChannelPrincipal(aliceOrg1SpaceA, spaceAID, nil)

	// Seed meeting and rule in org1 / space-a as Alice.
	mtBody, _ := json.Marshal(map[string]any{
		"space_id":       spaceAID,
		"space_slug":     "space-a",
		"title":          "Confidential Board Review",
		"transcript_raw": "[00:00:05] Alice: Decided on Q4 budget.",
		"user_notes_md":  "Secret note",
	})
	res, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: aliceOrg1SpaceA,
		Method:    http.MethodPost,
		Path:      "/meetings",
		Body:      mtBody,
	})
	if err != nil || res.StatusCode != http.StatusCreated {
		t.Fatalf("create meeting failed: err=%v res=%+v", err, res)
	}
	var mt Meeting
	_ = json.Unmarshal(res.Body, &mt)

	ruleBody, _ := json.Marshal(map[string]any{
		"space_id":        spaceAID,
		"space_slug":      "space-a",
		"kind":            "recipe",
		"name":            "Board Extractor",
		"prompt_template": "Filter: budget",
		"enabled":         true,
	})
	rRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: aliceOrg1SpaceA,
		Method:    http.MethodPost,
		Path:      "/rules",
		Body:      ruleBody,
	})
	if err != nil || rRes.StatusCode != http.StatusCreated {
		t.Fatalf("create rule failed: err=%v res=%+v", err, rRes)
	}
	var rule MeetingRule
	_ = json.Unmarshal(rRes.Body, &rule)
	if rule.OrgID != org1ID || rule.SpaceID != spaceAID {
		t.Fatalf("rule must bind authenticated org/space, got org=%q space=%q", rule.OrgID, rule.SpaceID)
	}

	// 1. Unauthenticated requests must be rejected with 401 across HTTP, Tools, Search, ResolveResource.
	unauthRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Method: http.MethodGet, Path: "/meetings/" + mt.ID})
	if unauthRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated GET meeting, got %d", unauthRes.StatusCode)
	}
	if _, err := p.Search(ctx, extsdk.Principal{}, extsdk.SearchQuery{Query: "Board"}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized on Search, got %v", err)
	}
	if _, err := p.ResolveResource(ctx, extsdk.Principal{}, MeetingURI("space-a", mt.ID)); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized on ResolveResource, got %v", err)
	}

	// 2. Cross-org IDOR (even Org2 Owner with matching space_slug) MUST get 403 on every endpoint/tool/resource.
	crossOrgChecks := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/meetings/" + mt.ID, ""},
		{http.MethodPatch, "/meetings/" + mt.ID, `{"title":"Hacked"}`},
		{http.MethodDelete, "/meetings/" + mt.ID, ""},
		{http.MethodPatch, "/meetings/" + mt.ID + "/notes", `{"user_notes_md":"pwned"}`},
		{http.MethodPost, "/meetings/" + mt.ID + "/enhance", `{}`},
		{http.MethodGet, "/meetings/" + mt.ID + "/speakers", ""},
		{http.MethodPost, "/meetings/" + mt.ID + "/speakers/rename", `{"from":"Alice","to":"Mallory"}`},
		{http.MethodGet, "/meetings/" + mt.ID + "/export", ""},
		{http.MethodGet, "/meetings/" + mt.ID + "/attachments", ""},
		{http.MethodPost, "/meetings/" + mt.ID + "/attachments", `{"filename":"x.txt","content":"hi"}`},
		{http.MethodPut, "/meetings/" + mt.ID + "/action-items", `{"action_items":[]}`},
		{http.MethodPost, "/meetings/" + mt.ID + "/audio/ticket", `{"operation":"audio_download"}`},
		{http.MethodGet, "/rules/" + rule.ID, ""},
		{http.MethodPatch, "/rules/" + rule.ID, `{"name":"Hacked"}`},
		{http.MethodDelete, "/rules/" + rule.ID, ""},
		{http.MethodPost, "/recipes/run", `{"meeting_ids":["` + mt.ID + `"]}`},
	}
	for _, tc := range crossOrgChecks {
		resp, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
			Principal: malloryOrg2,
			Method:    tc.method,
			Path:      tc.path,
			Body:      json.RawMessage(tc.body),
		})
		if err != nil || resp.StatusCode != http.StatusForbidden {
			t.Fatalf("cross-org %s %s expected 403, got err=%v status=%d body=%s", tc.method, tc.path, err, resp.StatusCode, string(resp.Body))
		}
	}

	// Cross-org ListMeetings, ListRules, Search, ResolveResource must leak 0 items.
	listRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: malloryOrg2, Method: http.MethodGet, Path: "/meetings"})
	var listPayload struct {
		Meetings []Meeting `json:"meetings"`
	}
	_ = json.Unmarshal(listRes.Body, &listPayload)
	if len(listPayload.Meetings) != 0 {
		t.Fatalf("cross-org list leaked %d meetings", len(listPayload.Meetings))
	}
	sr, err := p.Search(ctx, malloryOrg2, extsdk.SearchQuery{Query: "Board"})
	if err != nil || len(sr.Hits) != 0 {
		t.Fatalf("cross-org search leaked hits: err=%v hits=%d", err, len(sr.Hits))
	}
	if _, err := p.ResolveResource(ctx, malloryOrg2, MeetingURI("space-a", mt.ID)); !errors.Is(err, ErrForbidden) {
		t.Fatalf("cross-org ResolveResource expected ErrForbidden, got %v", err)
	}

	// Cross-org spoofing in POST /meetings and POST /rules must return 403.
	spoofBody, _ := json.Marshal(map[string]any{"org_id": org1ID, "space_id": spaceAID, "space_slug": "space-a", "title": "Spoof", "name": "Spoof"})
	if r, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: malloryOrg2, Method: http.MethodPost, Path: "/meetings", Body: spoofBody}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on org_id spoof in POST /meetings, got %d", r.StatusCode)
	}
	if r, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: malloryOrg2, Method: http.MethodPost, Path: "/rules", Body: spoofBody}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on org_id spoof in POST /rules, got %d", r.StatusCode)
	}

	// 3. Cross-space IDOR within same org (Bob in space-b accessing Alice's space-a meeting).
	if r, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: bobOrg1SpaceB, Method: http.MethodGet, Path: "/meetings/" + mt.ID}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-space GET meeting, got %d", r.StatusCode)
	}
	if r, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: bobOrg1SpaceB, Method: http.MethodGet, Path: "/meetings", Query: "space_slug=space-a"}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-space list meetings, got %d", r.StatusCode)
	}
	if srBob, err := p.Search(ctx, bobOrg1SpaceB, extsdk.SearchQuery{Query: "Board"}); err != nil || len(srBob.Hits) != 0 {
		t.Fatalf("cross-space search leaked hits: err=%v hits=%d", err, len(srBob.Hits))
	}

	// 4. Viewer and channel_public principals can read space-a but cannot mutate anything.
	if r, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: viewerOrg1SpaceA, Method: http.MethodGet, Path: "/meetings/" + mt.ID}); r.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for space-a viewer read, got %d", r.StatusCode)
	}
	if r, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: viewerOrg1SpaceA, Method: http.MethodPatch, Path: "/meetings/" + mt.ID + "/notes", Body: json.RawMessage(`{"user_notes_md":"no"}`)}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer write, got %d", r.StatusCode)
	}
	if r, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: publicChanPrincipal, Method: http.MethodPost, Path: "/meetings", Body: mtBody}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for channel_public write, got %d", r.StatusCode)
	}
	if r, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: aliceOrg1SpaceA, Method: http.MethodPost, Path: "/maintenance/purge-raw"}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin purge-raw, got %d", r.StatusCode)
	}
}

func TestMeetingsUpdateNotesPointerFieldClearing(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	member := extsdk.Principal{
		UserID:     suitekit.NewUUID(),
		OrgID:      suitekit.NewUUID(),
		Role:       extsdk.RoleMember,
		SpaceSlug:  "eng",
		SpaceRoles: map[string]string{"eng": "write"},
	}

	mt, err := p.Store().CreateMeeting(ctx, Meeting{
		OrgID:        member.OrgID,
		SpaceID:      suitekit.NewUUID(),
		SpaceSlug:    "eng",
		Title:        "Notes Clearing Test",
		TranscriptMD: "[00:00:01] Alice: Initial transcript.",
		UserNotesMD:  "Initial user notes",
		EnhancedMD:   "Initial enhanced summary",
	})
	if err != nil {
		t.Fatalf("CreateMeeting: %v", err)
	}

	// Patch only enhanced_md -> user_notes_md and transcript_md remain untouched.
	res1, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: member,
		Method:    http.MethodPatch,
		Path:      "/meetings/" + mt.ID + "/notes",
		Body:      json.RawMessage(`{"enhanced_md":"Updated summary"}`),
	})
	if err != nil || res1.StatusCode != http.StatusOK {
		t.Fatalf("PATCH notes (partial) failed: err=%v res=%+v", err, res1)
	}
	var after1 Meeting
	_ = json.Unmarshal(res1.Body, &after1)
	if after1.EnhancedMD != "Updated summary" || after1.UserNotesMD != "Initial user notes" || after1.TranscriptMD == "" {
		t.Fatalf("partial patch unexpectedly altered omitted fields: %+v", after1)
	}

	// Explicitly clear user_notes_md and transcript_md to "".
	res2, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: member,
		Method:    http.MethodPatch,
		Path:      "/meetings/" + mt.ID + "/notes",
		Body:      json.RawMessage(`{"user_notes_md":"","transcript_md":""}`),
	})
	if err != nil || res2.StatusCode != http.StatusOK {
		t.Fatalf("PATCH notes (clear) failed: err=%v res=%+v", err, res2)
	}
	var after2 Meeting
	_ = json.Unmarshal(res2.Body, &after2)
	if after2.UserNotesMD != "" || after2.TranscriptMD != "" || len(after2.Segments) != 0 {
		t.Fatalf("expected user_notes_md and transcript_md cleared, got notes=%q transcript=%q segs=%d", after2.UserNotesMD, after2.TranscriptMD, len(after2.Segments))
	}
	if after2.EnhancedMD != "Updated summary" {
		t.Fatalf("omitted enhanced_md should be preserved, got %q", after2.EnhancedMD)
	}
}

func TestMeetingsAudioAttachmentKindAlignment(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	principal := extsdk.Principal{UserID: suitekit.NewUUID(), OrgID: suitekit.NewUUID(), Role: extsdk.RoleMember, SpaceSlug: "product"}
	mt, err := p.Store().CreateMeeting(ctx, Meeting{
		OrgID:     principal.OrgID,
		SpaceID:   suitekit.NewUUID(),
		SpaceSlug: "product",
		Title:     "Audio Upload Sync",
	})
	if err != nil {
		t.Fatalf("CreateMeeting: %v", err)
	}

	body, _ := json.Marshal(map[string]any{
		"filename":   "standup.mp3",
		"mime_type":  "audio/mpeg",
		"size_bytes": 4096,
		"kind":       "audio",
	})
	res, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: principal,
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt.ID + "/attachments",
		Body:      body,
	})
	if err != nil || res.StatusCode != http.StatusCreated {
		t.Fatalf("POST attachment kind=audio failed: err=%v res=%+v", err, res)
	}
	var created MeetingAttachment
	if err := json.Unmarshal(res.Body, &created); err != nil {
		t.Fatalf("unmarshal attachment: %v", err)
	}
	if created.Kind != "audio" {
		t.Fatalf("expected kind=audio, got %q", created.Kind)
	}

	badBody, _ := json.Marshal(map[string]any{
		"filename": "payload.exe",
		"kind":     "executable",
	})
	badRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: principal,
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt.ID + "/attachments",
		Body:      badBody,
	})
	if err != nil || badRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid attachment kind, got err=%v res=%+v", err, badRes)
	}

	if got, err := normalizeAttachmentKind("audio", false); err != nil || got != "document" {
		t.Fatalf("expected adopted fallback audio->document, got %q err=%v", got, err)
	}
	if got, err := normalizeAttachmentKind("audio", true); err != nil || got != "audio" {
		t.Fatalf("expected fresh audio->audio, got %q err=%v", got, err)
	}
}

func TestMeetingsRejectsCloudMetadataURLs(t *testing.T) {
	if _, err := NewPlugin(Config{VFSBaseURL: "http://169.254.169.254"}); err == nil {
		t.Fatalf("expected metadata vfs_base_url to be rejected")
	}
	if _, err := NewPlugin(Config{ASRBaseURL: "http://169.254.169.254"}); err == nil {
		t.Fatalf("expected metadata asr_base_url to be rejected")
	}
	if _, err := NewPlugin(Config{LLMBaseURL: "http://metadata.google.internal"}); err == nil {
		t.Fatalf("expected metadata llm_base_url to be rejected")
	}
}

func TestMeetingsStaticUICSPAndAPIProxyContract(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	htmlRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method: http.MethodGet,
		Path:   "/apps/workspace-meetings/index.html",
	})
	if err != nil || htmlRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /apps/workspace-meetings/index.html failed: err=%v res=%+v", err, htmlRes)
	}
	if htmlRes.Headers["Content-Security-Policy"] != suitekit.StaticAssetCSP {
		t.Fatalf("unexpected CSP: %q", htmlRes.Headers["Content-Security-Policy"])
	}
	htmlBytes, err := suitekit.DecodeTransparentBody(htmlRes)
	if err != nil {
		t.Fatalf("decode HTML: %v", err)
	}
	html := string(htmlBytes)
	for _, want := range []string{
		`href="./tone.css"`, `src="./suite-bridge.js"`, `src="./app.js"`,
		`audio-player`, `action-list`, `btn-enhance`, `btn-export-srt`, `rename-speaker-form`, `attachment-file`, `btn-transcribe`,
		`tab-voiceprints`, `tab-capture`, `tab-honest`, `voiceprint-form`, `glossary-form`, `capture-session-form`, `promote-form`, `honest-search-form`, `proposal-form`, `tencent_meeting`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("meetings HTML missing %q", want)
		}
	}
	for _, forbidden := range []string{"https://", "http://", "onclick=", "onerror="} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("meetings HTML violates zero-CDN / CSP rule (%q)", forbidden)
		}
	}

	jsRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method: http.MethodGet,
		Path:   "/apps/workspace-meetings/app.js",
	})
	if err != nil || jsRes.StatusCode != http.StatusOK {
		t.Fatalf("GET app.js failed: err=%v res=%+v", err, jsRes)
	}
	jsBytes, _ := suitekit.DecodeTransparentBody(jsRes)
	js := string(jsBytes)
	for _, want := range []string{
		`createClient("workspace-meetings")`, `/action-items`, `/audio/ticket`, `/attachments`,
		`/enhance`, `/speakers/rename`, `/segments/`, `/export`, `/transcribe`, `/recipes/run`,
		`/voiceprints/policy`, `/voiceprints`, `/glossary`, `/glossary/evolve/apply`, `/evolve-diff`,
		`/speakers/claim`, `/capture-sessions`, `/promote`, `/search/honest`, `/action-proposals`,
	} {
		if !strings.Contains(js, want) {
			t.Fatalf("meetings app.js missing %q", want)
		}
	}
	for _, forbidden := range []string{"fetch(", "innerHTML", "outerHTML", "eval("} {
		if strings.Contains(js, forbidden) {
			t.Fatalf("meetings app.js must not use %q (strict sandbox & XSS rule)", forbidden)
		}
	}
}

func TestMeetingsVerifyBlockerRegressions(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{VFSBaseURL: "http://fdbase.local:8080", Token: "plug-tok"})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	org1 := suitekit.NewUUID()
	org2 := suitekit.NewUUID()
	spaceA := suitekit.NewUUID()
	spaceB := suitekit.NewUUID()

	aliceA := extsdk.Principal{
		UserID:     suitekit.NewUUID(),
		OrgID:      org1,
		Role:       extsdk.RoleMember,
		SpaceSlug:  "space-a",
		SpaceRoles: map[string]string{spaceA: "member", "space-a": "member"},
	}
	malloryOrg2 := extsdk.Principal{
		UserID:     suitekit.NewUUID(),
		OrgID:      org2,
		Role:       extsdk.RoleMember,
		SpaceSlug:  "space-a",
		SpaceRoles: map[string]string{spaceA: "member", "space-a": "member"},
	}

	// Blocker 1: Caller-supplied rule.ID cannot overwrite victim rule; MemoryStore rejects duplicate IDs with ErrConflict.
	rRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: aliceA,
		Method:    http.MethodPost,
		Path:      "/rules",
		Body:      json.RawMessage(`{"space_id":"` + spaceA + `","space_slug":"space-a","kind":"recipe","name":"Alice Rule","enabled":true}`),
	})
	if rRes.StatusCode != http.StatusCreated {
		t.Fatalf("create Alice rule failed: %d %s", rRes.StatusCode, string(rRes.Body))
	}
	var aliceRule MeetingRule
	_ = json.Unmarshal(rRes.Body, &aliceRule)

	// Mallory tries to hijack aliceRule.ID via POST /rules -> server strips ID and creates a distinct org2 rule; Alice's rule stays intact.
	mRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: malloryOrg2,
		Method:    http.MethodPost,
		Path:      "/rules",
		Body:      json.RawMessage(`{"id":"` + aliceRule.ID + `","space_id":"` + spaceA + `","space_slug":"space-a","kind":"recipe","name":"Hijacked","enabled":true}`),
	})
	if mRes.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 with server-assigned ID, got %d %s", mRes.StatusCode, string(mRes.Body))
	}
	var malloryRule MeetingRule
	_ = json.Unmarshal(mRes.Body, &malloryRule)
	if malloryRule.ID == aliceRule.ID {
		t.Fatalf("POST /rules allowed caller-supplied ID %q", aliceRule.ID)
	}
	stillAlice, err := p.Store().GetRule(ctx, aliceRule.ID)
	if err != nil || stillAlice.OrgID != org1 || stillAlice.Name != "Alice Rule" {
		t.Fatalf("victim rule was overwritten: err=%v rule=%+v", err, stillAlice)
	}
	// Direct store duplicate ID returns ErrConflict.
	if _, err := p.Store().CreateRule(ctx, MeetingRule{ID: aliceRule.ID, OrgID: org2, SpaceID: spaceA, Kind: RuleKindRecipe, Name: "Dup"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on duplicate rule ID, got %v", err)
	}
	mtA, _ := p.Store().CreateMeeting(ctx, Meeting{OrgID: org1, SpaceID: spaceA, SpaceSlug: "space-a", Title: "Space A Sync"})
	if _, err := p.Store().CreateMeeting(ctx, Meeting{ID: mtA.ID, OrgID: org2, SpaceID: spaceA, SpaceSlug: "space-a", Title: "Dup"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on duplicate meeting ID, got %v", err)
	}
	mtB, _ := p.Store().CreateMeeting(ctx, Meeting{OrgID: org1, SpaceID: spaceB, SpaceSlug: "", Title: "Legacy Adopted Space B Sync"})

	// Blocker 2a: channel_public with public_space_id and empty SpaceRoles/SpaceSlug must ONLY read public_space_id.
	pubChanA := extsdk.Principal{
		UserID: "space:" + spaceA,
		OrgID:  org1,
		Role:   extsdk.RoleChannelPublic,
		Scopes: []string{"read"},
		Attrs:  map[string]any{"visibility": "space", "public_space_id": spaceA},
	}
	if r, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: pubChanA, Method: http.MethodGet, Path: "/meetings/" + mtA.ID}); r.StatusCode != http.StatusOK {
		t.Fatalf("expected channel_public to read own public_space_id, got %d", r.StatusCode)
	}
	if r, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: pubChanA, Method: http.MethodGet, Path: "/meetings/" + mtB.ID}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected channel_public to be denied other space_id, got %d", r.StatusCode)
	}
	pubChanUnbound := extsdk.Principal{
		UserID: "space:unbound",
		OrgID:  org1,
		Role:   extsdk.RoleChannelPublic,
		Scopes: []string{"read"},
	}
	if r, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: pubChanUnbound, Method: http.MethodGet, Path: "/meetings/" + mtA.ID}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected unbound channel_public to fail closed (403), got %d", r.StatusCode)
	}

	// Blocker 2b: space_id/space_slug mismatch injection & untrusted X-FDBase-Space-ID header.
	slugOnlyA := extsdk.Principal{
		UserID:     suitekit.NewUUID(),
		OrgID:      org1,
		Role:       extsdk.RoleMember,
		SpaceSlug:  "space-a",
		SpaceRoles: map[string]string{"space-a": "member"},
	}
	if r, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: slugOnlyA,
		Method:    http.MethodPost,
		Path:      "/meetings",
		Body:      json.RawMessage(`{"space_slug":"space-a","space_id":"` + spaceB + `","title":"Injected Victim SpaceID"}`),
	}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 when slug-only principal injects victim space_id, got %d %s", r.StatusCode, string(r.Body))
	}
	// Untrusted X-FDBase-Space-ID header must be ignored, not used to bind space_id to victim spaceB.
	hdrRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: slugOnlyA,
		Method:    http.MethodPost,
		Path:      "/meetings",
		Headers:   map[string]string{"X-FDBase-Space-ID": spaceB},
		Body:      json.RawMessage(`{"space_slug":"space-a","title":"Header Spoof Attempt"}`),
	})
	if hdrRes.StatusCode == http.StatusCreated {
		var created Meeting
		_ = json.Unmarshal(hdrRes.Body, &created)
		if created.SpaceID == spaceB {
			t.Fatalf("untrusted X-FDBase-Space-ID header was accepted as space_id")
		}
	}
	// Mixed UUID SpaceRoles + mismatched space_slug must fail closed.
	mixedAWriteBRead := extsdk.Principal{
		UserID:     suitekit.NewUUID(),
		OrgID:      org1,
		Role:       extsdk.RoleMember,
		SpaceSlug:  "space-a",
		SpaceRoles: map[string]string{spaceA: "member", spaceB: "viewer"},
	}
	if r, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: mixedAWriteBRead,
		Method:    http.MethodPost,
		Path:      "/meetings",
		Body:      json.RawMessage(`{"space_id":"` + spaceA + `","space_slug":"space-b","title":"Slug Mismatch"}`),
	}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on space_id/space_slug mismatch, got %d %s", r.StatusCode, string(r.Body))
	}
	// Principal Attr("space_id") protects legacy adopted rows where SpaceSlug == "".
	attrPinnedA := extsdk.Principal{
		UserID: suitekit.NewUUID(),
		OrgID:  org1,
		Role:   extsdk.RoleMember,
		Attrs:  map[string]any{"space_id": spaceA},
	}
	if r, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: attrPinnedA, Method: http.MethodGet, Path: "/meetings/" + mtB.ID}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 when Attr(space_id) mismatches legacy adopted meeting space_id, got %d", r.StatusCode)
	}
	// SpaceSlug-only non-admin (empty SpaceRoles, no Attrs) MUST NOT inject victim space_id on create
	// and MUST fail closed on legacy adopted rows lacking space_slug.
	slugOnlyNoRolesA := extsdk.Principal{
		UserID:    suitekit.NewUUID(),
		OrgID:     org1,
		Role:      extsdk.RoleMember,
		SpaceSlug: "space-a",
	}
	for _, tc := range []struct {
		path string
		body string
	}{
		{"/meetings", `{"space_id":"` + spaceB + `","title":"Injected Without Slug"}`},
		{"/meetings", `{"space_id":"` + spaceB + `","space_slug":"space-a","title":"Injected With Slug"}`},
		{"/rules", `{"space_id":"` + spaceB + `","kind":"recipe","name":"Injected Rule No Slug","enabled":true}`},
		{"/rules", `{"space_id":"` + spaceB + `","space_slug":"space-a","kind":"recipe","name":"Injected Rule With Slug","enabled":true}`},
	} {
		if r, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
			Principal: slugOnlyNoRolesA,
			Method:    http.MethodPost,
			Path:      tc.path,
			Body:      json.RawMessage(tc.body),
		}); r.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for SpaceSlug-only no-roles POST %s (%s), got %d %s", tc.path, tc.body, r.StatusCode, string(r.Body))
		}
	}
	if r, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: slugOnlyNoRolesA,
		Method:    http.MethodGet,
		Path:      "/meetings/" + mtB.ID,
	}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 when SpaceSlug-only no-roles principal reads legacy adopted meeting without space_slug, got %d %s", r.StatusCode, string(r.Body))
	}

	// Blocker 3: MemoryStore fails closed on empty orgID.
	if mts, err := p.Store().ListMeetings(ctx, ListMeetingsFilter{OrgID: ""}); err != nil || len(mts) != 0 {
		t.Fatalf("MemoryStore.ListMeetings('') must fail closed, got err=%v len=%d", err, len(mts))
	}
	if rules, err := p.Store().ListRules(ctx, "", "", ""); err != nil || len(rules) != 0 {
		t.Fatalf("MemoryStore.ListRules('') must fail closed, got err=%v len=%d", err, len(rules))
	}
	if pr, err := p.Store().PurgeExpiredRaw(ctx, "", time.Now().Add(48*time.Hour)); err != nil || pr.PurgedCount != 0 {
		t.Fatalf("MemoryStore.PurgeExpiredRaw('') must fail closed, got err=%v purged=%d", err, pr.PurgedCount)
	}

	// Blocker 4: resolveVFSStreamURL rejects traversal (., ..), userinfo, query, fragment, and percent-encoded slashes.
	tc := &HTTPScopedTicketClient{BaseURL: "http://fdbase.local:8080", Token: "tok"}
	badURLs := []string{
		"/api/v1/ext/vfs-stream/..",
		"/api/v1/ext/vfs-stream/.",
		"/api/v1/ext/vfs-stream/%2e%2e",
		"/api/v1/ext/vfs-stream/tok%2f..%2fadmin",
		"http://fdbase.local:8080/api/v1/ext/vfs-stream/..",
		"http://fdbase.local:8080/api/v1/ext/vfs-stream/fdft_v1.a.b?x=1",
		"http://fdbase.local:8080/api/v1/ext/vfs-stream/fdft_v1.a.b#frag",
		"http://user:pass@fdbase.local:8080/api/v1/ext/vfs-stream/fdft_v1.a.b",
		"http://fdbase.local:8080/api/v1/ext/vfs-stream/fdft_v1%2fsecret",
	}
	for _, raw := range badURLs {
		if _, err := tc.resolveVFSStreamURL(raw); err == nil {
			t.Fatalf("resolveVFSStreamURL(%q) should have been rejected", raw)
		}
	}
	if got, err := tc.resolveVFSStreamURL("/api/v1/ext/vfs-stream/fdft_v1.abc.def"); err != nil || got != "http://fdbase.local:8080/api/v1/ext/vfs-stream/fdft_v1.abc.def" {
		t.Fatalf("resolveVFSStreamURL valid relative failed: got=%q err=%v", got, err)
	}
	if got, err := tc.resolveVFSStreamURL("http://fdbase.local:8080/api/v1/ext/vfs-stream/fdft_v1.abc.def"); err != nil || got != "http://fdbase.local:8080/api/v1/ext/vfs-stream/fdft_v1.abc.def" {
		t.Fatalf("resolveVFSStreamURL valid absolute failed: got=%q err=%v", got, err)
	}
}
