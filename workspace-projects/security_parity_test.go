package projects

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

type stubInterfaceQuerier struct {
	lastSpaceID   string
	lastSpaceSlug string
	lastQuery     OntologyInterfaceQuery
	items         []OntologyInterfaceItem
	err           error
}

func (s *stubInterfaceQuerier) QueryInterface(
	_ context.Context,
	spaceID, spaceSlug string,
	_ extsdk.Principal,
	query OntologyInterfaceQuery,
) ([]OntologyInterfaceItem, error) {
	s.lastSpaceID = spaceID
	s.lastSpaceSlug = spaceSlug
	s.lastQuery = query
	if s.err != nil {
		return nil, s.err
	}
	return s.items, nil
}

func TestRBACViewerEscalationAndRoleMatrix(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	alice := extsdk.Principal{UserID: "u-alice", OrgID: "org-1", Role: extsdk.RoleMember, SpaceRoles: map[string]string{"sp-1": "write"}}
	bob := extsdk.Principal{UserID: "u-bob", OrgID: "org-1", Role: extsdk.RoleMember, SpaceRoles: map[string]string{"sp-1": "write"}}
	charlie := extsdk.Principal{UserID: "u-charlie", OrgID: "org-1", Role: extsdk.RoleMember, SpaceRoles: map[string]string{"sp-1": "write"}}

	proj, err := p.Store().CreateProject(ctx, Project{
		OrgID:      "org-1",
		SpaceID:    "sp-1",
		SpaceSlug:  "eng",
		Name:       "Private Core",
		BriefMD:    "Confidential roadmap",
		Visibility: VisibilityPrivate,
		OwnerID:    alice.UserID,
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if _, err := p.Store().UpsertMember(ctx, ProjectMember{ProjectID: proj.ID, UserID: bob.UserID, Role: MemberRoleEditor, AddedBy: alice.UserID}); err != nil {
		t.Fatalf("add editor Bob: %v", err)
	}
	if _, err := p.Store().UpsertMember(ctx, ProjectMember{ProjectID: proj.ID, UserID: charlie.UserID, Role: MemberRoleViewer, AddedBy: alice.UserID}); err != nil {
		t.Fatalf("add viewer Charlie: %v", err)
	}
	mem, err := p.Store().ProposeMemory(ctx, ProjectMemory{
		ProjectID:  proj.ID,
		Kind:       MemoryKindDecision,
		Title:      "Zero Trust Policy",
		ContentMD:  "Enforce owner/editor/viewer RBAC.",
		ProposedBy: alice.UserID,
	})
	if err != nil {
		t.Fatalf("ProposeMemory: %v", err)
	}
	link, err := p.Store().AddLink(ctx, ProjectLink{
		ProjectID: proj.ID,
		TargetURI: "fdb://eng/kb/doc/policy",
		Relation:  RelationSource,
		AddedBy:   alice.UserID,
	})
	if err != nil {
		t.Fatalf("AddLink: %v", err)
	}

	// 1. Viewer CAN read project, members, links, memory, diff, and context-pack.
	for _, path := range []string{
		"/projects/" + proj.ID,
		"/projects/" + proj.ID + "/members",
		"/projects/" + proj.ID + "/links",
		"/projects/" + proj.ID + "/memory",
		"/projects/" + proj.ID + "/memory/" + mem.ID + "/diff",
		"/projects/" + proj.ID + "/context-pack",
	} {
		res, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: charlie, Method: http.MethodGet, Path: path})
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("viewer GET %s expected 200, got err=%v res=%+v", path, err, res)
		}
	}

	// 2. Viewer CANNOT escalate to owner, mutate links/memories/project, or approve/reject.
	viewerBlocked := []wireclient.HTTPInvokeParams{
		{Principal: charlie, Method: http.MethodPost, Path: "/projects/" + proj.ID + "/members", Body: json.RawMessage(`{"user_id":"u-charlie","role":"owner"}`)},
		{Principal: charlie, Method: http.MethodDelete, Path: "/projects/" + proj.ID + "/members/" + bob.UserID},
		{Principal: charlie, Method: http.MethodPost, Path: "/projects/" + proj.ID + "/memory", Body: json.RawMessage(`{"title":"Sneak","content_md":"bad"}`)},
		{Principal: charlie, Method: http.MethodPost, Path: "/projects/" + proj.ID + "/memory/" + mem.ID + "/approve"},
		{Principal: charlie, Method: http.MethodPost, Path: "/projects/" + proj.ID + "/memory/" + mem.ID + "/reject"},
		{Principal: charlie, Method: http.MethodPost, Path: "/projects/" + proj.ID + "/memory/" + mem.ID + "/archive"},
		{Principal: charlie, Method: http.MethodPatch, Path: "/projects/" + proj.ID + "/memory/" + mem.ID, Body: json.RawMessage(`{"expires_at":null}`)},
		{Principal: charlie, Method: http.MethodPost, Path: "/projects/" + proj.ID + "/links", Body: json.RawMessage(`{"target_uri":"fdb://eng/kb/doc/x"}`)},
		{Principal: charlie, Method: http.MethodPatch, Path: "/projects/" + proj.ID + "/links/" + link.ID, Body: json.RawMessage(`{"pinned":true}`)},
		{Principal: charlie, Method: http.MethodDelete, Path: "/projects/" + proj.ID + "/links/" + link.ID},
		{Principal: charlie, Method: http.MethodPatch, Path: "/projects/" + proj.ID, Body: json.RawMessage(`{"name":"Hijacked"}`)},
		{Principal: charlie, Method: http.MethodDelete, Path: "/projects/" + proj.ID},
	}
	for _, tc := range viewerBlocked {
		res, err := p.HandleHTTP(ctx, tc)
		if err != nil {
			t.Fatalf("viewer %s %s unexpected err: %v", tc.Method, tc.Path, err)
		}
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("PRIVILEGE ESCALATION: viewer %s %s returned HTTP %d, want 403", tc.Method, tc.Path, res.StatusCode)
		}
	}

	// Viewer tool escalation attempt must fail.
	toolRes, err := p.ExecuteTool(ctx, extsdk.ToolInvocation{
		ToolName:  ToolAddMember,
		Principal: charlie,
		Arguments: json.RawMessage(`{"project_id":"` + proj.ID + `","user_id":"u-charlie","role":"owner"}`),
	})
	if err != nil || !toolRes.IsError {
		t.Fatalf("PRIVILEGE ESCALATION: viewer ToolAddMember succeeded: err=%v res=%+v", err, toolRes)
	}

	// 3. Editor CAN approve another user's memory & update brief, CANNOT manage members, change visibility, or delete project.
	editorBlocked := []wireclient.HTTPInvokeParams{
		{Principal: bob, Method: http.MethodPost, Path: "/projects/" + proj.ID + "/members", Body: json.RawMessage(`{"user_id":"u-bob","role":"owner"}`)},
		{Principal: bob, Method: http.MethodDelete, Path: "/projects/" + proj.ID + "/members/" + charlie.UserID},
		{Principal: bob, Method: http.MethodPatch, Path: "/projects/" + proj.ID, Body: json.RawMessage(`{"visibility":"space"}`)},
		{Principal: bob, Method: http.MethodDelete, Path: "/projects/" + proj.ID},
	}
	for _, tc := range editorBlocked {
		res, err := p.HandleHTTP(ctx, tc)
		if err != nil {
			t.Fatalf("editor %s %s unexpected err: %v", tc.Method, tc.Path, err)
		}
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("PRIVILEGE ESCALATION: editor %s %s returned HTTP %d, want 403", tc.Method, tc.Path, res.StatusCode)
		}
	}

	// Editor CAN approve Alice's proposal (non-self-approval).
	approveRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: bob,
		Method:    http.MethodPost,
		Path:      "/projects/" + proj.ID + "/memory/" + mem.ID + "/approve",
	})
	if err != nil || approveRes.StatusCode != http.StatusOK {
		t.Fatalf("expected editor Bob to approve Alice's memory, got err=%v res=%+v", err, approveRes)
	}

	// 4. Last owner of a private project cannot be demoted or removed (409 Conflict).
	demoteRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: alice,
		Method:    http.MethodPost,
		Path:      "/projects/" + proj.ID + "/members",
		Body:      json.RawMessage(`{"user_id":"u-alice","role":"editor"}`),
	})
	if demoteRes.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 Conflict demoting last private owner, got %d", demoteRes.StatusCode)
	}
	remRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: alice,
		Method:    http.MethodDelete,
		Path:      "/projects/" + proj.ID + "/members/" + alice.UserID,
	})
	if remRes.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 Conflict removing last private owner, got %d", remRes.StatusCode)
	}

	// 5. Space-visible project: non-owner regular member cannot escalate themselves to owner.
	spaceProj, err := p.Store().CreateProject(ctx, Project{
		OrgID:      "org-1",
		SpaceID:    "sp-1",
		SpaceSlug:  "eng",
		Name:       "Shared Space Project",
		Visibility: VisibilitySpace,
		OwnerID:    alice.UserID,
	})
	if err != nil {
		t.Fatalf("CreateProject space: %v", err)
	}
	escRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: bob,
		Method:    http.MethodPost,
		Path:      "/projects/" + spaceProj.ID + "/members",
		Body:      json.RawMessage(`{"user_id":"u-bob","role":"owner"}`),
	})
	if escRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 blocking non-owner escalation on space project, got %d", escRes.StatusCode)
	}
}

