package calendar

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

func TestCalendarManifestAndSchemaIsolation(t *testing.T) {
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin failed: %v", err)
	}
	defer p.Close()

	m := p.Manifest()
	if m.Slug != DefaultSlug || m.Storage == nil || m.Storage.SchemaName != SchemaName {
		t.Fatalf("unexpected manifest metadata: %+v", m)
	}
	if !strings.Contains(embeddedMigrationSQL, "CREATE SCHEMA IF NOT EXISTS app_workspace_calendar") {
		t.Fatalf("migration must create isolated app_workspace_calendar schema")
	}
	for _, forbidden := range []string{"REFERENCES organizations", "REFERENCES spaces", "REFERENCES users", "REFERENCES public."} {
		if strings.Contains(embeddedMigrationSQL, forbidden) {
			t.Fatalf("migration contains forbidden cross-public FK %q", forbidden)
		}
	}
}

func TestCalendarCRUDICSResolveSearchAndSpaceDeleted(t *testing.T) {
	ctx := context.Background()
	mem := NewMemoryStore()
	p, err := NewPlugin(Config{Store: mem})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	principal := extsdk.Principal{
		UserID:     "user-1",
		OrgID:      "org-1",
		Role:       extsdk.RoleMember,
		SpaceRoles: map[string]string{"eng": extsdk.RoleMember},
	}
	// Create a private local calendar so L1 agent tool create_event executes directly without HITL.
	calArgs, _ := json.Marshal(map[string]any{
		"space_slug": "eng",
		"space_id":   "sp-eng",
		"name":       "Engineering Sync",
		"timezone":   "Asia/Shanghai",
		"visibility": VisibilityPrivate,
	})
	calRes, err := p.ExecuteTool(ctx, extsdk.ToolInvocation{
		ToolName:  ToolCreateCalendar,
		Arguments: calArgs,
		Principal: principal,
		SpaceSlug: "eng",
	})
	if err != nil || calRes.IsError {
		t.Fatalf("create calendar failed: err=%v res=%+v", err, calRes)
	}
	var cal Calendar
	if err := json.Unmarshal(calRes.Data, &cal); err != nil {
		t.Fatalf("unmarshal calendar: %v", err)
	}

	start := time.Date(2026, 12, 26, 2, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	evArgs, _ := json.Marshal(map[string]any{
		"calendar_id": cal.ID,
		"title":       "Weekly Architecture Review, Q4",
		"description": "Review ADR-0006\nPlan B rollout",
		"location":    "Room 301; Floor 3",
		"start_utc":   start,
		"end_utc":     end,
	})
	evRes, err := p.ExecuteTool(ctx, extsdk.ToolInvocation{
		ToolName:  ToolCreateEvent,
		Arguments: evArgs,
		Principal: principal,
		SpaceSlug: "eng",
	})
	if err != nil || evRes.IsError {
		t.Fatalf("create event failed: err=%v res=%+v", err, evRes)
	}
	var ev Event
	if err := json.Unmarshal(evRes.Data, &ev); err != nil {
		t.Fatalf("unmarshal event: %v", err)
	}
	if stored, err := mem.GetEvent(ctx, ev.ID); err != nil || stored.LinkedURIs == nil {
		t.Fatalf("expected stored event to normalize LinkedURIs to non-nil empty slice for PG NOT NULL safety, err=%v stored=%+v", err, stored)
	}
	if ev.DTStartLocal != "2026-12-26T10:00:00" {
		t.Fatalf("expected Asia/Shanghai local wall-clock 2026-12-26T10:00:00, got %q", ev.DTStartLocal)
	}
	if mem.OutboxLen() != 1 {
		t.Fatalf("expected 1 outbox entry, got %d", mem.OutboxLen())
	}

	// Resolve fdb://<space>/workspace-calendar/event/<id>
	uri := EventURI("eng", ev.ID)
	resolved, err := p.ResolveResource(ctx, principal, uri)
	if err != nil {
		t.Fatalf("ResolveResource(%q) failed: %v", uri, err)
	}
	if resolved.Title != ev.Title || resolved.Provider != DefaultSlug || resolved.Kind != "event" {
		t.Fatalf("unexpected resolved resource: %+v", resolved)
	}

	// Search
	sr, err := p.Search(ctx, principal, extsdk.SearchQuery{Query: "Architecture", SpaceSlugs: []string{"eng"}})
	if err != nil || len(sr.Hits) != 1 || sr.Hits[0].URI != uri {
		t.Fatalf("unexpected search response: err=%v res=%+v", err, sr)
	}

	// ICS Export over HTTP (verify transparent text encoding + sanitized Content-Disposition + wire body_text rewrite)
	httpRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: principal,
		Method:    http.MethodGet,
		Path:      "/calendars/" + cal.ID + "/export.ics",
	})
	if err != nil || httpRes.StatusCode != http.StatusOK {
		t.Fatalf("HTTP ICS export failed: err=%v res=%+v", err, httpRes)
	}
	if got := httpRes.Headers["Content-Disposition"]; got != `attachment; filename="engineering-sync.ics"` {
		t.Fatalf("unexpected Content-Disposition header: %q", got)
	}
	icsBytes, err := suitekit.DecodeTransparentBody(httpRes)
	if err != nil {
		t.Fatalf("decode ICS body: %v", err)
	}
	icsBody := string(icsBytes)
	for _, want := range []string{
		"BEGIN:VCALENDAR\r\n",
		"BEGIN:VEVENT\r\n",
		`SUMMARY:Weekly Architecture Review\, Q4`,
		`LOCATION:Room 301\; Floor 3`,
		`DESCRIPTION:Review ADR-0006\nPlan B rollout`,
		"DTSTART;TZID=Asia/Shanghai:20261226T100000",
		"END:VCALENDAR\r\n",
	} {
		if !strings.Contains(icsBody, want) {
			t.Fatalf("ICS export missing %q:\n%s", want, icsBody)
		}
	}

	// Verify native extsdk v0.10.0 wire serialization outputs plain body_text rather than JSON-encoded body.
	rawRes, err := json.Marshal(httpRes)
	if err != nil {
		t.Fatalf("marshal ICS HTTPInvokeResult: %v", err)
	}
	rawFrame, err := json.Marshal(wireclient.Frame{JSONRPC: "2.0", ID: 1, Result: rawRes})
	if err != nil {
		t.Fatalf("marshal wireclient frame: %v", err)
	}
	var wireFrame struct {
		Result struct {
			Body     json.RawMessage `json:"body"`
			BodyText string          `json:"body_text"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rawFrame, &wireFrame); err != nil || !strings.HasPrefix(wireFrame.Result.BodyText, "BEGIN:VCALENDAR\r\n") || len(wireFrame.Result.Body) != 0 {
		t.Fatalf("expected plain RFC 5545 body_text on wire with empty json body, err=%v got=%+v", err, wireFrame.Result)
	}

	// Update & Delete via HTTP
	patchBody, _ := json.Marshal(map[string]any{"title": "Updated Review"})
	updRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: principal,
		Method:    http.MethodPatch,
		Path:      "/events/" + ev.ID,
		Body:      patchBody,
	})
	if err != nil || updRes.StatusCode != http.StatusOK {
		t.Fatalf("update event failed: err=%v res=%+v", err, updRes)
	}

	// Space deleted CloudEvent purges all space data
	evtData, _ := json.Marshal(map[string]string{"space_id": "sp-eng", "space_slug": "eng"})
	if err := p.HandleEvent(ctx, &extsdk.DomainEvent{
		Type: extsdk.EventSpaceDeleted,
		Data: evtData,
	}); err != nil {
		t.Fatalf("HandleEvent space.deleted failed: %v", err)
	}
	calsAfter, _ := mem.ListCalendars(ctx, CalendarFilter{SpaceSlug: "eng"})
	evsAfter, _ := mem.ListEvents(ctx, EventFilter{SpaceSlug: "eng"})
	if len(calsAfter) != 0 || len(evsAfter) != 0 {
		t.Fatalf("expected space.deleted to purge calendars & events, got cals=%d evs=%d", len(calsAfter), len(evsAfter))
	}
}

func TestCalendarConcurrentRace(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	cal, err := p.Store().CreateCalendar(ctx, Calendar{OrgID: "org-ops", SpaceSlug: "ops", Name: "Ops"})
	if err != nil {
		t.Fatalf("CreateCalendar: %v", err)
	}
	principal := extsdk.Principal{UserID: "ops-user", OrgID: "org-ops", Role: extsdk.RoleMember}

	var wg sync.WaitGroup
	base := time.Now().UTC().Truncate(time.Second)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ev, err := p.Store().CreateEvent(ctx, Event{
				CalendarID: cal.ID,
				SpaceSlug:  "ops",
				Title:      "Shift",
				StartUTC:   base.Add(time.Duration(idx) * time.Hour),
				EndUTC:     base.Add(time.Duration(idx+1) * time.Hour),
			})
			if err != nil {
				t.Errorf("concurrent create event: %v", err)
				return
			}
			_, _ = p.Search(ctx, principal, extsdk.SearchQuery{Query: "Shift", SpaceSlugs: []string{"ops"}})
			_, _ = p.ResolveResource(ctx, principal, EventURI("ops", ev.ID))
		}(i)
	}
	wg.Wait()
}

func TestCalendarStaticUICSPAndAPIProxyContract(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	// Verify manifest declares L2-03 static /apps/workspace-calendar/index.html UI slots.
	var foundView bool
	for _, slot := range p.Manifest().UISlots {
		if slot.Slot == extsdk.UISlotViewRoute && slot.Entry == "/apps/workspace-calendar/index.html" {
			foundView = true
			if slot.Props["render_tier"] != "l2_iframe" {
				t.Fatalf("expected render_tier=l2_iframe on view.route, got %+v", slot.Props)
			}
		}
	}
	if !foundView {
		t.Fatalf("expected view.route slot with /apps/workspace-calendar/index.html entry")
	}

	// Verify HTML, JS, CSS static asset responses & strict CSP headers.
	htmlRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method: http.MethodGet,
		Path:   "/apps/workspace-calendar/",
	})
	if err != nil || htmlRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /apps/workspace-calendar/ failed: err=%v res=%+v", err, htmlRes)
	}
	if got := htmlRes.Headers["Content-Security-Policy"]; got != suitekit.StaticAssetCSP {
		t.Fatalf("unexpected CSP header: %q", got)
	}
	htmlBytes, err := suitekit.DecodeTransparentBody(htmlRes)
	if err != nil {
		t.Fatalf("decode HTML: %v", err)
	}
	html := string(htmlBytes)
	for _, want := range []string{`href="./tone.css"`, `src="./suite-bridge.js"`, `src="./app.js"`, `btn-export-ics`, `btn-import-ics`, `btn-find-slots`, `ev-rrule`} {
		if !strings.Contains(html, want) {
			t.Fatalf("calendar HTML missing %q", want)
		}
	}
	for _, forbidden := range []string{"https://", "http://", "onclick="} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("calendar HTML violates zero-CDN / CSP rule (%q)", forbidden)
		}
	}

	jsRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method: http.MethodGet,
		Path:   "/apps/workspace-calendar/app.js",
	})
	if err != nil || jsRes.StatusCode != http.StatusOK {
		t.Fatalf("GET app.js failed: err=%v res=%+v", err, jsRes)
	}
	jsBytes, err := suitekit.DecodeTransparentBody(jsRes)
	if err != nil {
		t.Fatalf("decode app.js: %v", err)
	}
	js := string(jsBytes)
	for _, want := range []string{`createClient("workspace-calendar")`, `/export.ics`, `/import-ics`, `/find-slots`} {
		if !strings.Contains(js, want) {
			t.Fatalf("calendar app.js missing %q", want)
		}
	}
	for _, forbidden := range []string{"fetch(", "innerHTML"} {
		if strings.Contains(js, forbidden) {
			t.Fatalf("calendar app.js violates sandbox/XSS rule (%q)", forbidden)
		}
	}

	// Verify bridge uses MessageChannel fdbase:rpc-init + api_proxy.
	bridgeRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method: http.MethodGet,
		Path:   "/apps/workspace-calendar/suite-bridge.js",
	})
	if err != nil || bridgeRes.StatusCode != http.StatusOK {
		t.Fatalf("GET suite-bridge.js failed: err=%v res=%+v", err, bridgeRes)
	}
	bridgeBytes, _ := suitekit.DecodeTransparentBody(bridgeRes)
	for _, want := range []string{"fdbase:rpc-init", "fdbase.shell.rpc", "api_proxy", "theme_state_changed"} {
		if !strings.Contains(string(bridgeBytes), want) {
			t.Fatalf("suite-bridge.js missing protocol token %q", want)
		}
	}

	// Verify POST rejected with 405 and traversal rejected with 400.
	if postRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Method: http.MethodPost, Path: "/apps/workspace-calendar/index.html"}); postRes.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on POST static asset, got %d", postRes.StatusCode)
	}
	if badRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Method: http.MethodGet, Path: "/apps/workspace-calendar/%2e%2e/secret"}); badRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on traversal, got %d", badRes.StatusCode)
	}
}
