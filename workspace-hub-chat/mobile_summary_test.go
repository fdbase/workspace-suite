package hubchat

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
)

func TestHubChatManifestMobileFallbackContract(t *testing.T) {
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
		if slot.Props["tone_ir_endpoint"] != "/api/v1/ext/routes/workspace-hub-chat/mobile/summary" {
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

func TestHubChatMobileSummaryAuthEmptyAndDEC20(t *testing.T) {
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
	if !strings.Contains(string(emptyRes.Body), "hub_chat_empty_state") {
		t.Fatalf("expected graceful empty card, got %s", string(emptyRes.Body))
	}

	// 3. Seed space channel, private DM without Alice, private DM with Alice, cross-space channel, cross-org channel.
	engChan, err := p.store.CreateConversation(ctx, Conversation{
		OrgID:      "org-1",
		SpaceSlug:  "eng",
		Slug:       "eng-general",
		Title:      "<svg onload=alert(1)>Engineering War Room",
		Kind:       "war_room",
		Visibility: "space",
		OwnerID:    "user-alice",
	}, nil)
	if err != nil {
		t.Fatalf("create eng channel: %v", err)
	}
	_, _ = p.store.AppendMessage(ctx, Message{
		ConversationID: engChan.ID,
		SenderType:     "user",
		SenderID:       "user-bob",
		ContentMD:      "hello team",
	})

	_, err = p.store.CreateConversation(ctx, Conversation{
		OrgID:      "org-1",
		SpaceSlug:  "eng",
		Slug:       "bob-private-dm",
		Title:      "BOB_SECRET_DM",
		Kind:       "dm",
		Visibility: "private",
		OwnerID:    "user-bob",
	}, []Participant{{SubjectType: "user", SubjectID: "user-bob", Role: "owner"}})
	if err != nil {
		t.Fatalf("create bob dm: %v", err)
	}

	_, err = p.store.CreateConversation(ctx, Conversation{
		OrgID:      "org-1",
		SpaceSlug:  "eng",
		Slug:       "alice-private-dm",
		Title:      "Alice Direct Sync",
		Kind:       "dm",
		Visibility: "private",
		OwnerID:    "user-alice",
	}, []Participant{{SubjectType: "user", SubjectID: "user-alice", Role: "owner"}})
	if err != nil {
		t.Fatalf("create alice dm: %v", err)
	}

	_, err = p.store.CreateConversation(ctx, Conversation{
		OrgID:      "org-1",
		SpaceSlug:  "finance",
		Slug:       "fin-channel",
		Title:      "FINANCE_ONLY_CHANNEL",
		Kind:       "channel",
		Visibility: "space",
		OwnerID:    "user-bob",
	}, nil)
	if err != nil {
		t.Fatalf("create finance channel: %v", err)
	}

	_, err = p.store.CreateConversation(ctx, Conversation{
		OrgID:      "org-2",
		SpaceSlug:  "eng",
		Slug:       "other-org-chan",
		Title:      "OTHER_ORG_CHANNEL",
		Kind:       "channel",
		Visibility: "space",
		OwnerID:    "user-eve",
	}, nil)
	if err != nil {
		t.Fatalf("create other org channel: %v", err)
	}

	// 4. Alice gets eng space channel + her own private DM; zero leaks from Bob DM, finance, or org-2.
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
	if !strings.Contains(bodyStr, "Engineering War Room") || !strings.Contains(bodyStr, "Alice Direct Sync") {
		t.Fatalf("expected authorized channels in summary, got %s", bodyStr)
	}
	for _, forbidden := range []string{"BOB_SECRET_DM", "FINANCE_ONLY_CHANNEL", "OTHER_ORG_CHANNEL", "<svg"} {
		if strings.Contains(bodyStr, forbidden) {
			t.Fatalf("leaked forbidden token %q in hub-chat mobile summary: %s", forbidden, bodyStr)
		}
	}

	// 5. Public channel principal (DECISIONS #20) must NEVER see private DMs.
	pubPrincipal := extsdk.DerivePublicChannelPrincipal(alice, "eng", nil)
	pubRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method:    http.MethodGet,
		Path:      "/mobile/summary",
		Principal: pubPrincipal,
	})
	if err != nil {
		t.Fatalf("HandleHTTP public principal: %v", err)
	}
	if pubRes.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for public principal, got %d (%s)", pubRes.StatusCode, string(pubRes.Body))
	}
	if _, err := extsdk.ValidateToneIRDocument(pubRes.Body); err != nil {
		t.Fatalf("public Tone IR invalid: %v", err)
	}
	if strings.Contains(string(pubRes.Body), "Alice Direct Sync") || strings.Contains(string(pubRes.Body), "BOB_SECRET_DM") {
		t.Fatalf("DECISIONS #20 violation: public principal saw private DM: %s", string(pubRes.Body))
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

	// 7. Tone IR v2 (?schema=v2) returns tone.blocks/v2 with declarative data_query + action_submit validated by extsdk.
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
	for _, want := range []string{`"data_query"`, `"action_submit"`, `"/api/v1/ext/routes/workspace-hub-chat/conversations"`} {
		if !strings.Contains(v2Str, want) {
			t.Fatalf("expected Tone IR v2 to contain %s, got %s", want, v2Str)
		}
	}
}
