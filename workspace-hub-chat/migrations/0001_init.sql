-- workspace-hub-chat: Isolated PostgreSQL Schema Migration (6 tables)
-- Strict ADR-0003 / ADR-0006 isolation: all tables live under app_workspace_hub_chat
-- with ZERO physical foreign keys referencing public.* tables and ZERO agent_runs table
-- (agent execution kernel remains owned by core fdbased; conversation_messages.run_id is a soft UUID).

CREATE SCHEMA IF NOT EXISTS app_workspace_hub_chat;

-- 1. conversation_groups
CREATE TABLE IF NOT EXISTS app_workspace_hub_chat.conversation_groups (
    id                UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id            UUID NOT NULL,
    space_id          UUID NOT NULL,
    space_slug        TEXT NOT NULL DEFAULT '',
    slug              TEXT NOT NULL,
    name              TEXT NOT NULL,
    sort_order        INT NOT NULL DEFAULT 0,
    collapsed_default BOOLEAN NOT NULL DEFAULT false,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (space_id, slug)
);

CREATE INDEX IF NOT EXISTS idx_ws_conv_groups_space_sort
    ON app_workspace_hub_chat.conversation_groups (space_id, sort_order ASC, created_at ASC);

-- 2. conversations
CREATE TABLE IF NOT EXISTS app_workspace_hub_chat.conversations (
    id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id              UUID NOT NULL,
    space_id            UUID NOT NULL,
    space_slug          TEXT NOT NULL DEFAULT '',
    project_id          UUID,
    group_id            UUID REFERENCES app_workspace_hub_chat.conversation_groups(id) ON DELETE SET NULL,
    origin              TEXT NOT NULL DEFAULT 'native' CHECK (origin IN ('native', 'channel', 'import')),
    source_driver       TEXT NOT NULL DEFAULT 'fdbase',
    channel_id          UUID,
    external_thread_key TEXT,
    contact_key         TEXT,
    slug                TEXT NOT NULL,
    title               TEXT NOT NULL DEFAULT 'New Conversation',
    topic               TEXT NOT NULL DEFAULT '',
    description_md      TEXT NOT NULL DEFAULT '',
    icon                TEXT NOT NULL DEFAULT '',
    kind                TEXT NOT NULL DEFAULT 'dm' CHECK (kind IN ('dm', 'group', 'panel', 'war_room', 'channel')),
    mode                TEXT NOT NULL DEFAULT 'direct' CHECK (mode IN ('direct', 'mention', 'round_robin', 'moderator', 'parallel_synthesis', 'debate', 'relay')),
    visibility          TEXT NOT NULL DEFAULT 'private' CHECK (visibility IN ('private', 'space')),
    posting_policy      TEXT NOT NULL DEFAULT 'everyone' CHECK (posting_policy IN ('everyone', 'moderators_only')),
    status              TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'paused', 'archived')),
    owner_id            UUID,
    pinned              BOOLEAN NOT NULL DEFAULT false,
    policy              JSONB NOT NULL DEFAULT '{"max_agents_per_turn":4,"max_rounds":3,"context_budget_tokens":24000,"auto_summary":true}'::jsonb,
    memory_md           TEXT NOT NULL DEFAULT '',
    memory_version      INT NOT NULL DEFAULT 0,
    summary_text        TEXT,
    pinned_message_ids  BIGINT[] NOT NULL DEFAULT '{}',
    last_message_at     TIMESTAMPTZ,
    last_seq            BIGINT NOT NULL DEFAULT 0,
    archived_at         TIMESTAMPTZ,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (space_id, slug)
);

CREATE INDEX IF NOT EXISTS idx_ws_conversations_space_channels
    ON app_workspace_hub_chat.conversations (space_id, kind, status, group_id, pinned DESC, last_message_at DESC NULLS LAST);

-- 3. conversation_participants
CREATE TABLE IF NOT EXISTS app_workspace_hub_chat.conversation_participants (
    id                 UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    conversation_id    UUID NOT NULL REFERENCES app_workspace_hub_chat.conversations(id) ON DELETE CASCADE,
    subject_type       TEXT NOT NULL CHECK (subject_type IN ('user', 'agent', 'contact')),
    subject_id         UUID NOT NULL,
    role               TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('owner', 'moderator', 'member', 'observer')),
    status             TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'muted', 'left')),
    notification_level TEXT NOT NULL DEFAULT 'all' CHECK (notification_level IN ('all', 'mentions', 'muted')),
    external_handle    TEXT,
    display_name       TEXT,
    avatar_ref         TEXT,
    last_read_seq      BIGINT NOT NULL DEFAULT 0,
    last_read_at       TIMESTAMPTZ,
    meta               JSONB NOT NULL DEFAULT '{}'::jsonb,
    joined_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    left_at            TIMESTAMPTZ,
    UNIQUE (conversation_id, subject_type, subject_id)
);

CREATE INDEX IF NOT EXISTS idx_ws_conv_participants_user_active
    ON app_workspace_hub_chat.conversation_participants (subject_type, subject_id, conversation_id)
    WHERE status <> 'left';

