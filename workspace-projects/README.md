# Workspace Projects (`workspace-projects`)

Project spaces, private membership control, polymorphic `fdb://` resource links, governed project memory (`propose -> approve -> supersede`), and deterministic AI Context Pack assembly for FDBase spaces.

[简体中文说明](README.zh-CN.md)

## Features

- **Isolated PostgreSQL Schema (`app_workspace_projects`)**: Owns `projects`, `project_members`, `project_links`, and `project_memory` with zero physical foreign keys to `public.*`.
- **Governed Project Memory**: Structured memory items (`decision`, `constraint`, `fact`, `glossary`, `stakeholder`, `lesson`, `open_question`) with propose/approve/supersede lifecycle and automatic stale marking on `resource.upserted` / `resource.deleted` events.
- **Deterministic Context Pack API**: Assembles budgeted context fragments (`brief`, active memories, pinned `fdb://` links) for Agent runs via `projects.context_pack` and `GET /projects/{id}/context-pack`.
- **URI Resolution & Search**: Resolves `fdb://<space>/workspace-projects/project/<id>` with private project membership enforcement.

## Running Standalone

```bash
CGO_ENABLED=0 go build -o bin/workspace-projects ./workspace-projects/cmd
FDBASE_WIRE_ENDPOINT=ws://127.0.0.1:8080/api/v1/ext/wire/ws \
FDBASE_PLUGIN_TOKEN=<token> \
./bin/workspace-projects -health-addr :18103
```
