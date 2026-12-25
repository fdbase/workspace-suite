package projects

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

func TestProjectsManifestAndSchemaIsolation(t *testing.T) {
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	if p.Manifest().Storage.SchemaName != SchemaName {
		t.Fatalf("expected schema %q, got %q", SchemaName, p.Manifest().Storage.SchemaName)
	}
	for _, forbidden := range []string{"REFERENCES organizations", "REFERENCES spaces", "REFERENCES users", "REFERENCES public."} {
		if strings.Contains(embeddedMigrationSQL, forbidden) {
			t.Fatalf("migration contains forbidden cross-public FK %q", forbidden)
		}
	}
}

func TestProjectsLifecycleMemoryContextPackAndPrivateACL(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	alice := extsdk.Principal{UserID: "u-alice", OrgID: "org-1", Role: extsdk.RoleMember}
	bob := extsdk.Principal{UserID: "u-bob", OrgID: "org-1", Role: extsdk.RoleMember}

	// Create private project owned by Alice
	proj, err := p.Store().CreateProject(ctx, Project{
		OrgID:      "org-1",
		SpaceID:    "sp-eng",
		SpaceSlug:  "eng",
		Name:       "Apollo Launch",
		BriefMD:    "Launch FDBase Workspace Suite across all four sidecars.",
		Visibility: "private",
		OwnerID:    alice.UserID,
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	// Bob must be blocked from resolving or building context pack until added as member
	uri := ProjectURI("eng", proj.ID)
	if _, err := p.ResolveResource(ctx, bob, uri); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for non-member Bob, got %v", err)
	}
	if _, err := p.BuildContextPack(ctx, bob, proj.ID, 4096); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden on context pack for Bob, got %v", err)
	}

	// Add Bob as editor & link an fdb:// spec
	if _, err := p.Store().UpsertMember(ctx, ProjectMember{ProjectID: proj.ID, UserID: bob.UserID, Role: "editor", AddedBy: alice.UserID}); err != nil {
		t.Fatalf("UpsertMember: %v", err)
	}
	sourceURI := "fdb://eng/kb/doc/adr-0006"
	if _, err := p.Store().AddLink(ctx, ProjectLink{
		ProjectID: proj.ID,
		TargetURI: sourceURI,
		Relation:  "decision",
		Pinned:    true,
		Note:      "Plan B extraction ADR",
	}); err != nil {
		t.Fatalf("AddLink: %v", err)
	}

	// Propose & approve structured memory
	mem, err := p.Store().ProposeMemory(ctx, ProjectMemory{
		ProjectID:   proj.ID,
		Kind:        "decision",
		Title:       "Isolated App Schemas",
		ContentMD:   "Every workspace sidecar owns an isolated app_workspace_* PG schema with zero cross-public FKs.",
		SourceLinks: []string{sourceURI},
		ProposedBy:  bob.UserID,
	})
	if err != nil {
		t.Fatalf("ProposeMemory: %v", err)
	}
	if _, err := p.Store().ApproveMemory(ctx, proj.ID, mem.ID, alice.UserID); err != nil {
		t.Fatalf("ApproveMemory: %v", err)
	}

	// Resolve resource as Bob now succeeds
	resolved, err := p.ResolveResource(ctx, bob, uri)
	if err != nil {
		t.Fatalf("ResolveResource for member Bob failed: %v", err)
	}
	if resolved.Metadata["memory_version"] != 1 {
		t.Fatalf("expected memory_version=1, got %+v", resolved.Metadata)
	}

	// HTTP Context Pack endpoint
	httpRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: bob,
		Method:    http.MethodGet,
		Path:      "/projects/" + proj.ID + "/context-pack",
		Query:     "budget_tokens=4096",
	})
	if err != nil || httpRes.StatusCode != http.StatusOK {
		t.Fatalf("context-pack HTTP failed: err=%v res=%+v", err, httpRes)
	}
	var pack ContextPack
	if err := json.Unmarshal(httpRes.Body, &pack); err != nil {
		t.Fatalf("unmarshal context pack: %v", err)
	}
	if len(pack.Items) != 3 || pack.MemoryVersion != 1 || pack.UsedTokens <= 0 {
		t.Fatalf("unexpected context pack: %+v", pack)
	}

	// Upstream resource.upserted marks linked active memory stale automatically
	if err := p.HandleEvent(ctx, &extsdk.DomainEvent{
		Type:    extsdk.EventResourceUpserted,
		Subject: sourceURI,
	}); err != nil {
		t.Fatalf("HandleEvent resource.upserted: %v", err)
	}
	mems, _ := p.Store().ListMemories(ctx, proj.ID, "active")
	if len(mems) != 1 || !mems[0].Stale {
		t.Fatalf("expected active memory to be marked stale, got %+v", mems)
	}

	// Search finds project for member, hides from outsider
	srBob, err := p.Search(ctx, bob, extsdk.SearchQuery{Query: "Apollo", SpaceSlugs: []string{"eng"}})
	if err != nil || len(srBob.Hits) != 1 {
		t.Fatalf("expected 1 hit for Bob, got err=%v res=%+v", err, srBob)
	}
	outsider := extsdk.Principal{UserID: "u-outsider", OrgID: "org-1", Role: extsdk.RoleViewer}
	srOut, err := p.Search(ctx, outsider, extsdk.SearchQuery{Query: "Apollo", SpaceSlugs: []string{"eng"}})
	if err != nil || len(srOut.Hits) != 0 {
		t.Fatalf("expected 0 hits for outsider on private project, got err=%v res=%+v", err, srOut)
	}

	// Space deleted purges project
	evtRaw, _ := json.Marshal(map[string]string{"space_id": "sp-eng", "space_slug": "eng"})
	if err := p.HandleEvent(ctx, &extsdk.DomainEvent{Type: extsdk.EventSpaceDeleted, Data: evtRaw}); err != nil {
		t.Fatalf("HandleEvent space.deleted: %v", err)
	}
	if _, err := p.Store().GetProject(ctx, proj.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected project purged after space.deleted, got %v", err)
	}
}

