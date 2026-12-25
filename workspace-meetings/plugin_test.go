package meetings

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

func TestMeetingsManifestAndSchemaIsolation(t *testing.T) {
	p, err := NewPlugin(Config{TicketSecret: "unit-test-ticket-secret"})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	if p.Manifest().Storage.SchemaName != SchemaName {
		t.Fatalf("expected schema %q, got %q", SchemaName, p.Manifest().Storage.SchemaName)
	}
	for _, forbidden := range []string{"REFERENCES organizations", "REFERENCES spaces", "REFERENCES users", "voiceprint"} {
		if strings.Contains(strings.ToLower(embeddedMigrationSQL), strings.ToLower(forbidden)) && !strings.Contains(embeddedMigrationSQL, "NO cross-meeting biometric voiceprint") {
			t.Fatalf("migration contains forbidden token %q", forbidden)
		}
	}
	for _, forbiddenFK := range []string{"REFERENCES organizations", "REFERENCES spaces", "REFERENCES users", "REFERENCES public."} {
		if strings.Contains(embeddedMigrationSQL, forbiddenFK) {
			t.Fatalf("migration contains forbidden cross-public FK %q", forbiddenFK)
		}
	}
	if !strings.Contains(embeddedMigrationSQL, "'audio'") {
		t.Fatalf("0001_init.sql meeting_attachments CHECK must allow 'audio' to match UI app.js")
	}
}

func TestMeetingsAudioAttachmentKindAlignment(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{TicketSecret: "unit-test-ticket-secret"})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	principal := extsdk.Principal{UserID: suitekit.NewUUID(), OrgID: suitekit.NewUUID(), Role: extsdk.RoleMember}
	mt, err := p.Store().CreateMeeting(ctx, Meeting{
		OrgID:     principal.OrgID,
		SpaceID:   suitekit.NewUUID(),
		SpaceSlug: "product",
		Title:     "Audio Upload Sync",
	})
	if err != nil {
		t.Fatalf("CreateMeeting: %v", err)
	}

	// Matches workspace-meetings/ui/app.js:304 payload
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

	// Unsupported attachment kind must return 400 instead of leaking PG 23514.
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

	// Legacy adopted table CHECK constraint fallback: audio degrades cleanly to document.
	if got, err := normalizeAttachmentKind("audio", false); err != nil || got != "document" {
		t.Fatalf("expected adopted fallback audio->document, got %q err=%v", got, err)
	}
	if got, err := normalizeAttachmentKind("audio", true); err != nil || got != "audio" {
		t.Fatalf("expected fresh audio->audio, got %q err=%v", got, err)
	}
}

