package projects

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/fdbase/workspace-suite/pkg/suitekit"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestProjectsPGStoreSchemaCompatibilityUnits(t *testing.T) {
	adopted := newPGStoreWithColumns(nil, suitekit.SchemaColumns{
		"projects": {"id": true, "org_id": true, "space_id": true, "slug": true, "name": true},
	})
	if adopted.projectsHasSpaceSlug || adopted.projectSpaceSlugExpr() != "''::text" {
		t.Fatalf("expected space_slug fallback on adopted legacy projects schema")
	}

	fresh := newPGStoreWithColumns(nil, suitekit.SchemaColumns{
		"projects": {"id": true, "space_slug": true},
	})
	if !fresh.projectsHasSpaceSlug || fresh.projectSpaceSlugExpr() != "space_slug" {
		t.Fatalf("expected space_slug enabled on fresh projects schema")
	}
}

func TestProjectsPGStoreAdoptedNonOwnerAndFreshIntegration(t *testing.T) {
	adminDSN := strings.TrimSpace(os.Getenv("WORKSPACE_SUITE_TEST_PG_ADMIN_DSN"))
	if adminDSN == "" {
		t.Skip("set WORKSPACE_SUITE_TEST_PG_ADMIN_DSN to run real PostgreSQL adopt-external compatibility test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	adminPool, err := pgxpool.New(ctx, adminDSN)
	if err != nil {
		t.Fatalf("connect admin pg: %v", err)
	}
	defer adminPool.Close()

	roleName := "role_app_workspace_projects"
	rolePass := "test_adopt_proj_pass_2026"
	roleDSN := rewriteProjectsDSNUser(t, adminDSN, roleName, rolePass)

	resetProjectsTestSchema(t, ctx, adminPool, roleName, rolePass)
	t.Cleanup(func() {
		_, _ = adminPool.Exec(context.Background(), `DROP SCHEMA IF EXISTS app_workspace_projects CASCADE`)
	})

	legacyDDL := `
CREATE TABLE app_workspace_projects.projects (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id UUID NOT NULL,
    space_id UUID NOT NULL,
    slug TEXT NOT NULL,
    name TEXT NOT NULL,
    brief_md TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'active',
    visibility TEXT NOT NULL DEFAULT 'space',
    owner_id UUID,
    context_policy JSONB NOT NULL DEFAULT '{"budget_tokens":32000,"recency_days":90}'::jsonb,
    memory_version INT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (space_id, slug)
);
CREATE TABLE app_workspace_projects.project_members (
    project_id UUID NOT NULL REFERENCES app_workspace_projects.projects(id) ON DELETE CASCADE,
    user_id UUID NOT NULL,
    role TEXT NOT NULL DEFAULT 'viewer',
    added_by UUID,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, user_id)
);
CREATE TABLE app_workspace_projects.project_links (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id UUID NOT NULL,
    space_id UUID NOT NULL,
    project_id UUID NOT NULL REFERENCES app_workspace_projects.projects(id) ON DELETE CASCADE,
    target_uri TEXT NOT NULL,
    relation TEXT NOT NULL DEFAULT 'source',
    pinned BOOLEAN NOT NULL DEFAULT false,
    weight REAL NOT NULL DEFAULT 1.0,
    note TEXT NOT NULL DEFAULT '',
    added_by UUID,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (project_id, target_uri)
);
CREATE TABLE app_workspace_projects.project_memory (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id UUID NOT NULL,
    project_id UUID NOT NULL REFERENCES app_workspace_projects.projects(id) ON DELETE CASCADE,
    kind TEXT NOT NULL,
    title TEXT NOT NULL,
    content_md TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'proposed',
    authority TEXT NOT NULL DEFAULT 'agent',
    confidence REAL NOT NULL DEFAULT 0.5,
    source_links JSONB NOT NULL DEFAULT '[]'::jsonb,
    supersedes_id UUID REFERENCES app_workspace_projects.project_memory(id) ON DELETE SET NULL,
    version INT NOT NULL DEFAULT 1,
    stale BOOLEAN NOT NULL DEFAULT false,
    stale_reason TEXT NOT NULL DEFAULT '',
    search_tokens TSVECTOR NOT NULL DEFAULT ''::tsvector,
    proposed_by UUID,
    approved_by UUID,
    approved_at TIMESTAMPTZ,
    expires_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA app_workspace_projects TO role_app_workspace_projects;
GRANT USAGE, SELECT, UPDATE ON ALL SEQUENCES IN SCHEMA app_workspace_projects TO role_app_workspace_projects;
`
	if _, err := adminPool.Exec(ctx, legacyDDL); err != nil {
		t.Fatalf("seed adopted legacy projects tables: %v", err)
	}

	orgID := suitekit.NewUUID()
	spaceID := suitekit.NewUUID()
	legacyProjID := suitekit.NewUUID()
	if _, err := adminPool.Exec(ctx,
		`INSERT INTO app_workspace_projects.projects (id, org_id, space_id, slug, name, brief_md) VALUES ($1,$2,$3,'legacy-p','Legacy Project','Migrated brief')`,
		legacyProjID, orgID, spaceID,
	); err != nil {
		t.Fatalf("insert legacy project: %v", err)
	}

	store, err := NewPGStore(ctx, roleDSN)
	if err != nil {
		t.Fatalf("NewPGStore on adopted non-owner projects schema failed: %v", err)
	}
	defer store.Close()

	if store.projectsHasSpaceSlug {
		t.Fatalf("expected projectsHasSpaceSlug=false on adopted legacy schema")
	}

	tenantCtx := suitekit.WithTenantContext(ctx, orgID, "")
	projs, err := store.ListProjects(tenantCtx, "eng")
	if err != nil || len(projs) != 1 || projs[0].ID != legacyProjID {
		t.Fatalf("ListProjects adopted failed: err=%v projs=%+v", err, projs)
	}
	created, err := store.CreateProject(tenantCtx, Project{OrgID: orgID, SpaceID: spaceID, SpaceSlug: "eng", Name: "Adopted New Project", OwnerID: suitekit.NewUUID()})
	if err != nil {
		t.Fatalf("CreateProject adopted failed: %v", err)
	}
	if _, err := store.AddLink(tenantCtx, ProjectLink{ProjectID: created.ID, TargetURI: "fdb://eng/workspace-projects/project/" + created.ID}); err != nil {
		t.Fatalf("AddLink adopted failed: %v", err)
	}
	mem, err := store.ProposeMemory(tenantCtx, ProjectMemory{ProjectID: created.ID, Title: "Decision 1", ContentMD: "Keep isolated schema"})
	if err != nil {
		t.Fatalf("ProposeMemory adopted failed: %v", err)
	}
	if _, err := store.ApproveMemory(tenantCtx, created.ID, mem.ID, suitekit.NewUUID()); err != nil {
		t.Fatalf("ApproveMemory adopted failed: %v", err)
	}
	if hits, err := store.SearchProjects(tenantCtx, "Legacy", []string{"eng"}, 10); err != nil || len(hits) != 1 {
		t.Fatalf("SearchProjects adopted failed: err=%v hits=%+v", err, hits)
	}
	if removed, err := store.DeleteBySpace(tenantCtx, spaceID, "eng"); err != nil || removed != 2 {
		t.Fatalf("DeleteBySpace adopted failed: err=%v removed=%d", err, removed)
	}
	store.Close()

	// Fresh schema check
	resetProjectsTestSchema(t, ctx, adminPool, roleName, rolePass)
	fresh, err := NewPGStore(ctx, roleDSN)
	if err != nil {
		t.Fatalf("NewPGStore fresh projects failed: %v", err)
	}
	defer fresh.Close()
	if !fresh.projectsHasSpaceSlug {
		t.Fatalf("expected projectsHasSpaceSlug=true on fresh schema")
	}
	if _, err := fresh.CreateProject(tenantCtx, Project{OrgID: orgID, SpaceSlug: "eng", Name: "Eng Proj"}); err != nil {
		t.Fatalf("CreateProject fresh: %v", err)
	}
	if _, err := fresh.CreateProject(tenantCtx, Project{OrgID: orgID, SpaceSlug: "fin", Name: "Fin Proj"}); err != nil {
		t.Fatalf("CreateProject fresh 2: %v", err)
	}
	if list, err := fresh.ListProjects(tenantCtx, "eng"); err != nil || len(list) != 1 {
		t.Fatalf("expected space_slug filter on fresh projects, got err=%v len=%d", err, len(list))
	}
}

func resetProjectsTestSchema(t *testing.T, ctx context.Context, admin *pgxpool.Pool, roleName, rolePass string) {
	t.Helper()
	ddl := fmt.Sprintf(`
BEGIN;
SELECT pg_advisory_xact_lock(7391001);
DROP SCHEMA IF EXISTS app_workspace_projects CASCADE;
CREATE SCHEMA app_workspace_projects;
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '%s') THEN
        CREATE ROLE %s LOGIN PASSWORD '%s' NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT;
    ELSE
        ALTER ROLE %s WITH LOGIN PASSWORD '%s';
    END IF;
END $$;
REVOKE ALL ON SCHEMA public FROM %s;
GRANT USAGE, CREATE ON SCHEMA app_workspace_projects TO %s;
COMMIT;
`, roleName, roleName, rolePass, roleName, rolePass, roleName, roleName)
	if _, err := admin.Exec(ctx, ddl); err != nil {
		t.Fatalf("reset projects test schema: %v", err)
	}
}

func rewriteProjectsDSNUser(t *testing.T, dsn, user, pass string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	u.User = url.UserPassword(user, pass)
	return u.String()
}
