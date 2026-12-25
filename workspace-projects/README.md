# Workspace Projects (`workspace-projects`)

Project cognition, zero-trust membership & tenant RBAC, polymorphic `fdb://` links, governed project memory (`propose -> approve / reject / archive / supersede / expiry / diff`), and deterministic 7-section AI Context Pack assembly with L2-07 `ext-pm` Section 7 integration.

*(Scope boundary per ADR-0008 / DECISIONS #29: focuses strictly on project cognition & white-box memory; task Kanban/Gantt execution belongs to `ext-pm`.)*

[简体中文说明](README.zh-CN.md)

## Features

- **Isolated PostgreSQL Schema (`app_workspace_projects`)**: Owns `projects`, `project_members`, `project_links`, and `project_memory` (with GIN indexes on `source_links` and `search_tokens`) and zero physical foreign keys to `public.*`.
- **Zero-Trust Tenant, Space & Project RBAC**: Enforces `OrgID` tenant isolation, `SpaceRoles`/`SpaceSlug` ACLs, DECISIONS #20 `channel_public` read-only downgrade, and `owner`/`editor`/`viewer` project role matrix. Protects the last owner of private projects and blocks self-approval (`proposed_by != approver_id`) and invalid state transitions (`status == 'proposed'`).
- **Governed Project Memory**: Full CRUD for all 7 kinds (`decision`, `constraint`, `fact`, `glossary`, `stakeholder`, `lesson`, `open_question`) including propose, approve, reject, archive, expiry (`expires_at`), unified diff, and automatic stale marking on `resource.upserted` / `resource.deleted`.
- **Canonical 7-Section Context Pack & `fdb.context.provider`**: Assembles deterministic, token-budgeted Context Packs (`brief`, `decisions`, `constraints`, `glossary`, `sources`, `sessions`, `tasks`) with verbatim L1 invariants, ACL-filtered sources, L2-07 `QueryInterface` (`work_item`) integration for `ext-pm`, reproducible SHA-256 `PackHash`, and ext/wire v2 `context.build` / `context.provide` callbacks.
- **SQL-Filtered Full-Text Search & URI Resolution**: Searches `projects` and active non-expired `project_memory.search_tokens` with tenant/space/private authorization applied in SQL before `LIMIT`; resolves `fdb://<space>/workspace-projects/{project|memory}/<id>`.
- **Embedded L2 Tone UI Iframe (`/apps/workspace-projects/*`)**: Zero-CDN Tone UI v1.3 frontend served via `//go:embed`, strictly compatible with `sandbox="allow-scripts allow-forms"` over `MessageChannel` `api_proxy`.

## Running Standalone

```bash
CGO_ENABLED=0 go build -o bin/workspace-projects ./workspace-projects/cmd
FDBASE_WIRE_ENDPOINT=ws://127.0.0.1:8080/api/v1/ext/wire/ws \
FDBASE_PLUGIN_TOKEN=<token> \
./bin/workspace-projects -health-addr :18103
```