func TestCrossTenantSpaceACLAndPublicChannelDowngrade(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	alice := extsdk.Principal{UserID: "u-alice", OrgID: "org-1", Role: extsdk.RoleOwner, SpaceRoles: map[string]string{"sp-eng": "admin"}}
	otherTenant := extsdk.Principal{UserID: "u-eve", OrgID: "org-2", Role: extsdk.RoleOwner, SpaceRoles: map[string]string{"sp-eng": "admin"}}
	otherSpace := extsdk.Principal{UserID: "u-fin", OrgID: "org-1", Role: extsdk.RoleMember, SpaceRoles: map[string]string{"sp-fin": "write"}}
	spaceReadOnly := extsdk.Principal{UserID: "u-ro", OrgID: "org-1", Role: extsdk.RoleMember, SpaceRoles: map[string]string{"sp-eng": "read"}}

	spaceProj, err := p.Store().CreateProject(ctx, Project{
		OrgID:      "org-1",
		SpaceID:    "sp-eng",
		SpaceSlug:  "eng",
		Name:       "Space Visible Engine",
		BriefMD:    "Public inside eng space only.",
		Visibility: VisibilitySpace,
		OwnerID:    alice.UserID,
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	privProj, err := p.Store().CreateProject(ctx, Project{
		OrgID:      "org-1",
		SpaceID:    "sp-eng",
		SpaceSlug:  "eng",
		Name:       "Secret Engine",
		Visibility: VisibilityPrivate,
		OwnerID:    alice.UserID,
	})
	if err != nil {
		t.Fatalf("CreateProject private: %v", err)
	}
	// Mount both a same-space link and a cross-space link on spaceProj.
	_, _ = p.Store().AddLink(ctx, ProjectLink{ProjectID: spaceProj.ID, TargetURI: "fdb://eng/kb/doc/public-spec", Relation: RelationSource, Pinned: true})
	_, _ = p.Store().AddLink(ctx, ProjectLink{ProjectID: spaceProj.ID, TargetURI: "fdb://hr/kb/doc/salaries", Relation: RelationSource, Pinned: true})

	// Cross-tenant attacker CANNOT read space-visible project, search it, resolve it, or create inside org-1.
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: otherTenant, Method: http.MethodGet, Path: "/projects/" + spaceProj.ID}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("CROSS-TENANT IDOR: org-2 read org-1 space project (HTTP %d)", res.StatusCode)
	}
	if sr, err := p.Search(ctx, otherTenant, extsdk.SearchQuery{Query: "Engine"}); err != nil || len(sr.Hits) != 0 {
		t.Fatalf("CROSS-TENANT SEARCH LEAK: err=%v hits=%+v", err, sr)
	}
	if _, err := p.ResolveResource(ctx, otherTenant, ProjectURI("eng", spaceProj.ID)); !errors.Is(err, ErrForbidden) {
		t.Fatalf("CROSS-TENANT RESOLVE LEAK: got %v", err)
	}
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: otherTenant,
		Method:    http.MethodPost,
		Path:      "/projects",
		Body:      json.RawMessage(`{"org_id":"org-1","space_id":"sp-eng","space_slug":"eng","name":"Spoofed"}`),
	}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-tenant project creation, got %d", res.StatusCode)
	}

	// Cross-space principal (only has sp-fin) CANNOT read sp-eng space project.
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: otherSpace, Method: http.MethodGet, Path: "/projects/" + spaceProj.ID}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("CROSS-SPACE IDOR: sp-fin caller read sp-eng space project (HTTP %d)", res.StatusCode)
	}

	// Space read-only caller CAN read, CANNOT mutate.
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: spaceReadOnly, Method: http.MethodGet, Path: "/projects/" + spaceProj.ID}); res.StatusCode != http.StatusOK {
		t.Fatalf("expected space read-only user to read space project, got %d", res.StatusCode)
	}
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: spaceReadOnly,
		Method:    http.MethodPost,
		Path:      "/projects/" + spaceProj.ID + "/memory",
		Body:      json.RawMessage(`{"title":"Write attempt","content_md":"nope"}`),
	}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for space read-only mutation, got %d", res.StatusCode)
	}

	// DECISIONS #20 / L2-06: public channel downgraded principal (from org owner Alice!).
	pubPrincipal := extsdk.DerivePublicChannelPrincipal(alice, "sp-eng", nil)
	pubPrincipal.SpaceSlug = "eng"

	// Public channel CAN read space-visible project, CANNOT read private project, CANNOT mutate.
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: pubPrincipal, Method: http.MethodGet, Path: "/projects/" + privProj.ID}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("PUBLIC CHANNEL LEAK: channel_public read private project (HTTP %d)", res.StatusCode)
	}
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: pubPrincipal,
		Method:    http.MethodPost,
		Path:      "/projects/" + spaceProj.ID + "/memory",
		Body:      json.RawMessage(`{"title":"Bot inject","content_md":"bad"}`),
	}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("PUBLIC CHANNEL WRITE: expected 403, got %d", res.StatusCode)
	}

	// ContextPack for channel_public MUST strip cross-space fdb://hr/... link!
	pack, err := p.BuildContextPack(ctx, pubPrincipal, spaceProj.ID, 8192)
	if err != nil {
		t.Fatalf("channel_public BuildContextPack failed: %v", err)
	}
	for _, sec := range pack.Sections {
		if sec.Key == SectionSources {
			for _, it := range sec.Items {
				if strings.Contains(it.Citation, "fdb://hr/") {
					t.Fatalf("ACL LEAK: cross-space source %q leaked to channel_public", it.Citation)
				}
			}
			if len(sec.Items) != 1 || sec.Items[0].Citation != "fdb://eng/kb/doc/public-spec" {
				t.Fatalf("expected only same-space source for channel_public, got %+v", sec.Items)
			}
		}
	}
}

