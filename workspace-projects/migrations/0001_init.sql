-- workspace-projects: Isolated PostgreSQL Schema Migration (4 tables)
-- Strict ADR-0003 / ADR-0006 isolation: all tables live under app_workspace_projects
-- with ZERO physical foreign keys referencing public.* tables.

CREATE SCHEMA IF NOT EXISTS app_workspace_projects;

-- 1. projects
CREATE TABLE IF NOT EXISTS app_workspace_projects.projects (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id         UUID NOT NULL,
    space_id       UUID NOT NULL,
    space_slug     TEXT NOT NULL DEFAULT '',
    slug           TEXT NOT NULL,
    name           TEXT NOT NULL,
    brief_md       TEXT NOT NULL DEFAULT '',
    status         TEXT NOT NULL DEFAULT 'active'
                   CHECK (status IN ('active', 'paused', 'archived')),
    visibility     TEXT NOT NULL DEFAULT 'space'
                   CHECK (visibility IN ('space', 'private')),
    owner_id       UUID,
    context_policy JSONB NOT NULL DEFAULT '{"budget_tokens":32000,"recency_days":90}'::jsonb,
    memory_version INT NOT NULL DEFAULT 0 CHECK (memory_version >= 0),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (space_id, slug)
);

CREATE INDEX IF NOT EXISTS idx_ws_projects_space_status
    ON app_workspace_projects.projects (space_id, status, updated_at DESC);

-- 2. project_members
CREATE TABLE IF NOT EXISTS app_workspace_projects.project_members (
    project_id UUID NOT NULL REFERENCES app_workspace_projects.projects(id) ON DELETE CASCADE,
    user_id    UUID NOT NULL,
    role       TEXT NOT NULL DEFAULT 'viewer'
               CHECK (role IN ('owner', 'editor', 'viewer')),
    added_by   UUID,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, user_id)
);

CREATE INDEX IF NOT EXISTS idx_ws_project_members_user
    ON app_workspace_projects.project_members (user_id, project_id);

-- 3. project_links
CREATE TABLE IF NOT EXISTS app_workspace_projects.project_links (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id     UUID NOT NULL,
    space_id   UUID NOT NULL,
    project_id UUID NOT NULL REFERENCES app_workspace_projects.projects(id) ON DELETE CASCADE,
    target_uri TEXT NOT NULL
               CHECK (target_uri LIKE 'fdb://%' OR target_uri LIKE 'https://%'),
    relation   TEXT NOT NULL DEFAULT 'source'
               CHECK (relation IN ('source', 'deliverable', 'decision', 'reference', 'task', 'stakeholder')),
    pinned     BOOLEAN NOT NULL DEFAULT false,
    weight     REAL NOT NULL DEFAULT 1.0 CHECK (weight >= 0),
    note       TEXT NOT NULL DEFAULT '',
    added_by   UUID,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (project_id, target_uri)
);

CREATE INDEX IF NOT EXISTS idx_ws_project_links_project
    ON app_workspace_projects.project_links (project_id, pinned DESC, weight DESC, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_ws_project_links_target_uri
    ON app_workspace_projects.project_links (target_uri);

-- 4. project_memory
CREATE TABLE IF NOT EXISTS app_workspace_projects.project_memory (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id        UUID NOT NULL,
    project_id    UUID NOT NULL REFERENCES app_workspace_projects.projects(id) ON DELETE CASCADE,
    kind          TEXT NOT NULL
                  CHECK (kind IN ('decision', 'constraint', 'fact', 'glossary', 'stakeholder', 'lesson', 'open_question')),
    title         TEXT NOT NULL,
    content_md    TEXT NOT NULL,
    status        TEXT NOT NULL DEFAULT 'proposed'
                  CHECK (status IN ('proposed', 'active', 'superseded', 'rejected', 'archived')),
    authority     TEXT NOT NULL DEFAULT 'agent'
                  CHECK (authority IN ('human', 'agent', 'inferred')),
    confidence    REAL NOT NULL DEFAULT 0.5 CHECK (confidence >= 0 AND confidence <= 1),
    source_links  JSONB NOT NULL DEFAULT '[]'::jsonb,
    supersedes_id UUID REFERENCES app_workspace_projects.project_memory(id) ON DELETE SET NULL,
    version       INT NOT NULL DEFAULT 1 CHECK (version >= 1),
    stale         BOOLEAN NOT NULL DEFAULT false,
    stale_reason  TEXT NOT NULL DEFAULT '',
    search_tokens TSVECTOR NOT NULL DEFAULT ''::tsvector,
    proposed_by   UUID,
    approved_by   UUID,
    approved_at   TIMESTAMPTZ,
    expires_at    TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_ws_project_memory_active
    ON app_workspace_projects.project_memory (project_id, status, kind)
    WHERE status = 'active';

CREATE INDEX IF NOT EXISTS idx_ws_project_memory_sources
    ON app_workspace_projects.project_memory USING GIN (source_links jsonb_path_ops);

CREATE INDEX IF NOT EXISTS idx_ws_project_memory_search_tokens
    ON app_workspace_projects.project_memory USING GIN (search_tokens);

-- ============================================================================
-- Multi-Tenant Row-Level Security (ENABLE + FORCE RLS across all 4 tables)
-- ============================================================================
ALTER TABLE app_workspace_projects.projects ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_projects.projects FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_projects_tenant ON app_workspace_projects.projects;
CREATE POLICY p_ws_projects_tenant ON app_workspace_projects.projects
    USING (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    )
    WITH CHECK (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    );

ALTER TABLE app_workspace_projects.project_members ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_projects.project_members FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_project_members_tenant ON app_workspace_projects.project_members;
CREATE POLICY p_ws_project_members_tenant ON app_workspace_projects.project_members
    USING (
        EXISTS (
            SELECT 1 FROM app_workspace_projects.projects p
            WHERE p.id = project_id
              AND (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR p.org_id::text = current_setting('fdbase.org_id', true))
              AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR p.space_id::text = current_setting('fdbase.space_id', true))
        )
    )
    WITH CHECK (
        EXISTS (
            SELECT 1 FROM app_workspace_projects.projects p
            WHERE p.id = project_id
              AND (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR p.org_id::text = current_setting('fdbase.org_id', true))
              AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR p.space_id::text = current_setting('fdbase.space_id', true))
        )
    );

ALTER TABLE app_workspace_projects.project_links ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_projects.project_links FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_project_links_tenant ON app_workspace_projects.project_links;
CREATE POLICY p_ws_project_links_tenant ON app_workspace_projects.project_links
    USING (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    )
    WITH CHECK (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    );

ALTER TABLE app_workspace_projects.project_memory ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_projects.project_memory FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_project_memory_tenant ON app_workspace_projects.project_memory;
CREATE POLICY p_ws_project_memory_tenant ON app_workspace_projects.project_memory
    USING (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
    WITH CHECK (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true));
