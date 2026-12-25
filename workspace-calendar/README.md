# Workspace Calendar (`workspace-calendar`)

Shared team calendars, recurring events, reminders, and RFC 5545 `.ics` export for FDBase spaces, running as a standalone non-root sidecar plugin over `ext/wire` v2.

[简体中文说明](README.zh-CN.md)

## Features

- **Isolated PostgreSQL Schema (`app_workspace_calendar`)**: Stores `calendars`, `calendar_events`, `event_occurrences`, `calendar_sync_outbox`, and `calendar_reminder_dispatches` with zero physical foreign keys to `public.*`.
- **Event Lifecycle & ICS Export**: Full calendar and event CRUD via HTTP and Agent/MCP tools, automatic occurrence materialization, sync outbox enqueueing, and standard RFC 5545 `.ics` export.
- **URI Resolution & Search**: Resolves `fdb://<space>/workspace-calendar/event/<id>` and supports space-scoped full-text search.
- **Space Lifecycle Hygiene**: Subscribes to `space.deleted` CloudEvents to purge deleted space calendars and events asynchronously.

## Running Standalone

```bash
CGO_ENABLED=0 go build -o bin/workspace-calendar ./workspace-calendar/cmd
FDBASE_WIRE_ENDPOINT=ws://127.0.0.1:8080/api/v1/ext/wire/ws \
FDBASE_PLUGIN_TOKEN=<token> \
DATABASE_URL=postgres://fdbase_workspace:<password>@127.0.0.1:5432/fdbase?sslmode=disable \
./bin/workspace-calendar -health-addr :18101
```