func TestApproveMemorySelfApprovalAndStateTransitionGuards(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	alice := extsdk.Principal{UserID: "u-alice", OrgID: "org-1", Role: extsdk.RoleOwner}
	bob := extsdk.Principal{UserID: "u-bob", OrgID: "org-1", Role: extsdk.RoleMember}
	agentBob := extsdk.Principal{UserID: "u-bob", OrgID: "org-1", Role: extsdk.RoleMember, Attrs: map[string]any{"auth_method": "run_token"}}

	proj, err := p.Store().CreateProject(ctx, Project{
		OrgID:      "org-1",
		SpaceID:    "sp-1",
		SpaceSlug:  "eng",
		Name:       "Memory Governance",
		Visibility: VisibilitySpace,
		OwnerID:    alice.UserID,
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	// Alice proposes memory while attempting to spoof proposed_by="u-someone-else".
	propRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: alice,
		Method:    http.MethodPost,
		Path:      "/projects/" + proj.ID + "/memory",
		Body:      json.RawMessage(`{"kind":"decision","title":"No Self Approval","content_md":"Must require second reviewer.","proposed_by":"u-someone-else"}`),
	})
	if err != nil || propRes.StatusCode != http.StatusCreated {
		t.Fatalf("propose memory failed: err=%v res=%+v", err, propRes)
	}
	var mem ProjectMemory
	_ = json.Unmarshal(propRes.Body, &mem)
	if mem.ProposedBy != alice.UserID {
		t.Fatalf("SPOOFING BUG: expected ProposedBy forced to %q, got %q", alice.UserID, mem.ProposedBy)
	}

	// Alice attempts self-approval via HTTP and Tool -> MUST be 403 / IsError!
	selfRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: alice,
		Method:    http.MethodPost,
		Path:      "/projects/" + proj.ID + "/memory/" + mem.ID + "/approve",
	})
	if selfRes.StatusCode != http.StatusForbidden {
		t.Fatalf("SELF-APPROVAL BYPASS: HTTP returned %d, want 403", selfRes.StatusCode)
	}
	selfTool, _ := p.ExecuteTool(ctx, extsdk.ToolInvocation{
		ToolName:  ToolApproveMemory,
		Principal: alice,
		Arguments: json.RawMessage(`{"project_id":"` + proj.ID + `","memory_id":"` + mem.ID + `"}`),
	})
	if !selfTool.IsError {
		t.Fatalf("SELF-APPROVAL BYPASS: tool succeeded")
	}

	// Autonomous agent run_token CANNOT approve even another user's memory -> 403!
	agentRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: agentBob,
		Method:    http.MethodPost,
		Path:      "/projects/" + proj.ID + "/memory/" + mem.ID + "/approve",
	})
	if agentRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for autonomous agent run_token approving memory, got %d", agentRes.StatusCode)
	}

	// Human Bob approves Alice's proposal -> 200 OK.
	okRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: bob,
		Method:    http.MethodPost,
		Path:      "/projects/" + proj.ID + "/memory/" + mem.ID + "/approve",
	})
	if okRes.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for Bob approving Alice's memory, got %d (%s)", okRes.StatusCode, string(okRes.Body))
	}

	// Re-approving an already-active memory MUST fail with 409 Conflict (status != proposed).
	reApproveRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: bob,
		Method:    http.MethodPost,
		Path:      "/projects/" + proj.ID + "/memory/" + mem.ID + "/approve",
	})
	if reApproveRes.StatusCode != http.StatusConflict {
		t.Fatalf("STATE TRANSITION BUG: re-approving active memory returned %d, want 409", reApproveRes.StatusCode)
	}

	// Rejecting an already-active memory MUST fail with 409 Conflict.
	rejActiveRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: bob,
		Method:    http.MethodPost,
		Path:      "/projects/" + proj.ID + "/memory/" + mem.ID + "/reject",
	})
	if rejActiveRes.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 rejecting active memory, got %d", rejActiveRes.StatusCode)
	}

	// Expired proposal cannot be approved -> 409 Conflict.
	past := time.Now().UTC().Add(-time.Hour)
	expMem, err := p.Store().ProposeMemory(ctx, ProjectMemory{
		ProjectID:  proj.ID,
		Kind:       MemoryKindFact,
		Title:      "Expired Proposal",
		ContentMD:  "Already stale before approval.",
		ProposedBy: alice.UserID,
		ExpiresAt:  &past,
	})
	if err != nil {
		t.Fatalf("ProposeMemory expired: %v", err)
	}
	if _, err := p.Store().ApproveMemory(ctx, proj.ID, expMem.ID, bob.UserID); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("expected ErrInvalidState approving expired proposal, got %v", err)
	}
}

