# Workspace Meetings (`workspace-meetings`)

Meeting notes, action items, scene templates/rules, attachments, and signed `scoped-ticket` / `vfs-stream` audio streaming (`DECISIONS #26`) for FDBase spaces.

[简体中文说明](README.zh-CN.md)

## Features

- **Isolated PostgreSQL Schema (`app_workspace_meetings`)**: Owns `meetings`, `meeting_rules`, and `meeting_attachments` with zero physical foreign keys to `public.*` and zero biometric voiceprint tables (BIPA/GDPR/PIPL compliant).
- **Out-of-Band Audio Streaming (`scoped-ticket` / `vfs-stream`)**: Issues short-lived HMAC-SHA256 signed tickets bound to `meeting_id`, `space_slug`, `actor_id`, and `operation` (`audio_upload` / `audio_download`) so large audio streams never buffer through JSON-RPC.
- **Notes & Action Items**: Manage raw transcripts, user notes, enhanced summaries, and structured action items via HTTP and Agent/MCP tools.
- **URI Resolution & Search**: Resolves `fdb://<space>/workspace-meetings/meeting/<id>` and supports space-scoped full-text search.

## Running Standalone

```bash
CGO_ENABLED=0 go build -o bin/workspace-meetings ./workspace-meetings/cmd
FDBASE_WIRE_ENDPOINT=ws://127.0.0.1:8080/api/v1/ext/wire/ws \
FDBASE_PLUGIN_TOKEN=<token> \
MEETINGS_TICKET_SECRET=<hmac-secret> \
./bin/workspace-meetings -health-addr :18102
```
