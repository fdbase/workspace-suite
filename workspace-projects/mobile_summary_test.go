package projects

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
)

func TestProjectsManifestMobileFallbackContract(t *testing.T) {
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
		if slot.Props["tone_ir_endpoint"] != "/api/v1/ext/routes/workspace-projects/mobile/summary" {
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

func TestProjectsMobileSummaryAuthEmptyAndRBAC(t *testing.T) {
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
	if !strings.Contains(string(emptyRes.Body), "projects_empty_state") {
		t.Fatalf("expected empty state card, got %s", string(emptyRes.Body))
	}

	// 3. Seed space-visible project, private project owned by Bob, cross-space project, cross-org project.
	engProj, err := p.store.CreateProject(ctx, Project{
		OrgID:      "org-1",
		SpaceSlug:  "eng",
		Slug:       "mobile-v2",
		Name:       "Mobile v2 Rollout javascript:alert(1)",
		Status:     StatusActive,
		Visibility: VisibilitySpace,
		OwnerID:    "user-alice",
	})
	if err != nil {
		t.Fatalf("create eng proj: %v", err)
	}
	_, err = p.store.ProposeMemory(ctx, ProjectMemory{
		OrgID:      "org-1",
		ProjectID:  engProj.ID,
		Kind:       MemoryKindDecision,
		Title:      "Zero WebView policy",
		ContentMD:  "Pure native L1 Tone IR only.",
		ProposedBy: "user-alice",
	})
	if err != nil {
		t.Fatalf("propose memory: %v", err)
	}

	_, err = p.store.CreateProject(ctx, Project{
		OrgID:      "org-1",
		SpaceSlug:  "eng",
		Slug:       "bob-secret",
		Name:       "BOB_PRIVATE_PROJECT",
		Status:     StatusActive,
		Visibility: VisibilityPrivate,
		OwnerID:    "user-bob",
	})
	if err != nil {
		t.Fatalf("create bob private proj: %v", err)
	}
	_, err = p.store.CreateProject(ctx, Project{
		OrgID:      "org-1",
		SpaceSlug:  "finance",
		Slug:       "fin-plan",
		Name:       "FINANCE_SPACE_PROJECT",
		Status:     StatusActive,
		Visibility: VisibilitySpace,
		OwnerID:    "user-bob",
	})
	if err != nil {
		t.Fatalf("create finance proj: %v", err)
	}
	_, err = p.store.CreateProject(ctx, Project{
		OrgID:      "org-2",
		SpaceSlug:  "eng",
		Slug:       "other-org-proj",
		Name:       "OTHER_ORG_PROJECT",
		Status:     StatusActive,
		Visibility: VisibilitySpace,
		OwnerID:    "user-eve",
	})
	if err != nil {
		t.Fatalf("create other org proj: %v", err)
	}

	// 4. Alice gets only engProj, with pending memory counted and XSS sanitized.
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
	if !strings.Contains(bodyStr, "Mobile v2 Rollout") {
		t.Fatalf("expected authorized project in summary, got %s", bodyStr)
	}
	for _, forbidden := range []string{"BOB_PRIVATE_PROJECT", "FINANCE_SPACE_PROJECT", "OTHER_ORG_PROJECT", "javascript:"} {
		if strings.Contains(bodyStr, forbidden) {
			t.Fatalf("leaked forbidden token %q in projects mobile summary: %s", forbidden, bodyStr)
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
	for _, want := range []string{`"data_query"`, `"action_submit"`, `"/api/v1/ext/routes/workspace-projects/projects"`} {
		if !strings.Contains(v2Str, want) {
			t.Fatalf("expected Tone IR v2 to contain %s, got %s", want, v2Str)
		}
	}
}