func TestSevenSectionContextPackExtPMParityAndWireContextProvider(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	querier := &stubInterfaceQuerier{
		items: []OntologyInterfaceItem{
			{
				URI:         "fdb://eng/ontology/work_item/pm:wi-1",
				Namespace:   "pm",
				ObjectType:  "work_item",
				ID:          "wi-1",
				Title:       "Harden sidecar RBAC",
				BackingKind: string(extsdk.BackingKindWireProvider),
				Properties: map[string]any{
					"item_key":        "ENG-101",
					"status_category": "blocked",
					"priority":        "P0",
					"due_date":        "2026-12-30",
					"source_system":   "ext-pm",
				},
				UpdatedAt: &now,
			},
		},
	}

	p, err := NewPlugin(Config{
		InterfaceQuerier: querier,
		SourceACLChecker: func(_ context.Context, _ extsdk.Principal, _ *Project, uri string) bool {
			return !strings.Contains(uri, "secret-acl-denied")
		},
		SessionFetcher: func(_ context.Context, _ extsdk.Principal, _ *Project, _ int, _ int) ([]SessionSummary, error) {
			return []SessionSummary{
				{ID: "sess-1", Title: "Architecture Sync", SummaryText: "Agreed on 7-section ContextPack IR.", MemoryVersion: 1},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	alice := extsdk.Principal{UserID: "u-alice", OrgID: "org-1", Role: extsdk.RoleOwner, SpaceRoles: map[string]string{"sp-eng": "admin"}}
	bob := extsdk.Principal{UserID: "u-bob", OrgID: "org-1", Role: extsdk.RoleMember, SpaceRoles: map[string]string{"sp-eng": "write"}}

	proj, err := p.Store().CreateProject(ctx, Project{
		OrgID:      "org-1",
		SpaceID:    "sp-eng",
		SpaceSlug:  "eng",
		Name:       "Orion Core",
		BriefMD:    "Project cognition & governed white-box memory.",
		Visibility: VisibilitySpace,
		OwnerID:    alice.UserID,
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	// Seed memories across all 4 memory-backed sections + an expired memory that must be excluded.
	seeds := []ProjectMemory{
		{ProjectID: proj.ID, Kind: MemoryKindDecision, Authority: AuthorityHuman, Title: "D1", ContentMD: "Use isolated app_workspace_projects schema.", ProposedBy: bob.UserID},
		{ProjectID: proj.ID, Kind: MemoryKindConstraint, Authority: AuthorityHuman, Title: "C1", ContentMD: "Zero physical FKs to public schema.", ProposedBy: bob.UserID},
		{ProjectID: proj.ID, Kind: MemoryKindGlossary, Authority: AuthorityAgent, Title: "G1", ContentMD: "OSP = Object Security Policy.", ProposedBy: bob.UserID},
		{ProjectID: proj.ID, Kind: MemoryKindOpenQuestion, Authority: AuthorityAgent, Title: "Q1", ContentMD: "Should stale TTL default to 30 days?", ProposedBy: bob.UserID},
	}
	for _, m := range seeds {
		prop, err := p.Store().ProposeMemory(ctx, m)
		if err != nil {
			t.Fatalf("ProposeMemory %s: %v", m.Title, err)
		}
		if _, err := p.Store().ApproveMemory(ctx, proj.ID, prop.ID, alice.UserID); err != nil {
			t.Fatalf("ApproveMemory %s: %v", m.Title, err)
		}
	}
	// Active memory that subsequently expires must NOT appear in ContextPack.
	expProp, _ := p.Store().ProposeMemory(ctx, ProjectMemory{ProjectID: proj.ID, Kind: MemoryKindFact, Title: "Expired Fact", ContentMD: "Do not include", ProposedBy: bob.UserID})
	expAct, _ := p.Store().ApproveMemory(ctx, proj.ID, expProp.ID, alice.UserID)
	past := time.Now().UTC().Add(-time.Minute)
	_, _ = p.Store().UpdateMemoryExpiry(ctx, proj.ID, expAct.ID, &past)

	// Links: allowed source, ACL-denied source, and task link.
	_, _ = p.Store().AddLink(ctx, ProjectLink{ProjectID: proj.ID, TargetURI: "fdb://eng/kb/doc/allowed-spec", Relation: RelationSource, Pinned: true, Note: "Core spec"})
	_, _ = p.Store().AddLink(ctx, ProjectLink{ProjectID: proj.ID, TargetURI: "fdb://eng/kb/doc/secret-acl-denied", Relation: RelationSource, Pinned: true})
	_, _ = p.Store().AddLink(ctx, ProjectLink{ProjectID: proj.ID, TargetURI: "fdb://eng/ext:ext-pm/item/42", Relation: RelationTask, Note: "Follow up on rollout"})

	// Assemble 7-section ContextPack twice -> identical deterministic PackHash.
	in := AssembleContextPackInput{
		ProjectID:    proj.ID,
		Query:        "security",
		BudgetTokens: 8192,
		L1Invariants: []string{"L1: Never bypass approval gate."},
		Principal:    bob,
	}
	pack1, err := p.AssembleContextPack(ctx, in)
	if err != nil {
		t.Fatalf("AssembleContextPack #1: %v", err)
	}
	pack2, err := p.AssembleContextPack(ctx, in)
	if err != nil {
		t.Fatalf("AssembleContextPack #2: %v", err)
	}
	if pack1.Manifest.PackHash == "" || pack1.Manifest.PackHash != pack2.Manifest.PackHash {
		t.Fatalf("expected deterministic PackHash: %q vs %q", pack1.Manifest.PackHash, pack2.Manifest.PackHash)
	}
	if len(pack1.Sections) != 7 {
		t.Fatalf("expected 7 canonical sections, got %d", len(pack1.Sections))
	}
	secByKey := map[string]ContextSection{}
	for i, key := range OrderedContextSections {
		if pack1.Sections[i].Key != key {
			t.Fatalf("section[%d] expected %q, got %q", i, key, pack1.Sections[i].Key)
		}
		secByKey[key] = pack1.Sections[i]
	}

	if len(secByKey[SectionBrief].Items) != 1 {
		t.Fatalf("expected 1 brief item, got %+v", secByKey[SectionBrief].Items)
	}
	if len(secByKey[SectionDecisions].Items) != 1 || len(secByKey[SectionConstraints].Items) != 1 {
		t.Fatalf("expected decisions & constraints populated: dec=%d con=%d", len(secByKey[SectionDecisions].Items), len(secByKey[SectionConstraints].Items))
	}
	// Glossary must NOT include expired fact.
	if len(secByKey[SectionGlossary].Items) != 1 || secByKey[SectionGlossary].Items[0].Title != "G1" {
		t.Fatalf("expected only non-expired glossary item G1, got %+v", secByKey[SectionGlossary].Items)
	}
	// Sources must filter out ACL-denied link.
	if len(secByKey[SectionSources].Items) != 1 || secByKey[SectionSources].Items[0].Citation != "fdb://eng/kb/doc/allowed-spec" {
		t.Fatalf("expected ACL-filtered sources, got %+v", secByKey[SectionSources].Items)
	}
	// Sessions populated.
	if len(secByKey[SectionSessions].Items) != 1 {
		t.Fatalf("expected 1 session summary, got %+v", secByKey[SectionSessions].Items)
	}
	// Tasks must include open_question + task_link + ext-pm work_item (ENG-101)!
	if len(secByKey[SectionTasks].Items) != 3 {
		t.Fatalf("expected 3 Section 7 tasks (open_question + task_link + ext-pm work_item), got %+v", secByKey[SectionTasks].Items)
	}
	foundExtPM := false
	for _, it := range secByKey[SectionTasks].Items {
		if strings.Contains(it.Title, "ENG-101") && it.Pinned {
			foundExtPM = true
		}
	}
	if !foundExtPM {
		t.Fatalf("expected pinned ENG-101 work_item from ext-pm in Section 7, got %+v", secByKey[SectionTasks].Items)
	}
	if querier.lastQuery.Interface != DefaultWorkItemInterface || len(querier.lastQuery.Filters) != 1 || querier.lastQuery.Filters[0].Value != ProjectURI("eng", proj.ID) {
		t.Fatalf("unexpected QueryInterface call: %+v", querier.lastQuery)
	}

	// Tight budget test: L1 invariants preserved verbatim, total tokens <= budget (or >= L1 only), valid UTF-8 CJK truncation.
	tight, err := p.AssembleContextPack(ctx, AssembleContextPackInput{
		ProjectID:    proj.ID,
		BudgetTokens: 25,
		L1Invariants: []string{"L1: Never bypass approval gate."},
		Principal:    bob,
	})
	if err != nil {
		t.Fatalf("tight AssembleContextPack: %v", err)
	}
	if len(tight.L1Invariants) != 1 || tight.L1Invariants[0] != "L1: Never bypass approval gate." {
		t.Fatalf("L1 invariant was modified or dropped: %+v", tight.L1Invariants)
	}
	if tight.TotalTokens > 25 {
		t.Fatalf("expected TotalTokens <= 25, got %d", tight.TotalTokens)
	}
	if cjk := TruncateToTokens("协作项目上下文包安全隔离与白盒记忆演进测试文本", 5); !utf8.ValidString(cjk) || EstimateTokens(cjk) > 5 {
		t.Fatalf("invalid CJK truncation: %q (%d tokens)", cjk, EstimateTokens(cjk))
	}

	// Graceful degradation when ext-pm querier errors.
	querier.err = errors.New("ext-pm offline")
	degraded, err := p.AssembleContextPack(ctx, in)
	if err != nil {
		t.Fatalf("expected graceful degradation on querier error, got %v", err)
	}
	if len(degraded.Sections[6].Items) != 2 {
		t.Fatalf("expected 2 non-ext-pm tasks on graceful degradation, got %d", len(degraded.Sections[6].Items))
	}
	querier.err = nil

	// fdb.context.provider wire callback (context.build & context.provide).
	rawParams, _ := json.Marshal(map[string]any{
		"principal":    bob,
		"uris":         []string{ProjectURI("eng", proj.ID)},
		"token_budget": 4096,
	})
	wireRaw, err := p.handleContextWireRPC(ctx, rawParams)
	if err != nil {
		t.Fatalf("handleContextWireRPC: %v", err)
	}
	var wireRes ContextBuildWireResult
	if err := json.Unmarshal(wireRaw, &wireRes); err != nil {
		t.Fatalf("unmarshal ContextBuildWireResult: %v", err)
	}
	if wireRes.Provider != DefaultSlug || len(wireRes.Items) == 0 || wireRes.TotalTokens <= 0 {
		t.Fatalf("unexpected context.build wire result: %+v", wireRes)
	}

	// Unauthorized caller via BuildContext receives 0 items.
	otherOrg := extsdk.Principal{UserID: "u-eve", OrgID: "org-999", Role: extsdk.RoleOwner}
	if items, err := p.BuildContext(ctx, extsdk.ContextRequest{Principal: otherOrg, URIs: []string{ProjectURI("eng", proj.ID)}}); err != nil || len(items) != 0 {
		t.Fatalf("expected 0 items for unauthorized BuildContext caller, got err=%v items=%+v", err, items)
	}

	// HTTPInterfaceQuerier integration & SSRF guard.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/ontology/spaces/eng/interfaces/work_item/query" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": []OntologyInterfaceItem{
				{ID: "http-wi-1", Namespace: "pm", ObjectType: "work_item", Title: "HTTP Queried Item", Properties: map[string]any{"item_key": "PM-7", "priority": "P0"}},
			},
		})
	}))
	defer srv.Close()

	hq := &HTTPInterfaceQuerier{BaseURL: srv.URL, Token: "tok-1"}
	gotItems, err := hq.QueryInterface(ctx, "sp-eng", "eng", bob, OntologyInterfaceQuery{Interface: "work_item", Limit: 5})
	if err != nil || len(gotItems) != 1 || gotItems[0].ID != "http-wi-1" {
		t.Fatalf("HTTPInterfaceQuerier failed: err=%v items=%+v", err, gotItems)
	}
	ssrfQ := &HTTPInterfaceQuerier{BaseURL: "http://169.254.169.254"}
	if _, err := ssrfQ.QueryInterface(ctx, "sp-eng", "eng", bob, OntologyInterfaceQuery{Interface: "work_item"}); err == nil {
		t.Fatalf("expected SSRF metadata URL to be rejected")
	}
}

