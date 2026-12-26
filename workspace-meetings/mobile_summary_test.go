package meetings

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
)

func TestMeetingsManifestMobileFallbackContract(t *testing.T) {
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
		if slot.Props["tone_ir_endpoint"] != "/api/v1/ext/routes/workspace-meetings/mobile/summary" {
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

func TestMeetingsMobileSummaryAuthEmptyAndRBAC(t *testing.T) {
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
	if unauthRes.StatusCode != http.StatusUnauthorized && unauthRes.StatusCode != http.StatusForbidden {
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

	// 2. Empty state returns valid Tone IR with graceful empty card.
	emptyRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method:    http.MethodGet,
		Path:      "/mobile/summary",
		Principal: alice,
	})
	if err != nil {
		t.Fatalf("HandleHTTP empty: %v", err)
	}
	if emptyRes.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", emptyRes.StatusCode)
	}
	if _, err := extsdk.ValidateToneIRDocument(emptyRes.Body); err != nil {
		t.Fatalf("empty Tone IR invalid: %v\nbody=%s", err, string(emptyRes.Body))
	}
	if !strings.Contains(string(emptyRes.Body), "meetings_empty_state") {
		t.Fatalf("expected empty state card, got %s", string(emptyRes.Body))
	}

	// 3. Seed meetings across eng, finance (forbidden), and org-2 (cross-tenant).
	_, err = p.store.CreateMeeting(ctx, Meeting{
		OrgID:     "org-1",
		SpaceID:   "space-eng",
		SpaceSlug: "eng",
		Title:     "<script>alert(1)</script>Architecture Sync",
		Source:    SourceUpload,
		Status:    StatusUploaded,
		ActionItems: []ActionItem{
			{ID: "ai-1", Title: "Finalize contract", Status: "open", Done: false},
			{ID: "ai-2", Title: "Closed item", Status: "done", Done: true},
		},
		CreatedBy: "user-alice",
	})
	if err != nil {
		t.Fatalf("create eng meeting: %v", err)
	}
	_, err = p.store.CreateMeeting(ctx, Meeting{
		OrgID:     "org-1",
		SpaceID:   "space-finance",
		SpaceSlug: "finance",
		Title:     "CONFIDENTIAL_BOARD_AUDIT",
		Source:    SourceUpload,
		Status:    StatusReady,
		CreatedBy: "user-bob",
	})
	if err != nil {
		t.Fatalf("create finance meeting: %v", err)
	}
	_, err = p.store.CreateMeeting(ctx, Meeting{
		OrgID:     "org-2",
		SpaceID:   "space-eng-2",
		SpaceSlug: "eng",
		Title:     "OTHER_ORG_MEETING",
		Source:    SourceUpload,
		Status:    StatusReady,
		CreatedBy: "user-eve",
	})
	if err != nil {
		t.Fatalf("create other org meeting: %v", err)
	}

	// 4. Alice sees only eng meeting with XSS sanitized.
	res, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method:    http.MethodGet,
		Path:      "/mobile/summary",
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
	if !strings.Contains(bodyStr, "Architecture Sync") || !strings.Contains(bodyStr, "1 项待办") {
		t.Fatalf("expected authorized meeting and open action count, got %s", bodyStr)
	}
	for _, forbidden := range []string{"CONFIDENTIAL_BOARD_AUDIT", "OTHER_ORG_MEETING", "<script>"} {
		if strings.Contains(bodyStr, forbidden) {
			t.Fatalf("leaked forbidden token %q in meetings mobile summary: %s", forbidden, bodyStr)
		}
	}

	// 5. Unauthorized explicit space query must return 403.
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

	// 6. Tone IR v2 (?schema=v2) returns tone.blocks/v2 with declarative data_query + action_submit validated by extsdk.
	v2Res, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method:    http.MethodGet,
		Path:      "/mobile/summary",
		Query:     "schema=v2&space_slug=eng",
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
	for _, want := range []string{`"data_query"`, `"action_submit"`, `"/api/v1/ext/routes/workspace-meetings/meetings"`} {
		if !strings.Contains(v2Str, want) {
			t.Fatalf("expected Tone IR v2 to contain %s, got %s", want, v2Str)
		}
	}
}