-- 4. conversation_messages (append-only; run_id is a soft UUID referencing core Headless Agent Run API)
CREATE TABLE IF NOT EXISTS app_workspace_hub_chat.conversation_messages (
    id                     BIGSERIAL PRIMARY KEY,
    conversation_id        UUID NOT NULL REFERENCES app_workspace_hub_chat.conversations(id) ON DELETE CASCADE,
    seq                    BIGINT NOT NULL,
    external_message_id    TEXT,
    direction              TEXT NOT NULL DEFAULT 'internal' CHECK (direction IN ('inbound', 'outbound', 'internal')),
    sent_at                TIMESTAMPTZ NOT NULL DEFAULT now(),
    edited_at              TIMESTAMPTZ,
    deleted_at             TIMESTAMPTZ,
    sender_participant_id  UUID REFERENCES app_workspace_hub_chat.conversation_participants(id) ON DELETE SET NULL,
    sender_type            TEXT NOT NULL CHECK (sender_type IN ('user', 'agent', 'contact', 'system')),
    message_kind           TEXT NOT NULL DEFAULT 'text' CHECK (message_kind IN ('text', 'media', 'plan', 'tool_call', 'tool_result', 'artifact', 'approval', 'summary', 'handoff', 'system')),
    content_md             TEXT NOT NULL DEFAULT '',
    content_json           JSONB,
    mentions               UUID[] NOT NULL DEFAULT '{}',
    refs                   JSONB NOT NULL DEFAULT '[]'::jsonb,
    citations              JSONB NOT NULL DEFAULT '[]'::jsonb,
    reactions              JSONB NOT NULL DEFAULT '{}'::jsonb,
    tool_meta              JSONB NOT NULL DEFAULT '{}'::jsonb,
    run_id                 UUID,
    status                 TEXT NOT NULL DEFAULT 'complete' CHECK (status IN ('streaming', 'complete', 'failed', 'redacted')),
    token_usage            JSONB NOT NULL DEFAULT '{}'::jsonb,
    error                  TEXT,
    pinned                 BOOLEAN NOT NULL DEFAULT false,
    parent_message_id      BIGINT REFERENCES app_workspace_hub_chat.conversation_messages(id) ON DELETE SET NULL,
    broadcast_to_channel   BOOLEAN NOT NULL DEFAULT false,
    reply_count            INT NOT NULL DEFAULT 0,
    last_reply_at          TIMESTAMPTZ,
    last_reply_seq         BIGINT NOT NULL DEFAULT 0,
    thread_participant_ids UUID[] NOT NULL DEFAULT '{}',
    thread_status          TEXT NOT NULL DEFAULT 'open' CHECK (thread_status IN ('open', 'resolved', 'archived')),
    thread_title           TEXT NOT NULL DEFAULT '',
    thread_summary         TEXT NOT NULL DEFAULT '',
    search_tokens          TSVECTOR NOT NULL DEFAULT ''::tsvector,
    created_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at           TIMESTAMPTZ,
    redacted_at            TIMESTAMPTZ,
    UNIQUE (conversation_id, seq)
);

CREATE INDEX IF NOT EXISTS idx_ws_conv_messages_timeline
    ON app_workspace_hub_chat.conversation_messages (conversation_id, seq DESC)
    WHERE deleted_at IS NULL AND (parent_message_id IS NULL OR broadcast_to_channel = true);

CREATE INDEX IF NOT EXISTS idx_ws_conv_messages_run_id
    ON app_workspace_hub_chat.conversation_messages (run_id)
    WHERE run_id IS NOT NULL;

-- 5. conversation_thread_reads
CREATE TABLE IF NOT EXISTS app_workspace_hub_chat.conversation_thread_reads (
    conversation_id UUID NOT NULL REFERENCES app_workspace_hub_chat.conversations(id) ON DELETE CASCADE,
    root_message_id BIGINT NOT NULL REFERENCES app_workspace_hub_chat.conversation_messages(id) ON DELETE CASCADE,
    user_id         UUID NOT NULL,
    last_read_seq   BIGINT NOT NULL DEFAULT 0,
    following       BOOLEAN NOT NULL DEFAULT true,
    muted           BOOLEAN NOT NULL DEFAULT false,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (conversation_id, root_message_id, user_id)
);

CREATE INDEX IF NOT EXISTS idx_ws_conv_thread_reads_user
    ON app_workspace_hub_chat.conversation_thread_reads (user_id, conversation_id)
    WHERE following = true;

-- 6. agent_profiles
CREATE TABLE IF NOT EXISTS app_workspace_hub_chat.agent_profiles (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id         UUID NOT NULL,
    space_id       UUID,
    space_slug     TEXT NOT NULL DEFAULT '',
    slug           TEXT NOT NULL,
    name           TEXT NOT NULL,
    kind           TEXT NOT NULL DEFAULT 'internal' CHECK (kind IN ('internal', 'external_acp', 'external_mcp', 'webhook_bot', 'service')),
    engine         TEXT NOT NULL DEFAULT 'pi' CHECK (engine IN ('pi', 'mcp', 'webhook') OR engine ~ '^(acp|cli):[a-z0-9_-]{1,32}$'),
    model_alias    TEXT,
    billing_mode   TEXT NOT NULL DEFAULT 'byok_api' CHECK (billing_mode IN ('byok_api', 'byos_subscription', 'local_free')),
    node_selector  JSONB NOT NULL DEFAULT '{}'::jsonb,
    persona_md     TEXT NOT NULL DEFAULT '',
    avatar_ref     TEXT,
    capabilities   JSONB NOT NULL DEFAULT '{}'::jsonb,
    tool_scope     JSONB NOT NULL DEFAULT '{}'::jsonb,
    default_policy JSONB NOT NULL DEFAULT '{}'::jsonb,
    status         TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    created_by     UUID,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (org_id, slug)
);

