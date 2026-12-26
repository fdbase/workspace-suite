package calendar

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
)

func TestCalendarManifestMobileFallbackContract(t *testing.T) {
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	checked := 0
	for _, slot := range p.Manifest().UISlots {
		if slot.Props == nil || slot.Props["render_tier"] != "l2_iframe" {
			continue
		}
		checked++
		if slot.Props["mobile_fallback"] != "summary_card" {
			t.Fatalf("slot %s: expected mobile_fallback=summary_card, got %v", slot.ID, slot.Props["mobile_fallback"])
		}
		if slot.Props["tone_ir_endpoint"] != "/api/v1/ext/routes/workspace-calendar/mobile/summary" {
			t.Fatalf("slot %s: unexpected tone_ir_endpoint %v", slot.ID, slot.Props["tone_ir_endpoint"])
		}
		plats, ok := slot.Props["platforms"].([]any)
		if !ok || len(plats) != 2 || plats[0] != "web" || plats[1] != "desktop" {
			t.Fatalf("slot %s: expected platforms=[web desktop], got %#v", slot.ID, slot.Props["platforms"])
		}
	}
	if checked != 3 {
		t.Fatalf("expected 3 l2_iframe slots, checked %d", checked)
	}
}

func TestCalendarMobileSummaryAuthEmptyAndRBAC(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	// 1. Unauthenticated caller must be denied.
	unauthRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method: http.MethodGet,
		Path:   "/mobile/summary",
	})
	if err != nil {
		t.Fatalf("HandleHTTP unauth: %v", err)
	}
	if unauthRes.StatusCode != http.StatusForbidden && unauthRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401/403 for unauth, got %d", unauthRes.StatusCode)
	}

	alice := extsdk.Principal{
		UserID:     "user-alice",
		OrgID:      "org-1",
		Role:       extsdk.RoleMember,
		SpaceSlug:  "eng",
		SpaceRoles: map[string]string{"eng": "write"},
		Scopes:     []string{"space:read", "space:write"},
	}

	// 2. Non-GET method must return 405.
	postRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method:    http.MethodPost,
		Path:      "/mobile/summary",
		Principal: alice,
	})
	if err != nil {
		t.Fatalf("HandleHTTP post: %v", err)
	}
	if postRes.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST /mobile/summary, got %d", postRes.StatusCode)
	}

	// 3. Empty state returns valid tone.blocks/v1 with graceful empty card.
	emptyRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method:    http.MethodGet,
		Path:      "/mobile/summary",
		Principal: alice,
	})
	if err != nil {
		t.Fatalf("HandleHTTP empty: %v", err)
	}
	if emptyRes.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 empty summary, got %d (%s)", emptyRes.StatusCode, string(emptyRes.Body))
	}
	if _, err := extsdk.ValidateToneIRDocument(emptyRes.Body); err != nil {
		t.Fatalf("empty Tone IR invalid: %v\nbody=%s", err, string(emptyRes.Body))
	}
	if !strings.Contains(string(emptyRes.Body), "calendar_empty_state") {
		t.Fatalf("expected graceful empty state block, got %s", string(emptyRes.Body))
	}

	// 4. Seed calendars/events across spaces, private calendars, and another org.
	calEng, err := p.store.CreateCalendar(ctx, Calendar{
		OrgID:      "org-1",
		SpaceSlug:  "eng",
		OwnerID:    "user-alice",
		Name:       "Engineering Calendar",
		Timezone:   "UTC",
		Visibility: VisibilityShared,
	})
	if err != nil {
		t.Fatalf("create eng cal: %v", err)
	}
	calSecretSpace, err := p.store.CreateCalendar(ctx, Calendar{
		OrgID:      "org-1",
		SpaceSlug:  "finance",
		OwnerID:    "user-bob",
		Name:       "Finance Board Calendar",
		Timezone:   "UTC",
		Visibility: VisibilityShared,
	})
	if err != nil {
		t.Fatalf("create finance cal: %v", err)
	}
	calPrivateBob, err := p.store.CreateCalendar(ctx, Calendar{
		OrgID:      "org-1",
		SpaceSlug:  "eng",
		OwnerID:    "user-bob",
		Name:       "Bob Private",
		Timezone:   "UTC",
		Visibility: VisibilityPrivate,
	})
	if err != nil {
		t.Fatalf("create private bob cal: %v", err)
	}
	calOtherOrg, err := p.store.CreateCalendar(ctx, Calendar{
		OrgID:      "org-2",
		SpaceSlug:  "eng",
		OwnerID:    "user-eve",
		Name:       "Other Org Cal",
		Timezone:   "UTC",
		Visibility: VisibilityShared,
	})
	if err != nil {
		t.Fatalf("create other org cal: %v", err)
	}

	start := time.Now().UTC().Add(1 * time.Hour).Truncate(time.Minute)
	end := start.Add(1 * time.Hour)
	for _, ev := range []Event{
		{OrgID: "org-1", SpaceSlug: "eng", CalendarID: calEng.ID, Title: "<script>alert(1)</script>Sprint Planning onclick=evil()", StartUTC: start, EndUTC: end, StartTZ: "UTC", EndTZ: "UTC", Status: StatusConfirmed},
		{OrgID: "org-1", SpaceSlug: "finance", CalendarID: calSecretSpace.ID, Title: "SECRET_FINANCE_MERGER", StartUTC: start, EndUTC: end, StartTZ: "UTC", EndTZ: "UTC", Status: StatusConfirmed},
		{OrgID: "org-1", SpaceSlug: "eng", CalendarID: calPrivateBob.ID, Title: "BOB_PRIVATE_DOCTOR", StartUTC: start, EndUTC: end, StartTZ: "UTC", EndTZ: "UTC", Status: StatusConfirmed},
		{OrgID: "org-2", SpaceSlug: "eng", CalendarID: calOtherOrg.ID, Title: "OTHER_ORG_EVENT", StartUTC: start, EndUTC: end, StartTZ: "UTC", EndTZ: "UTC", Status: StatusConfirmed},
	} {
		if _, err := p.store.CreateEvent(ctx, ev); err != nil {
			t.Fatalf("create event %s: %v", ev.Title, err)
		}
	}

	// 5. Alice calls GET /mobile/summary (also test full prefixed path).
	res, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method:    http.MethodGet,
		Path:      "/api/v1/ext/routes/workspace-calendar/mobile/summary",
		Principal: alice,
	})
	if err != nil {
		t.Fatalf("HandleHTTP summary: %v", err)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", res.StatusCode, string(res.Body))
	}
	if _, err := extsdk.ValidateToneIRDocument(res.Body); err != nil {
		t.Fatalf("populated Tone IR invalid: %v\nbody=%s", err, string(res.Body))
	}
	bodyStr := string(res.Body)
	if !strings.Contains(bodyStr, "Sprint Planning") {
		t.Fatalf("expected authorized event in summary, got %s", bodyStr)
	}
	for _, forbidden := range []string{"SECRET_FINANCE_MERGER", "BOB_PRIVATE_DOCTOR", "OTHER_ORG_EVENT", "<script>"} {
		if strings.Contains(bodyStr, forbidden) {
			t.Fatalf("leaked forbidden token %q in calendar mobile summary: %s", forbidden, bodyStr)
		}
	}

	// 6. Unauthorized explicit space query must return 403.
	forbRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method:    http.MethodGet,
		Path:      "/mobile/summary",
		Query:     "space_slug=finance",
		Principal: alice,
	})
	if err != nil {
		t.Fatalf("HandleHTTP forbidden space: %v", err)
	}
	if forbRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthorized space_slug=finance, got %d", forbRes.StatusCode)
	}

	// Verify schema_version field explicitly.
	var doc map[string]any
	if err := json.Unmarshal(res.Body, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if doc["schema_version"] != extsdk.ToneBlocksSchemaVersionV1 {
		t.Fatalf("unexpected schema_version: %v", doc["schema_version"])
	}
	if strings.Contains(bodyStr, `"data_query"`) || strings.Contains(bodyStr, `"action_submit"`) {
		t.Fatalf("default v1 response must not emit v2 bindings: %s", bodyStr)
	}

	// 7. Tone IR v2 (?schema=v2) returns tone.blocks/v2 with declarative data_query + action_submit validated by extsdk.
	v2Res, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method:    http.MethodGet,
		Path:      "/mobile/summary",
		Query:     "schema=v2&space_slug=eng&timezone=UTC",
		Principal: alice,
	})
	if err != nil || v2Res.StatusCode != http.StatusOK {
		t.Fatalf("HandleHTTP v2 summary failed: status=%d err=%v body=%s", v2Res.StatusCode, err, string(v2Res.Body))
	}
	if _, err := extsdk.ValidateToneIRDocument(v2Res.Body); err != nil {
		t.Fatalf("Tone IR v2 document invalid: %v\nbody=%s", err, string(v2Res.Body))
	}
	var docV2 map[string]any
	if err := json.Unmarshal(v2Res.Body, &docV2); err != nil {
		t.Fatalf("unmarshal v2: %v", err)
	}
	if docV2["schema_version"] != extsdk.ToneBlocksSchemaVersionV2 {
		t.Fatalf("expected tone.blocks/v2, got %v", docV2["schema_version"])
	}
	v2Str := string(v2Res.Body)
	for _, want := range []string{`"data_query"`, `"action_submit"`, `"/api/v1/ext/routes/workspace-calendar/events"`} {
		if !strings.Contains(v2Str, want) {
			t.Fatalf("expected Tone IR v2 to contain %s, got %s", want, v2Str)
		}
	}
}
