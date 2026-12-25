# FDBase Official Workspace Suite (`github.com/fdbase/workspace-suite`)

Official out-of-process collaborative workspace suite for [FDBase](https://github.com/fdbase/fdbase) — 4 standalone sidecar plugins built on **`extsdk v0.10.0`**, [FDBase Extension Standard v1](https://github.com/fdbase/fdbase/blob/main/docs/EXTENSION_STANDARD.md), L2-02 `app_schema` isolation, and L2-03 `/apps/<slug>/*` sandboxed Tone UI v1.3 Web UIs (`ADR-0006` Plan B). Each plugin owns its own isolated PostgreSQL schema (`app_workspace_<slug>`), zero cross-`public` physical foreign keys, static binary with `//go:embed` Tone UI v1.3 static assets (zero external CDNs), `fdbase-extension.json`, `icon.svg`, and bilingual user guides.

[简体中文说明](README.zh-CN.md)

## Included Plugins (4)

| Plugin | Schema (Tables) | L2-03 Web UI Entry | Core Capabilities |
| :--- | :--- | :--- | :--- |
| [`workspace-calendar`](workspace-calendar/) | `app_workspace_calendar` (5) | `/apps/workspace-calendar/index.html` | Week/month schedule grid, event CRUD, RFC 5545 `.ics` export, `space.deleted` cleanup, `fdb://<space>/workspace-calendar/event/<id>` resolution |
| [`workspace-meetings`](workspace-meetings/) | `app_workspace_meetings` (3) | `/apps/workspace-meetings/index.html` | Meeting list, Markdown summary/notes/transcript editor, interactive action-item checklist, `DECISIONS #26` signed `scoped-ticket` / `vfs-stream` audio upload & playback |
| [`workspace-projects`](workspace-projects/) | `app_workspace_projects` (4) | `/apps/workspace-projects/index.html` | Project spaces, private membership ACL, polymorphic `fdb://` links, governed project memory propose/approve panel with stale detection, budgeted AI Context Pack |
| [`workspace-hub-chat`](workspace-hub-chat/) | `app_workspace_hub_chat` (6) | `/apps/workspace-hub-chat/index.html` | Team channels & DMs, message streams, unread read cursors, `DECISIONS #20` public-channel minimal visibility guard, Headless Agent Run orchestration trigger |

## One-Command Adoption & Sidecar Mount (Production `/opt/fdbase` & Compose)

### 1. Adopt Existing Tables into Isolated `app_workspace_<slug>` Schemas (Optional Upgrade)

If upgrading an existing FDBase deployment that previously stored legacy workspace tables in `public`, run the zero-downtime `SET SCHEMA` adoption command on the host before starting the sidecars:

```bash
for slug in workspace-calendar workspace-meetings workspace-projects workspace-hub-chat; do
  fdbase migrate-adopt-external --plugin "$slug"
done
```

Every sidecar automatically connects via `FDBASE_APP_SCHEMA_DSN` (falling back to `FDBASE_PLUGIN_DATABASE_URL` then `DATABASE_URL`) and pins every connection strictly to `search_path=app_workspace_<slug>`.

### 2. Attach All 4 Sidecars to `fdbase-prod` (`/opt/fdbase`)

```bash
export FDBASE_DOCKER_NETWORK=fdbase-prod_fdbase-internal   # default; override for custom networks
export FDBASE_GATEWAY_URL=http://fdbase:8080              # auto-derives ws://.../api/v1/ext/wire/ws
export FDBASE_PLUGIN_TOKEN=<your-plugin-token>
export DATABASE_URL=postgres://<user>:<password>@postgres:5432/fdbase?sslmode=disable

docker compose -f deploy/docker-compose.workspace.yml up -d
```

For standalone local testing without an existing `fdbase-prod_fdbase-internal` network, create a network first (`docker network create fdbase-local && export FDBASE_DOCKER_NETWORK=fdbase-local`).

All containers run strictly as non-root `UID 10002:10002` with `read_only: true`, `cap_drop: [ALL]`, `no-new-privileges:true`, and built-in `/healthz` probes.

## Standard Plugin Folder Structure

```text
workspace-<slug>/
├── fdbase-extension.json   # ManifestV2 (schemaVersion: fdbase.ext/v2, http.assets + L2 uiSlots)
├── icon.svg                # Square static SVG icon (48x48, <= 16 KiB)
├── README.md               # English user guide
├── README.zh-CN.md         # Chinese user guide
├── migrations/
│   └── 0001_init.sql       # Isolated app_workspace_<slug> schema, 0 cross-public FKs
├── ui/
│   ├── index.html          # Zero-CDN Tone UI v1.3 single-page app (strict L2-03 CSP)
│   └── app.js              # MessageChannel api_proxy client & UI logic
├── cmd/
│   └── main.go             # Static sidecar entrypoint (FDBASE_APP_SCHEMA_DSN + /healthz)
├── store.go                # Store interface + MemoryStore + pgx/v5 PGStore
├── plugin.go               # wireclient v2 Tool/Search/Resource/Event/HTTP + /apps/<slug>/* assets
└── plugin_test.go          # Comprehensive unit, CSP/UI & -race tests
```

## Local Verification & Packaging

```bash
# Vet and race-test all 5 packages
GOPROXY=https://proxy.golang.org,direct CGO_ENABLED=0 go vet ./...
GOPROXY=https://proxy.golang.org,direct go test -race -count=1 ./...

# Validate manifests, icons, READMEs, SQL isolation & repository hygiene
python3 scripts/validate_manifests.py

# Build deterministic Tier 2 .fdbpkg archives into dist/
bash scripts/pack-all.sh --plugins all --targets linux/amd64,linux/arm64,darwin/arm64 --version 0.9.0
```

## License

Apache License 2.0 — Copyright © 2026 **Ningbo Xinghe Chuangzhi Technology Co., Ltd. (宁波星核创智科技有限公司)**. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
