# Workspace Hub Chat (`workspace-hub-chat`)

Multi-user channels, DMs, sidebar groups, per-user thread read cursors, and multi-agent rooms running as an isolated FDBase sidecar plugin (`ADR-0006` Plan B).

[简体中文说明](README.zh-CN.md)

## Features

- **Isolated PostgreSQL Schema (`app_workspace_hub_chat`, 6 Tables)**: Owns `conversation_groups`, `conversations`, `conversation_participants`, `conversation_messages`, `conversation_thread_reads`, and `agent_profiles` with zero physical foreign keys to `public.*` and **zero coupling to host `agent_runs`**.
- **DECISIONS #20 Minimal Public-Channel Visibility Guard**: Whenever a conversation has `visibility == "space"` (public `#channel`), effective access principals are strictly narrowed to `["space:<space_id>"]` even for `owner`/`admin` callers so private documents can never leak into public channels.
- **Headless Agent Run API Integration**: Dispatches AI inference via `POST <host_api_url>/api/v1/agent/runs` with guarded visibility context and reconciles completion via `agent.run.finished` CloudEvents using soft `run_id` UUID references.
- **URI Resolution & Search**: Resolves `fdb://<space>/workspace-hub-chat/conversation/<id>` and `fdb://<space>/workspace-hub-chat/agent/<slug>` with strict private-thread ACL enforcement.

## Running Standalone

```bash
CGO_ENABLED=0 go build -o bin/workspace-hub-chat ./workspace-hub-chat/cmd
FDBASE_WIRE_ENDPOINT=ws://127.0.0.1:8080/api/v1/ext/wire/ws \
FDBASE_HOST_API_URL=http://127.0.0.1:8080 \
FDBASE_PLUGIN_TOKEN=<token> \
./bin/workspace-hub-chat -health-addr :18104
```