func TestFullGovernanceCRUDAndMemoryDiff(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	alice := extsdk.Principal{UserID: "u-alice", OrgID: "org-1", Role: extsdk.RoleOwner}
	bob := extsdk.Principal{UserID: "u-bob", OrgID: "org-1", Role: extsdk.RoleMember}

	// Create via HTTP
	createRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: alice,
		Method:    http.MethodPost,
		Path:      "/projects",
		Body:      json.RawMessage(`{"space_id":"sp-1","space_slug":"eng","name":"Gov Project","brief_md":"v1 brief","visibility":"space"}`),
	})
	if createRes.StatusCode != http.StatusCreated {
		t.Fatalf("POST /projects: %d %s", createRes.StatusCode, string(createRes.Body))
	}
	var proj Project
	_ = json.Unmarshal(createRes.Body, &proj)

	// Update project (name, status, visibility -> private)
	updRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: alice,
		Method:    http.MethodPatch,
		Path:      "/projects/" + proj.ID,
		Body:      json.RawMessage(`{"name":"Gov Project v2","status":"paused","visibility":"private"}`),
	})
	if updRes.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /projects: %d %s", updRes.StatusCode, string(updRes.Body))
	}

	// Add Bob as editor, then remove Bob later.
	_, _ = p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: alice,
		Method:    http.MethodPost,
		Path:      "/projects/" + proj.ID + "/members",
		Body:      json.RawMessage(`{"user_id":"u-bob","role":"editor"}`),
	})

	// Link CRUD: add -> patch -> delete
	addL, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: bob,
		Method:    http.MethodPost,
		Path:      "/projects/" + proj.ID + "/links",
		Body:      json.RawMessage(`{"target_uri":"fdb://eng/kb/doc/v1","relation":"source","note":"initial"}`),
	})
	var link ProjectLink
	_ = json.Unmarshal(addL.Body, &link)
	patchL, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: bob,
		Method:    http.MethodPatch,
		Path:      "/projects/" + proj.ID + "/links/" + link.ID,
		Body:      json.RawMessage(`{"pinned":true,"note":"updated"}`),
	})
	if patchL.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /links: %d %s", patchL.StatusCode, string(patchL.Body))
	}
	delL, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: bob,
		Method:    http.MethodDelete,
		Path:      "/projects/" + proj.ID + "/links/" + link.ID,
	})
	if delL.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /links: %d %s", delL.StatusCode, string(delL.Body))
	}

	// Memory propose v1 -> approve -> propose v2 superseding v1 -> diff -> reject v3 -> archive v2 -> expiry
	m1, _ := p.Store().ProposeMemory(ctx, ProjectMemory{
		ProjectID:   proj.ID,
		Kind:        MemoryKindDecision,
		Title:       "Storage Engine",
		ContentMD:   "Line 1\nUse Postgres 16",
		SourceLinks: []string{"fdb://eng/kb/doc/v1"},
		ProposedBy:  bob.UserID,
	})
	_, _ = p.Store().ApproveMemory(ctx, proj.ID, m1.ID, alice.UserID)

	m2, _ := p.Store().ProposeMemory(ctx, ProjectMemory{
		ProjectID:    proj.ID,
		Kind:         MemoryKindDecision,
		Title:        "Storage Engine PG17",
		ContentMD:    "Line 1\nUse Postgres 17 with isolated schema",
		SourceLinks:  []string{"fdb://eng/kb/doc/v2"},
		SupersedesID: m1.ID,
		ProposedBy:   bob.UserID,
	})

	diffRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: alice,
		Method:    http.MethodGet,
		Path:      "/projects/" + proj.ID + "/memory/" + m2.ID + "/diff",
	})
	if diffRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /memory/diff: %d %s", diffRes.StatusCode, string(diffRes.Body))
	}
	var diff MemoryDiff
	_ = json.Unmarshal(diffRes.Body, &diff)
	if diff.FromMemoryID != m1.ID || diff.ToMemoryID != m2.ID || !diff.TitleChanged || len(diff.AddedSources) != 1 || len(diff.RemovedSources) != 1 || !strings.Contains(diff.UnifiedDiff, "+ Use Postgres 17") {
		t.Fatalf("unexpected memory diff: %+v", diff)
	}

	// Approve m2, update expiry, resolve memory URI, archive m2
	_, _ = p.Store().ApproveMemory(ctx, proj.ID, m2.ID, alice.UserID)
	future := time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)
	expRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: alice,
		Method:    http.MethodPatch,
		Path:      "/projects/" + proj.ID + "/memory/" + m2.ID,
		Body:      json.RawMessage(`{"expires_at":"` + future + `"}`),
	})
	if expRes.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /memory expiry: %d %s", expRes.StatusCode, string(expRes.Body))
	}
	if resolvedMem, err := p.ResolveResource(ctx, bob, MemoryURI("eng", m2.ID)); err != nil || resolvedMem.Kind != "memory" {
		t.Fatalf("ResolveResource memory failed: err=%v res=%+v", err, resolvedMem)
	}
	archRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: alice,
		Method:    http.MethodPost,
		Path:      "/projects/" + proj.ID + "/memory/" + m2.ID + "/archive",
	})
	if archRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /memory/archive: %d %s", archRes.StatusCode, string(archRes.Body))
	}

	// Propose m3 and reject it (memory_version must NOT change).
	beforeProj, _ := p.Store().GetProject(ctx, proj.ID)
	m3, _ := p.Store().ProposeMemory(ctx, ProjectMemory{ProjectID: proj.ID, Kind: MemoryKindFact, Title: "Bad Fact", ContentMD: "Reject me", ProposedBy: bob.UserID})
	rejRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: alice,
		Method:    http.MethodPost,
		Path:      "/projects/" + proj.ID + "/memory/" + m3.ID + "/reject",
	})
	if rejRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /memory/reject: %d %s", rejRes.StatusCode, string(rejRes.Body))
	}
	afterProj, _ := p.Store().GetProject(ctx, proj.ID)
	if afterProj.MemoryVersion != beforeProj.MemoryVersion {
		t.Fatalf("reject should not bump memory_version: before=%d after=%d", beforeProj.MemoryVersion, afterProj.MemoryVersion)
	}

	// Remove member Bob & delete project.
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: alice, Method: http.MethodDelete, Path: "/projects/" + proj.ID + "/members/" + bob.UserID}); res.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /members/bob: %d", res.StatusCode)
	}
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: alice, Method: http.MethodDelete, Path: "/projects/" + proj.ID}); res.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /projects: %d", res.StatusCode)
	}
	if _, err := p.Store().GetProject(ctx, proj.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after DELETE /projects, got %v", err)
	}
}