func TestMeetingsScopedTicketAudioContractAndNotes(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	curNow := now
	var mu sync.Mutex

	p, err := NewPlugin(Config{
		VFSBaseURL:   "http://fdbase:8080",
		TicketSecret: "super-strong-hmac-key-2026",
		TicketTTL:    5 * time.Minute,
		Now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return curNow
		},
	})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	principal := extsdk.Principal{UserID: "u-alice", OrgID: "org-1", Role: extsdk.RoleMember}
	createArgs, _ := json.Marshal(map[string]any{
		"space_slug": "product",
		"space_id":   "sp-prod",
		"title":      "Q1 Roadmap Sync",
	})
	res, err := p.ExecuteTool(ctx, extsdk.ToolInvocation{
		ToolName:  ToolCreateMeeting,
		Arguments: createArgs,
		Principal: principal,
		SpaceSlug: "product",
	})
	if err != nil || res.IsError {
		t.Fatalf("create meeting failed: err=%v res=%+v", err, res)
	}
	var mt Meeting
	if err := json.Unmarshal(res.Data, &mt); err != nil {
		t.Fatalf("unmarshal meeting: %v", err)
	}

	// Issue DECISIONS #26 scoped-ticket / vfs-stream audio upload ticket via HTTP
	ticketBody, _ := json.Marshal(map[string]string{"operation": AudioOpUpload, "mime_type": "audio/webm"})
	httpRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: principal,
		Method:    http.MethodPost,
		Path:      "/meetings/" + mt.ID + "/audio/ticket",
		Body:      ticketBody,
	})
	if err != nil || httpRes.StatusCode != http.StatusOK {
		t.Fatalf("issue audio ticket HTTP failed: err=%v res=%+v", err, httpRes)
	}
	var issued IssuedAudioTicket
	if err := json.Unmarshal(httpRes.Body, &issued); err != nil {
		t.Fatalf("unmarshal issued ticket: %v", err)
	}
	if issued.Contract != "scoped-ticket/vfs-stream/v1" {
		t.Fatalf("unexpected contract %q", issued.Contract)
	}
	if !strings.Contains(issued.Attachment.StreamURL, "/api/v1/spaces/product/vfs/stream/meetings/"+mt.ID) {
		t.Fatalf("unexpected vfs stream url %q", issued.Attachment.StreamURL)
	}

	// Verify valid ticket
	claims, err := p.VerifyAudioTicket(issued.Ticket, mt.ID, "product", AudioOpUpload)
	if err != nil {
		t.Fatalf("VerifyAudioTicket failed: %v", err)
	}
	if claims.ActorID != "u-alice" || claims.MeetingID != mt.ID {
		t.Fatalf("unexpected claims: %+v", claims)
	}

	// Tampered / wrong-scope tickets must be rejected
	if _, err := p.VerifyAudioTicket(issued.Ticket+"x", mt.ID, "product", AudioOpUpload); !errors.Is(err, ErrTicketInvalid) {
		t.Fatalf("expected ErrTicketInvalid on tampered ticket, got %v", err)
	}
	if _, err := p.VerifyAudioTicket(issued.Ticket, mt.ID, "finance", AudioOpUpload); !errors.Is(err, ErrTicketInvalid) {
		t.Fatalf("expected ErrTicketInvalid on cross-space mismatch, got %v", err)
	}
	if _, err := p.VerifyAudioTicket(issued.Ticket, mt.ID, "product", AudioOpDownload); !errors.Is(err, ErrTicketInvalid) {
		t.Fatalf("expected ErrTicketInvalid on wrong operation, got %v", err)
	}

	// Expired ticket must be rejected
	mu.Lock()
	curNow = now.Add(6 * time.Minute)
	mu.Unlock()
	if _, err := p.VerifyAudioTicket(issued.Ticket, mt.ID, "product", AudioOpUpload); !errors.Is(err, ErrTicketExpired) {
		t.Fatalf("expected ErrTicketExpired, got %v", err)
	}

	// Update notes & action items
	notesArgs, _ := json.Marshal(map[string]any{
		"id":          mt.ID,
		"enhanced_md": "## Key Decisions\nShip Workspace Suite sidecars.",
	})
	if r, err := p.ExecuteTool(ctx, extsdk.ToolInvocation{ToolName: ToolUpdateNotes, Arguments: notesArgs, Principal: principal}); err != nil || r.IsError {
		t.Fatalf("update notes failed: err=%v res=%+v", err, r)
	}
	actionArgs, _ := json.Marshal(map[string]any{
		"id": mt.ID,
		"action_items": []ActionItem{
			{Title: "Run fdbase-conformance", Owner: "u-alice", Done: false},
		},
	})
	if r, err := p.ExecuteTool(ctx, extsdk.ToolInvocation{ToolName: ToolUpsertActionItems, Arguments: actionArgs, Principal: principal}); err != nil || r.IsError {
		t.Fatalf("upsert action items failed: err=%v res=%+v", err, r)
	}

	// Resolve fdb://<space>/workspace-meetings/meeting/<id>
	uri := MeetingURI("product", mt.ID)
	resolved, err := p.ResolveResource(ctx, principal, uri)
	if err != nil {
		t.Fatalf("ResolveResource(%q): %v", uri, err)
	}
	if resolved.Kind != "meeting" || resolved.Metadata["action_count"] != 1 {
		t.Fatalf("unexpected resolved meeting: %+v", resolved)
	}

	// Search & Space Deleted cleanup
	sr, err := p.Search(ctx, principal, extsdk.SearchQuery{Query: "Workspace Suite", SpaceSlugs: []string{"product"}})
	if err != nil || len(sr.Hits) != 1 {
		t.Fatalf("expected 1 search hit, got err=%v res=%+v", err, sr)
	}
	evtRaw, _ := json.Marshal(map[string]string{"space_id": "sp-prod", "space_slug": "product"})
	if err := p.HandleEvent(ctx, &extsdk.DomainEvent{Type: extsdk.EventSpaceDeleted, Data: evtRaw}); err != nil {
		t.Fatalf("HandleEvent space.deleted: %v", err)
	}
	if _, err := p.Store().GetMeeting(ctx, mt.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected meeting purged after space.deleted, got %v", err)
	}
}

func TestMeetingsRejectsCloudMetadataVFSURL(t *testing.T) {
	if _, err := NewPlugin(Config{VFSBaseURL: "http://169.254.169.254"}); err == nil {
		t.Fatalf("expected metadata vfs_base_url to be rejected")
	}
}

func TestMeetingsStaticUICSPAndAPIProxyContract(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{TicketSecret: "unit-test-secret"})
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
	for _, want := range []string{`href="./tone.css"`, `src="./suite-bridge.js"`, `src="./app.js"`, `audio-player`, `action-list`} {
		if !strings.Contains(html, want) {
			t.Fatalf("meetings HTML missing %q", want)
		}
	}
	for _, forbidden := range []string{"https://", "http://", "onclick="} {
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
	for _, want := range []string{`createClient("workspace-meetings")`, `/action-items`, `/audio/ticket`, `/attachments`} {
		if !strings.Contains(js, want) {
			t.Fatalf("meetings app.js missing %q", want)
		}
	}
	if strings.Contains(js, "fetch(") {
		t.Fatalf("meetings app.js must use MessageChannel api_proxy instead of direct fetch()")
	}
}
