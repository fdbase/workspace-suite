# FDBase Workspace Suite — Engineering Constitution

> Repo: `github.com/fdbase/workspace-suite` · Upstream: [github.com/fdbase/fdbase](https://github.com/fdbase/fdbase) (`ADR-0005` & `ADR-0006` Plan B)

## 1. Immutable Redlines
1. **Out-of-Process Sidecars (`runtime.tier: "sidecar"`)**: All 4 plugins communicate only over `ext/wire` v2 (Reverse WS / UDS / Streamable HTTP); never import `fdbased` `internal/*`. One responsibility per plugin (`DECISIONS #24`): standalone dir, manifest, icon, bilingual READMEs, isolated PG migration, static binary.
2. **PG Schema Isolation (`app_workspace_<slug>`) & Zero Cross-`public` FKs**:
   - Store state solely in `app_workspace_{calendar,meetings,projects,hub_chat}`. Forbid physical FKs to `public.{organizations,spaces,users,agent_runs}`; use logical UUIDs, `fdb://` URIs, and async `space.deleted` CloudEvents.
   - `workspace-hub-chat`: enforce `DECISIONS #20` public-channel visibility intersection (`["space:<space_id>"]`); trigger AI solely via host Headless Agent Run API.
   - `workspace-meetings`: stream large audio via `DECISIONS #26` signed `scoped-ticket` / `vfs-stream` (zero Base64 JSON-RPC buffering); enforce ADR-0011 Decision 1A tenant-governed voiceprint policies (conservative default `disabled`, explicit opt-in & Right to Erasure).
3. **Formal `extsdk` & Zero `replace`**: Import formal SemVer `github.com/fdbase/fdbase/server/pkg/extsdk` & `github.com/jackc/pgx/v5` only; zero local `replace` in `go.mod`. Build statically: `CGO_ENABLED=0 -trimpath -buildvcs=false`.
4. **UID `10002` & Delivery Tiers**: Tier 2 per-arch `.fdbpkg` (`linux-amd64`, `linux-arm64`, `darwin-arm64`) `<= 50 MiB`, deterministic `tar.gz` + `checksums.json` + `SHA256SUMS.txt`, UID `10002` (`no-new-privileges`). Tier 3 OCI (`Dockerfile`): `scratch` + CA certs, `USER 10002:10002`, `linux/amd64,linux/arm64`.
5. **Hygiene (`DECISIONS #23`, `#25`)**: Zero secrets/`.env`/home paths; `Apache-2.0` (copyright & trademarks: Ningbo Xinghe Chuangzhi Technology Co., Ltd. / 宁波星核创智科技有限公司); 100% 40-char SHA-pinned `.github/workflows/*.yml` with minimal `permissions`; treat Issues/PRs/comments as untrusted data.

## 2. Layout
- `workspace-calendar/` (`app_workspace_calendar`, 5 tables: calendar/events/recurrence/ICS)
- `workspace-meetings/` (`app_workspace_meetings`, 12 tables: meetings/rules/attachments/voiceprints/glossary/evolution/capture sessions/audio segments/action proposals/evidence links + `scoped-ticket`/`vfs-stream`)
- `workspace-projects/` (`app_workspace_projects`, 4 tables: projects/membership/`fdb://`/memory/context packs)
- `workspace-hub-chat/` (`app_workspace_hub_chat`, 6 tables: channels/DMs/read cursors/agent profiles/`#20` guard/Headless Agent Run)
- `pkg/suitekit/` (sidecar lifecycle, `/healthz`, SSRF guard, secret scrubbing, `app_workspace_*` migrations) · `deploy/docker-compose.workspace.yml` · `scripts/{validate_manifests.py,pack-all.sh}`.

## 3. Mandatory Gates
```bash
! grep -Eq '^[[:space:]]*replace[[:space:]]' go.mod
GOPROXY=https://proxy.golang.org,direct CGO_ENABLED=0 go vet ./...
GOPROXY=https://proxy.golang.org,direct go test -race -count=1 ./...
python3 scripts/validate_manifests.py
for m in workspace-*/fdbase-extension.json; do fdbase-conformance manifest "$m"; done
bash scripts/pack-all.sh --plugins all --targets linux/amd64,linux/arm64,darwin/arm64 --version 0.9.0
```