func TestSearchAuthBeforeLimitPreventsFalseEmptyPages(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	alice := extsdk.Principal{UserID: "u-alice", OrgID: "org-1", Role: extsdk.RoleOwner, SpaceRoles: map[string]string{"sp-1": "admin"}}
	bob := extsdk.Principal{UserID: "u-bob", OrgID: "org-1", Role: extsdk.RoleMember, SpaceRoles: map[string]string{"sp-1": "read"}}

	// Older space-visible project matching via active memory token.
	visibleProj, _ := p.Store().CreateProject(ctx, Project{
		OrgID:      "org-1",
		SpaceID:    "sp-1",
		SpaceSlug:  "eng",
		Name:       "Alpha Base",
		Visibility: VisibilitySpace,
		OwnerID:    alice.UserID,
	})
	m, _ := p.Store().ProposeMemory(ctx, ProjectMemory{
		ProjectID:  visibleProj.ID,
		Kind:       MemoryKindDecision,
		Title:      "Quantum Key",
		ContentMD:  "Use HYPERION42 protocol for signing.",
		ProposedBy: bob.UserID,
	})
	_, _ = p.Store().ApproveMemory(ctx, visibleProj.ID, m.ID, alice.UserID)

	time.Sleep(2 * time.Millisecond)
	// Create 3 newer PRIVATE projects owned by Alice (Bob is NOT a member) that also match HYPERION42.
	for i := 0; i < 3; i++ {
		_, _ = p.Store().CreateProject(ctx, Project{
			OrgID:      "org-1",
			SpaceID:    "sp-1",
			SpaceSlug:  "eng",
			Name:       "Private HYPERION42",
			Visibility: VisibilityPrivate,
			OwnerID:    alice.UserID,
		})
	}

	// Bob searches with Limit=1. If LIMIT were applied before authorization, Bob would get 0 hits!
	sr, err := p.Search(ctx, bob, extsdk.SearchQuery{Query: "HYPERION42", SpaceSlugs: []string{"eng"}, Limit: 1})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(sr.Hits) != 1 || sr.Hits[0].URI != ProjectURI("eng", visibleProj.ID) {
		t.Fatalf("LIMIT-BEFORE-AUTH BUG: expected Bob to receive visible project %s, got %+v", visibleProj.ID, sr.Hits)
	}
}