CREATE INDEX IF NOT EXISTS idx_ws_agent_profiles_space
    ON app_workspace_hub_chat.agent_profiles (space_id, status);

-- ============================================================================
-- Multi-Tenant Row-Level Security (ENABLE + FORCE RLS across all 6 tables)
-- ============================================================================
ALTER TABLE app_workspace_hub_chat.conversation_groups ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_hub_chat.conversation_groups FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_conv_groups_tenant ON app_workspace_hub_chat.conversation_groups;
CREATE POLICY p_ws_conv_groups_tenant ON app_workspace_hub_chat.conversation_groups
    USING (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    )
    WITH CHECK (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    );

ALTER TABLE app_workspace_hub_chat.conversations ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_hub_chat.conversations FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_conversations_tenant ON app_workspace_hub_chat.conversations;
CREATE POLICY p_ws_conversations_tenant ON app_workspace_hub_chat.conversations
    USING (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    )
    WITH CHECK (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    );

ALTER TABLE app_workspace_hub_chat.conversation_participants ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_hub_chat.conversation_participants FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_conv_participants_tenant ON app_workspace_hub_chat.conversation_participants;
CREATE POLICY p_ws_conv_participants_tenant ON app_workspace_hub_chat.conversation_participants
    USING (
        EXISTS (
            SELECT 1 FROM app_workspace_hub_chat.conversations c
            WHERE c.id = conversation_id
              AND (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR c.org_id::text = current_setting('fdbase.org_id', true))
              AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR c.space_id::text = current_setting('fdbase.space_id', true))
        )
    )
    WITH CHECK (
        EXISTS (
            SELECT 1 FROM app_workspace_hub_chat.conversations c
            WHERE c.id = conversation_id
              AND (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR c.org_id::text = current_setting('fdbase.org_id', true))
              AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR c.space_id::text = current_setting('fdbase.space_id', true))
        )
    );

ALTER TABLE app_workspace_hub_chat.conversation_messages ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_hub_chat.conversation_messages FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_conv_messages_tenant ON app_workspace_hub_chat.conversation_messages;
CREATE POLICY p_ws_conv_messages_tenant ON app_workspace_hub_chat.conversation_messages
    USING (
        EXISTS (
            SELECT 1 FROM app_workspace_hub_chat.conversations c
            WHERE c.id = conversation_id
              AND (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR c.org_id::text = current_setting('fdbase.org_id', true))
              AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR c.space_id::text = current_setting('fdbase.space_id', true))
        )
    )
    WITH CHECK (
        EXISTS (
            SELECT 1 FROM app_workspace_hub_chat.conversations c
            WHERE c.id = conversation_id
              AND (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR c.org_id::text = current_setting('fdbase.org_id', true))
              AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR c.space_id::text = current_setting('fdbase.space_id', true))
        )
    );

ALTER TABLE app_workspace_hub_chat.conversation_thread_reads ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_hub_chat.conversation_thread_reads FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_conv_thread_reads_tenant ON app_workspace_hub_chat.conversation_thread_reads;
CREATE POLICY p_ws_conv_thread_reads_tenant ON app_workspace_hub_chat.conversation_thread_reads
    USING (
        EXISTS (
            SELECT 1 FROM app_workspace_hub_chat.conversations c
            WHERE c.id = conversation_id
              AND (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR c.org_id::text = current_setting('fdbase.org_id', true))
              AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR c.space_id::text = current_setting('fdbase.space_id', true))
        )
    )
    WITH CHECK (
        EXISTS (
            SELECT 1 FROM app_workspace_hub_chat.conversations c
            WHERE c.id = conversation_id
              AND (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR c.org_id::text = current_setting('fdbase.org_id', true))
              AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR c.space_id::text = current_setting('fdbase.space_id', true))
        )
    );

ALTER TABLE app_workspace_hub_chat.agent_profiles ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_hub_chat.agent_profiles FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_agent_profiles_tenant ON app_workspace_hub_chat.agent_profiles;
CREATE POLICY p_ws_agent_profiles_tenant ON app_workspace_hub_chat.agent_profiles
    USING (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    )
    WITH CHECK (
        (NULLIF(current_setting('fdbase.org_id', true), '') IS NULL OR org_id::text = current_setting('fdbase.org_id', true))
        AND (NULLIF(current_setting('fdbase.space_id', true), '') IS NULL OR space_id IS NULL OR space_id::text = current_setting('fdbase.space_id', true))
    );
