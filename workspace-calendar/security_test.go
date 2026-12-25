package calendar

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
)

func TestCalendarSecurityCrossTenantSpacePrivateAndReadOnlyIDOR(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	alice := extsdk.Principal{
		UserID:     "user-alice",
		OrgID:      "org-alpha",
		Role:       extsdk.RoleMember,
		SpaceRoles: map[string]string{"eng": extsdk.RoleMember},
	}
	bobSameSpace := extsdk.Principal{
		UserID:     "user-bob",
		OrgID:      "org-alpha",
		Role:       extsdk.RoleMember,
		SpaceRoles: map[string]string{"eng": extsdk.RoleMember},
	}
	carolOtherSpace := extsdk.Principal{
		UserID:     "user-carol",
		OrgID:      "org-alpha",
		Role:       extsdk.RoleMember,
		SpaceRoles: map[string]string{"sales": extsdk.RoleMember},
	}
	viewerEng := extsdk.Principal{
		UserID:     "user-viewer",
		OrgID:      "org-alpha",
		Role:       extsdk.RoleViewer,
		SpaceRoles: map[string]string{"eng": extsdk.RoleViewer},
	}
	malloryOtherOrg := extsdk.Principal{
		UserID:     "user-mallory",
		OrgID:      "org-beta",
		Role:       extsdk.RoleAdmin,
		SpaceRoles: map[string]string{"eng": extsdk.RoleAdmin},
	}
	orgAdmin := extsdk.Principal{
		UserID: "user-admin",
		OrgID:  "org-alpha",
		Role:   extsdk.RoleAdmin,
	}
	pubChan := extsdk.DerivePublicChannelPrincipal(alice, "sp-eng", nil)
	pubChan.SpaceSlug = "eng"

	// 1. Unauthenticated principal must be rejected everywhere.
	unauthRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Method: http.MethodGet, Path: "/calendars"})
	if unauthRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthenticated GET /calendars, got %d", unauthRes.StatusCode)
	}
	if _, err := p.Search(ctx, extsdk.Principal{}, extsdk.SearchQuery{Query: "test"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for unauthenticated Search, got %v", err)
	}
	if _, err := p.ResolveResource(ctx, extsdk.Principal{}, EventURI("eng", "123")); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for unauthenticated ResolveResource, got %v", err)
	}

	// 2. Client-supplied org_id / owner_id / created_by MUST be ignored and forced from Principal.
	spoofCalBody, _ := json.Marshal(map[string]any{
		"org_id":     "org-beta",
		"owner_id":   "user-mallory",
		"space_slug": "eng",
		"space_id":   "sp-eng",
		"name":       "Alice Private Diary",
		"visibility": VisibilityPrivate,
	})
	createCalRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: alice,
		Method:    http.MethodPost,
		Path:      "/calendars",
		Body:      spoofCalBody,
	})
	if err != nil || createCalRes.StatusCode != http.StatusCreated {
		t.Fatalf("create private calendar failed: err=%v res=%+v", err, createCalRes)
	}
	var privCal Calendar
	_ = json.Unmarshal(createCalRes.Body, &privCal)
	if privCal.OrgID != "org-alpha" || privCal.OwnerID != "user-alice" {
		t.Fatalf("spoofed org_id/owner_id leaked! got org=%q owner=%q", privCal.OrgID, privCal.OwnerID)
	}

	// Create shared calendar + read-only calendar in org-alpha / eng.
	sharedCal, err := p.Store().CreateCalendar(ctx, Calendar{
		OrgID: "org-alpha", SpaceID: "sp-eng", SpaceSlug: "eng", OwnerID: "user-alice",
		Name: "Eng Shared", Visibility: VisibilityShared,
	})
	if err != nil {
		t.Fatalf("create sharedCal: %v", err)
	}
	roCal, err := p.Store().CreateCalendar(ctx, Calendar{
		OrgID: "org-alpha", SpaceID: "sp-eng", SpaceSlug: "eng", OwnerID: "user-alice",
		Name: "Holiday Feed", Visibility: VisibilityShared, IsReadOnly: true,
	})
	if err != nil {
		t.Fatalf("create roCal: %v", err)
	}

	t0 := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	spoofEvBody, _ := json.Marshal(map[string]any{
		"calendar_id": privCal.ID,
		"org_id":      "org-beta",
		"created_by":  "user-mallory",
		"title":       "Secret Medical Appointment",
		"start_utc":   t0,
		"end_utc":     t0.Add(time.Hour),
	})
	evRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: alice,
		Method:    http.MethodPost,
		Path:      "/events",
		Body:      spoofEvBody,
	})
	if err != nil || evRes.StatusCode != http.StatusCreated {
		t.Fatalf("create private event failed: err=%v res=%+v", err, evRes)
	}
	var privEv Event
	_ = json.Unmarshal(evRes.Body, &privEv)
	if privEv.OrgID != "org-alpha" || privEv.CreatedBy != "user-alice" {
		t.Fatalf("spoofed event org_id/created_by leaked! got org=%q created_by=%q", privEv.OrgID, privEv.CreatedBy)
	}

	sharedEv, err := p.Store().CreateEvent(ctx, Event{
		CalendarID: sharedCal.ID, Title: "Eng Sprint Sync", StartUTC: t0, EndUTC: t0.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("create sharedEv: %v", err)
	}

	// 3. Private calendar IDOR: Bob (same org & space) MUST NOT read/update/delete/export/search/resolve/freebusy Alice's private calendar.
	for _, tc := range []struct {
		method string
		path   string
		body   []byte
	}{
		{http.MethodGet, "/calendars/" + privCal.ID, nil},
		{http.MethodPatch, "/calendars/" + privCal.ID, []byte(`{"name":"Hacked"}`)},
		{http.MethodDelete, "/calendars/" + privCal.ID, nil},
		{http.MethodGet, "/calendars/" + privCal.ID + "/export.ics", nil},
		{http.MethodPost, "/calendars/" + privCal.ID + "/import-ics", []byte(`{"ics_content":"BEGIN:VCALENDAR\nEND:VCALENDAR"}`)},
		{http.MethodGet, "/events/" + privEv.ID, nil},
		{http.MethodPatch, "/events/" + privEv.ID, []byte(`{"title":"Hacked"}`)},
		{http.MethodDelete, "/events/" + privEv.ID, nil},
		{http.MethodPost, "/freebusy", []byte(`{"calendar_ids":["` + privCal.ID + `"],"start":"2026-12-27T00:00:00Z","end":"2026-12-28T00:00:00Z"}`)},
	} {
		res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: bobSameSpace, Method: tc.method, Path: tc.path, Body: tc.body})
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("Bob %s %s expected 403 on private calendar, got %d (%s)", tc.method, tc.path, res.StatusCode, string(res.Body))
		}
	}
	if sr, err := p.Search(ctx, bobSameSpace, extsdk.SearchQuery{Query: "Secret", SpaceSlugs: []string{"eng"}}); err != nil || len(sr.Hits) != 0 {
		t.Fatalf("Bob must NOT see Alice's private event in Search, err=%v hits=%+v", err, sr)
	}
	if _, err := p.ResolveResource(ctx, bobSameSpace, EventURI("eng", privEv.ID)); !errors.Is(err, ErrForbidden) {
		t.Fatalf("Bob must NOT resolve Alice's private event URI, got err=%v", err)
	}

	// Org admin CAN view private calendar (matching host RBAC policy).
	adminRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: orgAdmin, Method: http.MethodGet, Path: "/events/" + privEv.ID})
	if adminRes.StatusCode != http.StatusOK {
		t.Fatalf("org admin expected 200 on private event, got %d", adminRes.StatusCode)
	}

	// Public channel principal CANNOT write AND CANNOT read private calendars, but CAN read shared events in its bound space.
	if pubPriv, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: pubChan, Method: http.MethodGet, Path: "/events/" + privEv.ID}); pubPriv.StatusCode != http.StatusForbidden {
		t.Fatalf("public channel principal must NOT access private event, got %d", pubPriv.StatusCode)
	}
	if pubWrite, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: pubChan, Method: http.MethodPost, Path: "/events", Body: spoofEvBody}); pubWrite.StatusCode != http.StatusForbidden {
		t.Fatalf("public channel principal must NOT write, got %d", pubWrite.StatusCode)
	}
	if pubShared, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: pubChan, Method: http.MethodGet, Path: "/events/" + sharedEv.ID}); pubShared.StatusCode != http.StatusOK {
		t.Fatalf("public channel principal should read shared event in bound space, got %d", pubShared.StatusCode)
	}

	// 4. Cross-tenant (OrgID mismatch) IDOR: Mallory (admin of org-beta!) MUST get 404 on org-alpha resources & 0 results in lists/search.
	for _, path := range []string{"/calendars/" + sharedCal.ID, "/events/" + sharedEv.ID, "/calendars/" + sharedCal.ID + "/export.ics"} {
		res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: malloryOtherOrg, Method: http.MethodGet, Path: path})
		if res.StatusCode != http.StatusNotFound {
			t.Fatalf("Mallory (other org) GET %s expected 404, got %d", path, res.StatusCode)
		}
	}
	if sr, err := p.Search(ctx, malloryOtherOrg, extsdk.SearchQuery{Query: "Sprint", SpaceSlugs: []string{"eng"}}); err != nil || len(sr.Hits) != 0 {
		t.Fatalf("Mallory (other org) must get 0 Search hits, err=%v hits=%+v", err, sr)
	}
	if _, err := p.ResolveResource(ctx, malloryOtherOrg, EventURI("eng", sharedEv.ID)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Mallory (other org) must get ErrNotFound on ResolveResource, got %v", err)
	}

	// 5. Cross-space ACL: Carol (only in "sales") MUST get 403 accessing "eng" resources.
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: carolOtherSpace, Method: http.MethodGet, Path: "/events/" + sharedEv.ID}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("Carol (other space) expected 403, got %d", res.StatusCode)
	}
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: carolOtherSpace, Method: http.MethodGet, Path: "/calendars", Query: "space_slug=eng"}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("Carol querying eng calendars expected 403, got %d", res.StatusCode)
	}

	// 6. Viewer role CANNOT mutate calendars or events.
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: viewerEng, Method: http.MethodPatch, Path: "/events/" + sharedEv.ID, Body: []byte(`{"title":"Nope"}`)}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer PATCH event expected 403, got %d", res.StatusCode)
	}
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: viewerEng, Method: http.MethodGet, Path: "/events/" + sharedEv.ID}); res.StatusCode != http.StatusOK {
		t.Fatalf("viewer GET shared event expected 200, got %d", res.StatusCode)
	}

	// 7. Read-only calendar MUST reject CreateEvent / ImportICS via HTTP and Tool with 403 calendar_read_only.
	roBody, _ := json.Marshal(map[string]any{
		"calendar_id": roCal.ID,
		"title":       "Attempted Write",
		"start_utc":   t0,
		"end_utc":     t0.Add(time.Hour),
	})
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: alice, Method: http.MethodPost, Path: "/events", Body: roBody}); res.StatusCode != http.StatusForbidden || !strings.Contains(string(res.Body), "calendar_read_only") {
		t.Fatalf("expected 403 calendar_read_only on read-only calendar, got %d %s", res.StatusCode, string(res.Body))
	}
	roToolRes, _ := p.ExecuteTool(ctx, extsdk.ToolInvocation{ToolName: ToolCreateEvent, Arguments: roBody, Principal: alice, SpaceSlug: "eng"})
	if !roToolRes.IsError || !strings.Contains(roToolRes.Content, "read-only") {
		t.Fatalf("expected read-only tool error, got %+v", roToolRes)
	}
	// Non-owner member (Bob) MUST NOT be able to unlock or delete a read-only calendar via PATCH/DELETE.
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: bobSameSpace, Method: http.MethodPatch, Path: "/calendars/" + roCal.ID, Body: []byte(`{"is_read_only":false}`)}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("non-owner member must NOT toggle is_read_only on read-only calendar, got %d", res.StatusCode)
	}
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: bobSameSpace, Method: http.MethodDelete, Path: "/calendars/" + roCal.ID}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("non-owner member must NOT delete a read-only calendar, got %d", res.StatusCode)
	}

	// 9. Blocker 1 regression: user with 0 visible calendars calling FreeBusy / FindSlots with omitted calendar_ids MUST NOT leak private/other-space calendars.
	emptySpaceUser := extsdk.Principal{
		UserID:     "user-empty",
		OrgID:      "org-alpha",
		Role:       extsdk.RoleMember,
		SpaceRoles: map[string]string{"empty-space": extsdk.RoleMember},
	}
	fbEmptyRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: emptySpaceUser,
		Method:    http.MethodPost,
		Path:      "/freebusy",
		Body:      []byte(`{"start":"2026-12-27T00:00:00Z","end":"2026-12-28T00:00:00Z"}`),
	})
	if err != nil || fbEmptyRes.StatusCode != http.StatusOK {
		t.Fatalf("empty-space FreeBusy failed: err=%v res=%+v", err, fbEmptyRes)
	}
	var fbEmpty FreeBusyResult
	_ = json.Unmarshal(fbEmptyRes.Body, &fbEmpty)
	if len(fbEmpty.Calendars) != 0 || len(fbEmpty.MergedBusy) != 0 {
		t.Fatalf("FreeBusy with 0 visible calendars MUST NOT leak other calendars/busy spans! got=%+v", fbEmpty)
	}

	// 10. Blocker 3 regression: extsdk.DerivePublicChannelPrincipal (public_space_id + SpaceRoles["read"] + Scopes["read"]) & "read"/"write" space roles.
	derivedPub := extsdk.DerivePublicChannelPrincipal(alice, "sp-eng", nil)
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: derivedPub, Method: http.MethodGet, Path: "/calendars"}); res.StatusCode != http.StatusOK {
		t.Fatalf("DerivePublicChannelPrincipal GET /calendars expected 200, got %d (%s)", res.StatusCode, string(res.Body))
	}
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: derivedPub, Method: http.MethodGet, Path: "/events/" + sharedEv.ID}); res.StatusCode != http.StatusOK {
		t.Fatalf("DerivePublicChannelPrincipal GET shared event in bound space expected 200, got %d (%s)", res.StatusCode, string(res.Body))
	}
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: derivedPub, Method: http.MethodGet, Path: "/events/" + privEv.ID}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("DerivePublicChannelPrincipal GET private event expected 403, got %d", res.StatusCode)
	}
	otherSpaceCal, _ := p.Store().CreateCalendar(ctx, Calendar{
		OrgID: "org-alpha", SpaceID: "sp-sales", SpaceSlug: "sales", OwnerID: "user-carol",
		Name: "Sales Shared", Visibility: VisibilityShared,
	})
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: derivedPub, Method: http.MethodGet, Path: "/calendars/" + otherSpaceCal.ID}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("DerivePublicChannelPrincipal MUST be bound to public_space_id sp-eng, got %d on sp-sales", res.StatusCode)
	}

	readOnlySpacePrincipal := extsdk.Principal{
		UserID:     "user-ro-space",
		OrgID:      "org-alpha",
		Role:       extsdk.RoleMember,
		Scopes:     []string{"read"},
		SpaceRoles: map[string]string{"eng": "read"},
	}
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: readOnlySpacePrincipal, Method: http.MethodGet, Path: "/events/" + sharedEv.ID}); res.StatusCode != http.StatusOK {
		t.Fatalf("principal with SpaceRoles[eng]=read and Scopes=[read] expected 200 GET, got %d", res.StatusCode)
	}
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: readOnlySpacePrincipal, Method: http.MethodPatch, Path: "/events/" + sharedEv.ID, Body: []byte(`{"title":"No"}`)}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("principal with SpaceRoles[eng]=read expected 403 PATCH, got %d", res.StatusCode)
	}

	// 11. Blocker 4 regression: blank OrgID principal MUST fail closed on list/search and calendar creation.
	blankOrgUser := extsdk.Principal{UserID: "user-blank-org", OrgID: "", Role: extsdk.RoleMember}
	if blankCalsRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: blankOrgUser, Method: http.MethodGet, Path: "/calendars"}); blankCalsRes.StatusCode == http.StatusOK {
		var payload struct {
			Calendars []Calendar `json:"calendars"`
		}
		_ = json.Unmarshal(blankCalsRes.Body, &payload)
		if len(payload.Calendars) != 0 {
			t.Fatalf("blank OrgID principal MUST NOT list org-scoped calendars, got %+v", payload.Calendars)
		}
	}
	if blankSR, err := p.Search(ctx, blankOrgUser, extsdk.SearchQuery{Query: "Sprint"}); err == nil && len(blankSR.Hits) != 0 {
		t.Fatalf("blank OrgID principal MUST NOT see org-scoped search hits, got %+v", blankSR.Hits)
	}
	if blankCreateHTTP, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: blankOrgUser,
		Method:    http.MethodPost,
		Path:      "/calendars",
		Body:      []byte(`{"space_slug":"eng","name":"Orphan Cal"}`),
	}); blankCreateHTTP.StatusCode != http.StatusForbidden {
		t.Fatalf("blank OrgID principal POST /calendars expected 403, got %d (%s)", blankCreateHTTP.StatusCode, string(blankCreateHTTP.Body))
	}
	if blankCreateTool, _ := p.ExecuteTool(ctx, extsdk.ToolInvocation{
		ToolName:  ToolCreateCalendar,
		Arguments: []byte(`{"space_slug":"eng","name":"Orphan Tool Cal"}`),
		Principal: blankOrgUser,
		SpaceSlug: "eng",
	}); !blankCreateTool.IsError {
		t.Fatalf("blank OrgID principal ToolCreateCalendar expected tool error, got %+v", blankCreateTool)
	}

	// 12. SpaceSlug-scoped non-admin & public-channel space_id IDOR regressions.
	_, _ = p.Store().CreateEvent(ctx, Event{
		CalendarID: otherSpaceCal.ID, Title: "Sales Pipeline Review", StartUTC: t0, EndUTC: t0.Add(time.Hour),
	})
	slugBoundEngUser := extsdk.Principal{
		UserID:    "user-slug-eng",
		OrgID:     "org-alpha",
		Role:      extsdk.RoleMember,
		SpaceSlug: "eng",
	}
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: slugBoundEngUser, Method: http.MethodGet, Path: "/calendars", Query: "space_id=sp-sales",
	}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("SpaceSlug-bound user GET /calendars?space_id=sp-sales expected 403, got %d (%s)", res.StatusCode, string(res.Body))
	}
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: slugBoundEngUser, Method: http.MethodGet, Path: "/events", Query: "space_id=sp-sales",
	}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("SpaceSlug-bound user GET /events?space_id=sp-sales expected 403, got %d (%s)", res.StatusCode, string(res.Body))
	}
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: slugBoundEngUser, Method: http.MethodPost, Path: "/calendars", Body: []byte(`{"space_id":"sp-sales","name":"X"}`),
	}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("SpaceSlug-bound user POST /calendars with cross-space space_id expected 403, got %d (%s)", res.StatusCode, string(res.Body))
	}
	if toolRes, _ := p.ExecuteTool(ctx, extsdk.ToolInvocation{
		ToolName:  ToolCreateCalendar,
		Arguments: []byte(`{"space_id":"sp-sales","name":"X"}`),
		Principal: slugBoundEngUser,
		SpaceSlug: "eng",
	}); !toolRes.IsError {
		t.Fatalf("SpaceSlug-bound user ToolCreateCalendar with cross-space space_id expected error, got %+v", toolRes)
	}
	// Supplying BOTH space_slug=eng AND space_id=sp-sales MUST pin SpaceSlug=eng and leak 0 sales calendars/events.
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: slugBoundEngUser, Method: http.MethodGet, Path: "/calendars", Query: "space_slug=eng&space_id=sp-sales",
	}); res.StatusCode == http.StatusOK {
		var payload struct {
			Calendars []Calendar `json:"calendars"`
		}
		_ = json.Unmarshal(res.Body, &payload)
		if len(payload.Calendars) != 0 {
			t.Fatalf("SpaceSlug-bound user MUST NOT read sp-sales calendars via mixed query, got %+v", payload.Calendars)
		}
	}
	// Public channel principal bound only by SpaceSlug must also reject space_id=sp-sales.
	pubSlugOnly := extsdk.Principal{
		OrgID:     "org-alpha",
		Role:      extsdk.RoleChannelPublic,
		SpaceSlug: "eng",
	}
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: pubSlugOnly, Method: http.MethodGet, Path: "/calendars", Query: "space_id=sp-sales",
	}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("SpaceSlug-only public channel GET /calendars?space_id=sp-sales expected 403, got %d", res.StatusCode)
	}
	// Unbound public channel principal MUST fail closed with 403 everywhere.
	unboundPub := extsdk.Principal{
		OrgID: "org-alpha",
		Role:  extsdk.RoleChannelPublic,
	}
	for _, path := range []string{"/calendars", "/events", "/calendars/" + sharedCal.ID, "/events/" + sharedEv.ID} {
		if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
			Principal: unboundPub, Method: http.MethodGet, Path: path,
		}); res.StatusCode != http.StatusForbidden {
			t.Fatalf("unbound public channel GET %s expected 403, got %d (%s)", path, res.StatusCode, string(res.Body))
		}
	}

	// 8. Export ICS header injection neutralization.
	evilCal, err := p.Store().CreateCalendar(ctx, Calendar{
		OrgID: "org-alpha", SpaceID: "sp-eng", SpaceSlug: "eng", OwnerID: "user-alice",
		Name: "Evil\"\r\nX-Injected: pwned; /../../etc/passwd", Visibility: VisibilityShared,
	})
	if err != nil {
		t.Fatalf("create evilCal: %v", err)
	}
	icsRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: alice,
		Method:    http.MethodGet,
		Path:      "/calendars/" + evilCal.ID + "/export.ics",
	})
	if err != nil || icsRes.StatusCode != http.StatusOK {
		t.Fatalf("export.ics failed: err=%v res=%+v", err, icsRes)
	}
	cd := icsRes.Headers["Content-Disposition"]
	if strings.ContainsAny(cd, "\r\n") || strings.Count(cd, `"`) != 2 || strings.Contains(cd, "..") || strings.Contains(cd, "/") {
		t.Fatalf("unsafe Content-Disposition header: %q", cd)
	}
}