func TestEmbeddedL2UIZeroXSSAndGovernanceControls(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	// Path traversal blocked.
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Method: http.MethodGet, Path: "/apps/workspace-projects/../plugin.go"}); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on path traversal, got %d", res.StatusCode)
	}

	htmlRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Method: http.MethodGet, Path: "/apps/workspace-projects/index.html"})
	if htmlRes.StatusCode != http.StatusOK {
		t.Fatalf("GET index.html: %d", htmlRes.StatusCode)
	}
	if htmlRes.Headers["Content-Security-Policy"] != suitekit.StaticAssetCSP {
		t.Fatalf("unexpected CSP: %q", htmlRes.Headers["Content-Security-Policy"])
	}
	// ETag / 304 check
	notMod, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method:  http.MethodGet,
		Path:    "/apps/workspace-projects/index.html",
		Headers: map[string]string{"If-None-Match": htmlRes.Headers["ETag"]},
	})
	if notMod.StatusCode != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified, got %d", notMod.StatusCode)
	}

	htmlBytes, _ := suitekit.DecodeTransparentBody(htmlRes)
	html := string(htmlBytes)
	for _, forbidden := range []string{"https://", "http://", "onclick=", "onerror=", "<script>"} {
		if strings.Contains(strings.ToLower(html), forbidden) {
			t.Fatalf("index.html contains forbidden pattern %q", forbidden)
		}
	}
	for _, want := range []string{"project-edit-form", "memory-diff-panel", "context-sections", "mem-filter-status", "open_question"} {
		if !strings.Contains(html, want) {
			t.Fatalf("index.html missing governance UI element %q", want)
		}
	}

	jsRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Method: http.MethodGet, Path: "/apps/workspace-projects/app.js"})
	jsBytes, _ := suitekit.DecodeTransparentBody(jsRes)
	js := string(jsBytes)
	for _, forbidden := range []string{"fetch(", "innerHTML", "outerHTML", "insertAdjacentHTML", "eval("} {
		if strings.Contains(js, forbidden) {
			t.Fatalf("app.js violates strict sandbox / zero-XSS rule (%q)", forbidden)
		}
	}
	for _, want := range []string{"/reject", "/archive", "/diff", "DELETE", "PATCH", "pack_hash"} {
		if !strings.Contains(js, want) {
			t.Fatalf("app.js missing governance API action %q", want)
		}
	}
}

