package projects

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

func requirePGTestDSN(t *testing.T) string {
	t.Helper()
	for _, key := range []string{"WORKSPACE_TEST_DATABASE_URL", suitekit.EnvPluginDatabaseURL, "TEST_DATABASE_URL"} {
		if dsn := strings.TrimSpace(os.Getenv(key)); dsn != "" {
			return dsn
		}
	}
	if strings.TrimSpace(os.Getenv("WORKSPACE_REQUIRE_PG_TESTS")) == "1" {
		t.Fatal("WORKSPACE_REQUIRE_PG_TESTS=1 is set but no WORKSPACE_TEST_DATABASE_URL was provided")
	}
	t.Skip("skipping PGStore integration test: set WORKSPACE_TEST_DATABASE_URL to run against PostgreSQL 17")
	return ""
}

func TestProjectsPGStoreEndToEnd(t *testing.T) {
	dsn := requirePGTestDSN(t)
	ctx := context.Background()

	// Idempotent migration check.
	st1, err := NewPGStore(ctx, dsn)
	if err != nil {
		t.Fatalf("NewPGStore (1st): %v", err)
	}
	st1.Close()

	store, err := NewPGStore(ctx, dsn)
	if err != nil {
		t.Fatalf("NewPGStore (2nd): %v", err)
	}
	defer store.Close()

	if err := store.Ping(ctx); err != nil {
		t.Fatalf("PGStore.Ping: %v", err)
	}

	// Verify zero cross-public FKs in PostgreSQL catalog.
	var badFKCount int
	if err := store.pool.RawPool().QueryRow(ctx, `
SELECT count(*)
FROM pg_constraint c
JOIN pg_class src ON src.oid = c.conrelid
JOIN pg_namespace src_ns ON src_ns.oid = src.relnamespace
JOIN pg_class dst ON dst.oid = c.confrelid
JOIN pg_namespace dst_ns ON dst_ns.oid = dst.relnamespace
WHERE c.contype = 'f'
  AND src_ns.nspname = $1
  AND dst_ns.nspname <> $1`, SchemaName).Scan(&badFKCount); err != nil {
		t.Fatalf("inspect pg_constraint: %v", err)
	}
	if badFKCount != 0 {
		t.Fatalf("expected 0 cross-schema FKs in %s, found %d", SchemaName, badFKCount)
	}

	orgID := suitekit.NewUUID()
	spaceID := suitekit.NewUUID()
	aliceID := suitekit.NewUUID()
	bobID := suitekit.NewUUID()
	attackerID := suitekit.NewUUID()
	spaceSlug := "pg-proj-" + suitekit.NewUUID()[:8]
	ctx = suitekit.WithTenantContext(ctx, orgID, "")
	t.Cleanup(func() {
		_, _ = store.DeleteBySpace(suitekit.WithTenantContext(context.Background(), orgID, ""), spaceID, spaceSlug)
	})

	if _, err := store.GetProject(ctx, "not-a-uuid"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for non-UUID project id, got %v", err)
	}

	proj, err := store.CreateProject(ctx, Project{
		OrgID:      orgID,
		SpaceID:    spaceID,
		SpaceSlug:  spaceSlug,
		Name:       "PG17 Apollo Launch",
		BriefMD:    "Launch isolated workspace sidecars on PostgreSQL 17.",
		Visibility: "private",
		OwnerID:    aliceID,
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	// Owner is automatically member; non-member and non-UUID userID return false cleanly.
	if ok, err := store.IsMember(ctx, proj.ID, aliceID); err != nil || !ok {
		t.Fatalf("expected owner to be member, ok=%v err=%v", ok, err)
	}
	if ok, err := store.IsMember(ctx, proj.ID, attackerID); err != nil || ok {
		t.Fatalf("expected attacker NOT to be member, ok=%v err=%v", ok, err)
	}
	if ok, err := store.IsMember(ctx, proj.ID, "non-uuid-user"); err != nil || ok {
		t.Fatalf("expected non-UUID userID to return false cleanly, ok=%v err=%v", ok, err)
	}

	// Add Bob & add/update polymorphic fdb:// link.
	if _, err := store.UpsertMember(ctx, ProjectMember{ProjectID: proj.ID, UserID: bobID, Role: "editor", AddedBy: aliceID}); err != nil {
		t.Fatalf("UpsertMember bob: %v", err)
	}
	members, err := store.ListMembers(ctx, proj.ID)
	if err != nil || len(members) != 2 {
		t.Fatalf("ListMembers: err=%v len=%d", err, len(members))
	}

	sourceURI := "fdb://" + spaceSlug + "/kb/doc/adr-0006"
	if _, err := store.AddLink(ctx, ProjectLink{
		ProjectID: proj.ID,
		TargetURI: sourceURI,
		Relation:  "decision",
		Pinned:    true,
		Weight:    2.0,
		Note:      "Plan B isolation",
		AddedBy:   bobID,
	}); err != nil {
		t.Fatalf("AddLink: %v", err)
	}
	links, err := store.ListLinks(ctx, proj.ID)
	if err != nil || len(links) != 1 || !links[0].Pinned {
		t.Fatalf("ListLinks: err=%v links=%+v", err, links)
	}

	// Propose, approve, supersede memory, and verify memory_version increments.
	mem1, err := store.ProposeMemory(ctx, ProjectMemory{
		ProjectID:   proj.ID,
		Kind:        "decision",
		Title:       "Schema Isolation Rule",
		ContentMD:   "No cross-public foreign keys permitted.",
		SourceLinks: []string{sourceURI},
		ProposedBy:  bobID,
	})
	if err != nil {
		t.Fatalf("ProposeMemory mem1: %v", err)
	}
	if _, err := store.ApproveMemory(ctx, proj.ID, mem1.ID, aliceID); err != nil {
		t.Fatalf("ApproveMemory mem1: %v", err)
	}

	mem2, err := store.ProposeMemory(ctx, ProjectMemory{
		ProjectID:    proj.ID,
		Kind:         "decision",
		Title:        "Schema Isolation Rule v2",
		ContentMD:    "Verified by real PG17 integration suite with unique token QUASAR99.",
		SourceLinks:  []string{sourceURI},
		SupersedesID: mem1.ID,
		ProposedBy:   bobID,
	})
	if err != nil {
		t.Fatalf("ProposeMemory mem2: %v", err)
	}
	if _, err := store.ApproveMemory(ctx, proj.ID, mem2.ID, aliceID); err != nil {
		t.Fatalf("ApproveMemory mem2: %v", err)
	}

	reloaded, err := store.GetProject(ctx, proj.ID)
	if err != nil || reloaded.MemoryVersion != 2 {
		t.Fatalf("expected memory_version=2, got err=%v proj=%+v", err, reloaded)
	}
	activeMems, err := store.ListMemories(ctx, proj.ID, "active")
	if err != nil || len(activeMems) != 1 || activeMems[0].ID != mem2.ID {
		t.Fatalf("expected only mem2 active after supersede, err=%v mems=%+v", err, activeMems)
	}

	// SearchProjects with nil spaceSlugs and matching active memory content (MemoryStore parity).
	nilHits, err := store.SearchProjects(ctx, "Apollo", nil, 10)
	if err != nil || len(nilHits) == 0 {
		t.Fatalf("SearchProjects(nil spaceSlugs) failed: err=%v hits=%+v", err, nilHits)
	}
	memHits, err := store.SearchProjects(ctx, "QUASAR99", []string{spaceSlug}, 10)
	if err != nil || len(memHits) != 1 || memHits[0].ID != proj.ID {
		t.Fatalf("SearchProjects(active memory match) failed: err=%v hits=%+v", err, memHits)
	}

	// MarkMemoryStaleBySourceURI updates active memory.
	marked, err := store.MarkMemoryStaleBySourceURI(ctx, sourceURI, "upstream resource.upserted")
	if err != nil || marked != 1 {
		t.Fatalf("MarkMemoryStaleBySourceURI: marked=%d err=%v", marked, err)
	}

	// Wire Plugin with PGStore and verify private ACL + ContextPack HTTP endpoint.
	plug, err := NewPlugin(Config{Store: store})
	if err != nil {
		t.Fatalf("NewPlugin(PGStore): %v", err)
	}
	bob := extsdk.Principal{UserID: bobID, OrgID: orgID, Role: extsdk.RoleMember}
	attacker := extsdk.Principal{UserID: attackerID, OrgID: orgID, Role: extsdk.RoleMember}

	deniedRes, err := plug.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: attacker,
		Method:    http.MethodGet,
		Path:      "/projects/" + proj.ID + "/context-pack",
	})
	if err != nil || deniedRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for attacker over PGStore, err=%v res=%+v", err, deniedRes)
	}

	okRes, err := plug.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: bob,
		Method:    http.MethodGet,
		Path:      "/projects/" + proj.ID + "/context-pack",
		Query:     "budget_tokens=4096",
	})
	if err != nil || okRes.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 context-pack for Bob over PGStore, err=%v res=%+v", err, okRes)
	}
	var pack ContextPack
	if err := json.Unmarshal(okRes.Body, &pack); err != nil || len(pack.Items) != 3 || len(pack.Sections) != 7 || pack.MemoryVersion != 2 {
		t.Fatalf("unexpected PGStore context pack: err=%v pack=%+v", err, pack)
	}

	// --- Security & Parity PG17 Regressions ---
	alice := extsdk.Principal{UserID: aliceID, OrgID: orgID, Role: extsdk.RoleOwner}
	viewerID := suitekit.NewUUID()
	viewer := extsdk.Principal{UserID: viewerID, OrgID: orgID, Role: extsdk.RoleMember}
	if _, err := store.UpsertMember(ctx, ProjectMember{ProjectID: proj.ID, UserID: viewerID, Role: MemberRoleViewer, AddedBy: aliceID}); err != nil {
		t.Fatalf("UpsertMember viewer: %v", err)
	}

	// Viewer privilege escalation blocked on PGStore.
	if escRes, _ := plug.HandleHTTP(ctx, wireclient.HTTPInvokeParams{
		Principal: viewer,
		Method:    http.MethodPost,
		Path:      "/projects/" + proj.ID + "/members",
		Body:      json.RawMessage(`{"user_id":"` + viewerID + `","role":"owner"}`),
	}); escRes.StatusCode != http.StatusForbidden {
		t.Fatalf("PG17 viewer escalation returned %d, want 403", escRes.StatusCode)
	}

	// Self-approval & non-proposed approval blocked on PGStore.
	memSelf, err := store.ProposeMemory(ctx, ProjectMemory{
		ProjectID:  proj.ID,
		Kind:       MemoryKindConstraint,
		Title:      "PG Self Approval Test",
		ContentMD:  "Must not self-approve in PG17.",
		ProposedBy: bobID,
	})
	if err != nil {
		t.Fatalf("ProposeMemory self: %v", err)
	}
	if _, err := store.ApproveMemory(ctx, proj.ID, memSelf.ID, bobID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("PG17 self-approval expected ErrForbidden, got %v", err)
	}
	if _, err := store.ApproveMemory(ctx, proj.ID, mem2.ID, aliceID); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("PG17 re-approving active memory expected ErrInvalidState, got %v", err)
	}
	if rej, err := store.RejectMemory(ctx, proj.ID, memSelf.ID, aliceID); err != nil || rej.Status != MemoryStatusRejected {
		t.Fatalf("PG17 RejectMemory failed: err=%v mem=%+v", err, rej)
	}
	if arch, err := store.ArchiveMemory(ctx, proj.ID, mem2.ID, aliceID); err != nil || arch.Status != MemoryStatusArchived {
		t.Fatalf("PG17 ArchiveMemory failed: err=%v mem=%+v", err, arch)
	}

	// SQL-level auth BEFORE LIMIT + search_tokens FTS stemming test!
	visProj, err := store.CreateProject(ctx, Project{
		OrgID:      orgID,
		SpaceID:    spaceID,
		SpaceSlug:  spaceSlug,
		Name:       "PG Visible Search Target",
		Visibility: VisibilitySpace,
		OwnerID:    aliceID,
	})
	if err != nil {
		t.Fatalf("CreateProject visProj: %v", err)
	}
	ftsProp, err := store.ProposeMemory(ctx, ProjectMemory{
		ProjectID:  visProj.ID,
		Kind:       MemoryKindDecision,
		Title:      "Isolated Architecture",
		ContentMD:  "Running distributed orchestrators with NEBULA77 token.",
		ProposedBy: bobID,
	})
	if err != nil {
		t.Fatalf("ProposeMemory ftsProp: %v", err)
	}
	if _, err := store.ApproveMemory(ctx, visProj.ID, ftsProp.ID, aliceID); err != nil {
		t.Fatalf("ApproveMemory ftsProp: %v", err)
	}
	// Create 2 newer PRIVATE projects owned by Alice (viewer/attacker NOT members) matching NEBULA77.
	for i := 0; i < 2; i++ {
		_, err := store.CreateProject(ctx, Project{
			OrgID:      orgID,
			SpaceID:    spaceID,
			SpaceSlug:  spaceSlug,
			Name:       "Newer Private NEBULA77",
			Visibility: VisibilityPrivate,
			OwnerID:    aliceID,
		})
		if err != nil {
			t.Fatalf("CreateProject private blocker %d: %v", i, err)
		}
	}

	// Attacker (same org, not member of private projects) searches with Limit=1 using stemmed English term "orchestrator" + NEBULA77!
	srAuth, err := plug.Search(ctx, attacker, extsdk.SearchQuery{Query: "orchestrator", SpaceSlugs: []string{spaceSlug}, Limit: 1})
	if err != nil || len(srAuth.Hits) != 1 || srAuth.Hits[0].URI != ProjectURI(spaceSlug, visProj.ID) {
		t.Fatalf("PG17 SQL auth-before-LIMIT / search_tokens FTS failed: err=%v hits=%+v", err, srAuth)
	}
	srLimit, err := plug.Search(ctx, attacker, extsdk.SearchQuery{Query: "NEBULA77", SpaceSlugs: []string{spaceSlug}, Limit: 1})
	if err != nil || len(srLimit.Hits) != 1 || srLimit.Hits[0].URI != ProjectURI(spaceSlug, visProj.ID) {
		t.Fatalf("PG17 SQL auth-before-LIMIT false empty page bug: err=%v hits=%+v", err, srLimit)
	}

	// Cross-tenant search returns 0 hits in SQL.
	crossOrg := extsdk.Principal{UserID: suitekit.NewUUID(), OrgID: suitekit.NewUUID(), Role: extsdk.RoleOwner}
	if srCross, err := plug.Search(ctx, crossOrg, extsdk.SearchQuery{Query: "NEBULA77", SpaceSlugs: []string{spaceSlug}, Limit: 10}); err != nil || len(srCross.Hits) != 0 {
		t.Fatalf("PG17 cross-tenant search leak: err=%v hits=%+v", err, srCross)
	}

	// Blocker 4: Empty OrgID must fail closed in PGStore.SearchProjectsAuthorized (0 rows).
	emptyOrg := extsdk.Principal{UserID: aliceID, OrgID: "", Role: extsdk.RoleOwner}
	if emptyHits, err := store.SearchProjectsAuthorized(ctx, emptyOrg, "NEBULA77", nil, 10); err != nil || len(emptyHits) != 0 {
		t.Fatalf("PG17 empty OrgID search leak: err=%v hits=%+v", err, emptyHits)
	}

	// Blocker 4: Public-channel principal with mismatched public_space_id + wildcard SpaceRoles must still return 0 rows (AND semantics).
	otherSpaceID := suitekit.NewUUID()
	pubMismatch := extsdk.DerivePublicChannelPrincipal(alice, otherSpaceID, nil)
	pubMismatch.SpaceRoles = map[string]string{"*": "read"}
	pubMismatch.SpaceSlug = spaceSlug
	if pubHits, err := store.SearchProjectsAuthorized(ctx, pubMismatch, "NEBULA77", nil, 10); err != nil || len(pubHits) != 0 {
		t.Fatalf("PG17 public_space_id AND-semantics leak: err=%v hits=%+v", err, pubHits)
	}
	pubMatch := extsdk.DerivePublicChannelPrincipal(alice, spaceID, nil)
	pubMatch.SpaceSlug = spaceSlug
	if pubOK, err := store.SearchProjectsAuthorized(ctx, pubMatch, "NEBULA77", nil, 10); err != nil || len(pubOK) != 1 || pubOK[0].ID != visProj.ID {
		t.Fatalf("PG17 public_space_id matching space expected visProj, got err=%v hits=%+v", err, pubOK)
	}

	// Blocker 2: Removed original owner on PGStore loses owner_id fallback access completely.
	if _, err := store.UpsertMember(ctx, ProjectMember{ProjectID: proj.ID, UserID: bobID, Role: MemberRoleOwner, AddedBy: aliceID}); err != nil {
		t.Fatalf("PG17 promote Bob to owner: %v", err)
	}
	if err := store.RemoveMember(ctx, proj.ID, aliceID); err != nil {
		t.Fatalf("PG17 RemoveMember original owner Alice: %v", err)
	}
	if role, isMem, err := store.GetMemberRole(ctx, proj.ID, aliceID); err != nil || isMem || role != "" {
		t.Fatalf("PG17 removed original owner retained role=%q isMem=%v err=%v", role, isMem, err)
	}
	if res, _ := plug.HandleHTTP(ctx, wireclient.HTTPInvokeParams{Principal: alice, Method: http.MethodGet, Path: "/projects/" + proj.ID}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("PG17 removed original owner HTTP GET expected 403, got %d", res.StatusCode)
	}

	// Update/Delete project, link, and member CRUD in PG17.
	newName := "PG Updated Name"
	if upd, err := store.UpdateProject(ctx, visProj.ID, UpdateProjectInput{Name: &newName, ActorID: bobID}); err != nil || upd.Name != newName {
		t.Fatalf("PG17 UpdateProject failed: err=%v upd=%+v", err, upd)
	}
	if err := store.RemoveMember(ctx, proj.ID, viewerID); err != nil {
		t.Fatalf("PG17 RemoveMember viewer failed: %v", err)
	}
	if err := store.RemoveMember(ctx, proj.ID, bobID); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("PG17 RemoveMember last owner Bob expected ErrInvalidState, got %v", err)
	}
	if err := store.DeleteLink(ctx, proj.ID, links[0].ID); err != nil {
		t.Fatalf("PG17 DeleteLink failed: %v", err)
	}

	// DeleteBySpace with non-UUID spaceID cleans up project and cascaded child rows.
	removed, err := store.DeleteBySpace(ctx, "non-uuid-space", spaceSlug)
	if err != nil || removed != 4 {
		t.Fatalf("DeleteBySpace(non-uuid, slug) failed: removed=%d err=%v", removed, err)
	}
	if _, err := store.GetProject(ctx, proj.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected project purged after DeleteBySpace, got %v", err)
	}
}

func TestProjectsPGStoreFailsClosedWithoutTenantContext(t *testing.T) {
	store := &PGStore{pool: suitekit.NewTenantPool(nil)}
	if _, err := store.GetProject(context.Background(), suitekit.NewUUID()); !errors.Is(err, suitekit.ErrMissingTenantOrgID) {
		t.Fatalf("expected ErrMissingTenantOrgID without tenant context, got %v", err)
	}
}
