# FDBase Official Workspace Suite (`github.com/fdbase/workspace-suite`)

Official out-of-process collaborative workspace suite for [FDBase](https://github.com/fdbase/fdbase) — 4 standalone sidecar plugins built on the [FDBase Extension Standard v1](https://github.com/fdbase/fdbase/blob/main/docs/EXTENSION_STANDARD.md) and `ext/wire` v2 (`ADR-0006` Plan B). Each plugin owns its own isolated PostgreSQL schema (`app_workspace_<slug>`), zero cross-`public` physical foreign keys, static binary, `fdbase-extension.json`, `icon.svg`, and bilingual user guides.

[简体中文说明](README.zh-CN.md)

## Included Plugins (4)

| Plugin | Schema (Tables) | Core Capabilities |
| :--- | :--- | :--- |
| [`workspace-calendar`](workspace-calendar/) | `app_workspace_calendar` (5) | Calendars, events, recurrence occurrences, sync outbox, reminder dispatches, RFC 5545 `.ics` export, `space.deleted` cleanup, `fdb://<space>/workspace-calendar/event/<id>` resolution |
| [`workspace-meetings`](workspace-meetings/) | `app_workspace_meetings` (3) | Meetings, transcription rules, attachments, notes & action items, `DECISIONS #26`-style signed `scoped-ticket` / `vfs-stream` audio streaming, `fdb://<space>/workspace-meetings/meeting/<id>` resolution |
| [`workspace-projects`](workspace-projects/) | `app_workspace_projects` (4) | Projects, private membership, `fdb://` resource links, propose/approve/supersede project memory with automatic stale marking, budgeted Context Pack API, `fdb://<space>/workspace-projects/project/<id>` resolution |
| [`workspace-hub-chat`](workspace-hub-chat/) | `app_workspace_hub_chat` (6) | Team channels, DMs, sidebar groups, thread read cursors, agent room profiles, `DECISIONS #20` public-channel minimal visibility intersection guard, Headless Agent Run API trigger (zero coupling to host `agent_runs`) |

## Quick Start (Docker Compose)

Attach all 4 workspace sidecars to a running `fdbased` instance with one command:

```bash
export FDBASE_WIRE_ENDPOINT=ws://fdbase:8080/api/v1/ext/wire/ws
export FDBASE_PLUGIN_TOKEN=<your-plugin-token>
export FDBASE_HOST_API_URL=http://fdbase:8080
export WORKSPACE_PG_DSN=postgres://fdbase_workspace:<password>@postgres:5432/fdbase?sslmode=disable

docker compose -f deploy/docker-compose.workspace.yml up -d
```

All containers run strictly as non-root `UID 10002:10002` with `cap_drop: [ALL]` and `no-new-privileges:true`.

## Standard Plugin Folder Structure

```text
workspace-<slug>/
├── fdbase-extension.json   # ManifestV2 (schemaVersion: fdbase.ext/v2)
├── icon.svg                # Square static SVG icon (48x48, <= 16 KiB)
├── README.md               # English user guide
├── README.zh-CN.md         # Chinese user guide
├── migrations/
│   └── 0001_init.sql       # Isolated app_workspace_<slug> schema, 0 cross-public FKs
├── cmd/
│   └── main.go             # Static sidecar entrypoint (flags/env + /healthz + wireclient)
├── store.go                # Store interface + MemoryStore + pgx/v5 PGStore
├── plugin.go               # wireclient v2 Tool/Search/Resource/Event/HTTP handlers
└── plugin_test.go          # Comprehensive unit & -race tests
```

## Local Verification & Packaging

```bash
# Vet and race-test all packages
GOPROXY=https://proxy.golang.org,direct CGO_ENABLED=0 go vet ./...
GOPROXY=https://proxy.golang.org,direct go test -race -count=1 ./...

# Validate manifests, icons, READMEs, SQL isolation & repository hygiene
python3 scripts/validate_manifests.py

# Build deterministic Tier 2 .fdbpkg archives into dist/
bash scripts/pack-all.sh --plugins all --targets linux/amd64,linux/arm64,darwin/arm64 --version 0.9.0
```

## License

Apache License 2.0 — Copyright © 2026 **Ningbo Xinghe Chuangzhi Technology Co., Ltd. (宁波星核创智科技有限公司)**. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