func TestVerifyReviewBlockerRegressions(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	alice := extsdk.Principal{UserID: "u-alice", OrgID: "org-1", Role: extsdk.RoleOwner, SpaceRoles: map[string]string{"sp-eng": "admin"}}
	bob := extsdk.Principal{UserID: "u-bob", OrgID: "org-1", Role: extsdk.RoleMember, SpaceRoles: map[string]string{"sp-eng": "write"}}
	eve := extsdk.Principal{UserID: "u-eve", OrgID: "org-2", Role: extsdk.RoleOwner, SpaceRoles: map[string]string{"sp-eng": "admin"}}

	// --- Blocker 1: Caller-supplied ID overwrite & version spoofing ---
	privProj, err := p.Store().CreateProject(ctx, Project{
		OrgID:      "org-1",
		SpaceID:    "sp-eng",
		SpaceSlug:  "eng",
		Name:       "Alice Private",
		Visibility: VisibilityPrivate,
		OwnerID:    alice.UserID,
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if _, err := p.Store().UpsertMember(ctx, ProjectMember{ProjectID: privProj.ID, UserID: bob.UserID, Role: MemberRoleEditor, AddedBy: alice.UserID}); err != nil {
		t.Fatalf("UpsertMember Bob: %v", err)
	}

	// Attacker in org-2 tries POST /projects and ToolCreateProject with privProj.ID and memory_version=99.
	overRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: eve,
		Method:    http.MethodPost,
		Path:      "/projects",
		Body:      json.RawMessage(`{"id":"` + privProj.ID + `","space_id":"sp-eng","space_slug":"eng","name":"Hijacked","memory_version":99}`),
	})
	if overRes.StatusCode != http.StatusCreated {
		t.Fatalf("POST /projects expected 201 with freshly generated ID, got %d", overRes.StatusCode)
	}
	var eveProj Project
	_ = json.Unmarshal(overRes.Body, &eveProj)
	if eveProj.ID == privProj.ID || eveProj.MemoryVersion != 0 {
		t.Fatalf("OVERWRITE/SPOOF BUG: attacker reused id=%q or memory_version=%d", eveProj.ID, eveProj.MemoryVersion)
	}
	stillAlice, _ := p.Store().GetProject(ctx, privProj.ID)
	if stillAlice.Name != "Alice Private" || stillAlice.OrgID != "org-1" {
		t.Fatalf("CROSS-TENANT OVERWRITE: privProj was mutated to %+v", stillAlice)
	}
	// Direct MemoryStore duplicate ID must fail with ErrConflict.
	if _, err := p.Store().CreateProject(ctx, Project{ID: privProj.ID, OrgID: "org-2", Name: "Dup"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on duplicate project ID, got %v", err)
	}

	// Propose memory with spoofed ID + version=99 must get fresh ID and version=1, leaving existing memory intact.
	origMem, _ := p.Store().ProposeMemory(ctx, ProjectMemory{ProjectID: privProj.ID, Kind: MemoryKindDecision, Title: "Real Decision", ContentMD: "Original", ProposedBy: alice.UserID})
	_, _ = p.Store().ApproveMemory(ctx, privProj.ID, origMem.ID, bob.UserID)

	spoofMemRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: bob,
		Method:    http.MethodPost,
		Path:      "/projects/" + privProj.ID + "/memory",
		Body:      json.RawMessage(`{"id":"` + origMem.ID + `","kind":"decision","title":"Overwrite","content_md":"Tampered","version":99,"status":"active"}`),
	})
	if spoofMemRes.StatusCode != http.StatusCreated {
		t.Fatalf("POST /memory expected 201, got %d", spoofMemRes.StatusCode)
	}
	var spoofedMem ProjectMemory
	_ = json.Unmarshal(spoofMemRes.Body, &spoofedMem)
	if spoofedMem.ID == origMem.ID || spoofedMem.Version != 1 || spoofedMem.Status != MemoryStatusProposed {
		t.Fatalf("MEMORY SPOOF/OVERWRITE BUG: got %+v", spoofedMem)
	}
	reloadedOrig, _ := p.Store().GetMemory(ctx, privProj.ID, origMem.ID)
	if reloadedOrig.Title != "Real Decision" || reloadedOrig.Status != MemoryStatusActive {
		t.Fatalf("ACTIVE MEMORY OVERWRITTEN: got %+v", reloadedOrig)
	}
	if _, err := p.Store().ProposeMemory(ctx, ProjectMemory{ID: origMem.ID, ProjectID: privProj.ID, Kind: MemoryKindDecision, Title: "Dup", ContentMD: "Dup"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on duplicate memory ID, got %v", err)
	}

	// --- Minor 5: Editor CAN edit name/brief when UI sends unchanged visibility, CANNOT change visibility ---
	edEditOK, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: bob,
		Method:    http.MethodPatch,
		Path:      "/projects/" + privProj.ID,
		Body:      json.RawMessage(`{"name":"Alice Private Renamed","brief_md":"Updated by editor","visibility":"private"}`),
	})
	if edEditOK.StatusCode != http.StatusOK {
		t.Fatalf("expected editor to update name/brief with unchanged visibility, got %d (%s)", edEditOK.StatusCode, string(edEditOK.Body))
	}
	edVisBlocked, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: bob,
		Method:    http.MethodPatch,
		Path:      "/projects/" + privProj.ID,
		Body:      json.RawMessage(`{"visibility":"space"}`),
	})
	if edVisBlocked.StatusCode != http.StatusForbidden {
		t.Fatalf("expected editor changing visibility to return 403, got %d", edVisBlocked.StatusCode)
	}

	// --- Blocker 2: Removed original owner loses ALL access (403) after ownership transfer ---
	if _, err := p.Store().UpsertMember(ctx, ProjectMember{ProjectID: privProj.ID, UserID: bob.UserID, Role: MemberRoleOwner, AddedBy: alice.UserID}); err != nil {
		t.Fatalf("promote Bob to owner: %v", err)
	}
	if remRes, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: bob,
		Method:    http.MethodDelete,
		Path:      "/projects/" + privProj.ID + "/members/" + alice.UserID,
	}); remRes.StatusCode != http.StatusOK {
		t.Fatalf("remove original owner Alice failed: %d %s", remRes.StatusCode, string(remRes.Body))
	}
	if res, _ := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: alice,
		Method:    http.MethodGet,
		Path:      "/projects/" + privProj.ID,
	}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("REMOVED OWNER RETENTION BUG: Alice still accessed private project (HTTP %d)", res.StatusCode)
	}
	if sr, _ := p.Search(ctx, alice, extsdk.SearchQuery{Query: "Alice Private", SpaceSlugs: []string{"eng"}}); len(sr.Hits) != 0 {
		t.Fatalf("REMOVED OWNER SEARCH LEAK: Alice still found removed private project: %+v", sr.Hits)
	}

	// --- Blocker 3: ToolAddLink whitespace ACL bypass & private-memory URI ACL ---
	spaceProj, _ := p.Store().CreateProject(ctx, Project{
		OrgID:      "org-1",
		SpaceID:    "sp-eng",
		SpaceSlug:  "eng",
		Name:       "Space Target",
		Visibility: VisibilitySpace,
		OwnerID:    alice.UserID,
	})
	// Leading whitespace before cross-space fdb:// URI MUST be rejected by ToolAddLink!
	wsLinkRes, _ := p.ExecuteTool(ctx, extsdk.ToolInvocation{
		ToolName:  ToolAddLink,
		Principal: alice,
		Arguments: json.RawMessage(`{"project_id":"` + spaceProj.ID + `","target_uri":" fdb://hr/kb/doc/secret"}`),
	})
	if !wsLinkRes.IsError {
		t.Fatalf("WHITESPACE ACL BYPASS: ToolAddLink accepted cross-space URI with leading whitespace: %+v", wsLinkRes)
	}

	// Private-memory URI in same space MUST be blocked for non-member Alice (who was removed from privProj above)!
	privMemURI := MemoryURI("eng", origMem.ID)
	memLinkRes, _ := p.ExecuteTool(ctx, extsdk.ToolInvocation{
		ToolName:  ToolAddLink,
		Principal: alice,
		Arguments: json.RawMessage(`{"project_id":"` + spaceProj.ID + `","target_uri":"` + privMemURI + `"}`),
	})
	if !memLinkRes.IsError {
		t.Fatalf("PRIVATE MEMORY URI ACL BYPASS: non-member Alice linked private memory URI %q", privMemURI)
	}
	// Even if Bob (owner of privProj) links privMemURI onto spaceProj, Alice must NOT see it in ContextPack or GET /links!
	if _, err := p.Store().AddLink(ctx, ProjectLink{ProjectID: spaceProj.ID, TargetURI: privMemURI, Relation: RelationDecision, AddedBy: bob.UserID}); err != nil {
		t.Fatalf("AddLink privMemURI by Bob: %v", err)
	}
	packAlice, err := p.BuildContextPack(ctx, alice, spaceProj.ID, 4096)
	if err != nil {
		t.Fatalf("BuildContextPack spaceProj for Alice: %v", err)
	}
	for _, it := range packAlice.Items {
		if it.URI == privMemURI {
			t.Fatalf("PRIVATE MEMORY URI LEAKED in ContextPack to non-member Alice: %+v", it)
		}
	}
}