func TestProjectsPrivateSubresourceAndToolIDORGuard(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	alice := extsdk.Principal{UserID: "u-alice", OrgID: "org-1", Role: extsdk.RoleMember}
	attacker := extsdk.Principal{UserID: "u-attacker", OrgID: "org-1", Role: extsdk.RoleMember}

	proj, err := p.Store().CreateProject(ctx, Project{
		OrgID:      "org-1",
		SpaceID:    "sp-sec",
		SpaceSlug:  "sec",
		Name:       "Confidential Deal",
		Visibility: "private",
		OwnerID:    alice.UserID,
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	mem, err := p.Store().ProposeMemory(ctx, ProjectMemory{
		ProjectID:  proj.ID,
		Kind:       "decision",
		Title:      "Pricing Cap",
		ContentMD:  "Max discount 10%",
		ProposedBy: alice.UserID,
	})
	if err != nil {
		t.Fatalf("ProposeMemory: %v", err)
	}
	if mem.SourceLinks == nil {
		t.Fatalf("expected non-nil empty SourceLinks slice for PG JSONB safety")
	}

	// All HTTP subroutes must return 403 Forbidden for non-member attacker
	httpCases := []wireclient.HTTPInvokeParams{
		{Principal: attacker, Method: http.MethodGet, Path: "/projects/" + proj.ID + "/members"},
		{Principal: attacker, Method: http.MethodPost, Path: "/projects/" + proj.ID + "/members", Body: json.RawMessage(`{"user_id":"u-attacker","role":"owner"}`)},
		{Principal: attacker, Method: http.MethodGet, Path: "/projects/" + proj.ID + "/links"},
		{Principal: attacker, Method: http.MethodPost, Path: "/projects/" + proj.ID + "/links", Body: json.RawMessage(`{"target_uri":"fdb://sec/kb/doc/x"}`)},
		{Principal: attacker, Method: http.MethodGet, Path: "/projects/" + proj.ID + "/memory"},
		{Principal: attacker, Method: http.MethodPost, Path: "/projects/" + proj.ID + "/memory", Body: json.RawMessage(`{"title":"Inject","content_md":"bad"}`)},
		{Principal: attacker, Method: http.MethodPost, Path: "/projects/" + proj.ID + "/memory/" + mem.ID + "/approve"},
	}
	for _, tc := range httpCases {
		res, err := p.HandleHTTP(ctx, tc)
		if err != nil {
			t.Fatalf("HandleHTTP(%s %s) error: %v", tc.Method, tc.Path, err)
		}
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("IDOR VIOLATION: %s %s returned HTTP %d, expected 403", tc.Method, tc.Path, res.StatusCode)
		}
	}

	// All 4 mutating tools must reject non-member attacker
	toolCases := []extsdk.ToolInvocation{
		{ToolName: ToolAddMember, Principal: attacker, Arguments: json.RawMessage(`{"project_id":"` + proj.ID + `","user_id":"u-attacker","role":"owner"}`)},
		{ToolName: ToolAddLink, Principal: attacker, Arguments: json.RawMessage(`{"project_id":"` + proj.ID + `","target_uri":"fdb://sec/kb/doc/x"}`)},
		{ToolName: ToolProposeMemory, Principal: attacker, Arguments: json.RawMessage(`{"project_id":"` + proj.ID + `","title":"Inject","content_md":"bad"}`)},
		{ToolName: ToolApproveMemory, Principal: attacker, Arguments: json.RawMessage(`{"project_id":"` + proj.ID + `","memory_id":"` + mem.ID + `"}`)},
	}
	for _, inv := range toolCases {
		res, err := p.ExecuteTool(ctx, inv)
		if err != nil {
			t.Fatalf("ExecuteTool(%s) unexpected error: %v", inv.ToolName, err)
		}
		if !res.IsError {
			t.Fatalf("IDOR VIOLATION: tool %s succeeded for non-member attacker: %+v", inv.ToolName, res)
		}
	}

	// Verify attacker was never added as member and memory remains proposed
	isMem, _ := p.Store().IsMember(ctx, proj.ID, attacker.UserID)
	if isMem {
		t.Fatalf("IDOR VIOLATION: attacker escalated into project_members")
	}
	activeMems, _ := p.Store().ListMemories(ctx, proj.ID, "active")
	if len(activeMems) != 0 {
		t.Fatalf("IDOR VIOLATION: attacker approved private memory")
	}
}

func TestProjectsStaticUICSPAndAPIProxyContract(t *testing.T) {
	ctx := context.Background()
	p, err := NewPlugin(Config{})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	defer p.Close()

	htmlRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method: http.MethodGet,
		Path:   "/apps/workspace-projects/index.html",
	})
	if err != nil || htmlRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /apps/workspace-projects/index.html failed: err=%v res=%+v", err, htmlRes)
	}
	if htmlRes.Headers["Content-Security-Policy"] != suitekit.StaticAssetCSP {
		t.Fatalf("unexpected CSP: %q", htmlRes.Headers["Content-Security-Policy"])
	}
	htmlBytes, err := suitekit.DecodeTransparentBody(htmlRes)
	if err != nil {
		t.Fatalf("decode HTML: %v", err)
	}
	html := string(htmlBytes)
	for _, want := range []string{`href="./tone.css"`, `src="./suite-bridge.js"`, `src="./app.js"`, `memory-list`, `link-list`, `member-list`} {
		if !strings.Contains(html, want) {
			t.Fatalf("projects HTML missing %q", want)
		}
	}
	for _, forbidden := range []string{"https://", "http://", "onclick="} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("projects HTML violates zero-CDN / CSP rule (%q)", forbidden)
		}
	}

	jsRes, err := p.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Method: http.MethodGet,
		Path:   "/apps/workspace-projects/app.js",
	})
	if err != nil || jsRes.StatusCode != http.StatusOK {
		t.Fatalf("GET app.js failed: err=%v res=%+v", err, jsRes)
	}
	jsBytes, _ := suitekit.DecodeTransparentBody(jsRes)
	js := string(jsBytes)
	for _, want := range []string{`createClient("workspace-projects")`, `/approve`, `/links`, `/members`, `/context-pack`} {
		if !strings.Contains(js, want) {
			t.Fatalf("projects app.js missing %q", want)
		}
	}
	if strings.Contains(js, "fetch(") {
		t.Fatalf("projects app.js must use MessageChannel api_proxy instead of direct fetch()")
	}
}
