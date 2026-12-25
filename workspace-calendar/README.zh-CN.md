# 协作日历 (`workspace-calendar`)

面向 FDBase 空间的团队共享日历、日程事件、提醒派发与 RFC 5545 `.ics` 导出插件，以独立非 root 边车进程通过 `ext/wire` v2 接入主控台。

[English README](README.md)

## 核心特性

- **独立 PostgreSQL Schema 隔离（`app_workspace_calendar`）**：完整隔离管理 `calendars`、`calendar_events`、`event_occurrences`、`calendar_sync_outbox`、`calendar_reminder_dispatches` 5 张表，零跨 `public` 物理外键。
- **日程全生命周期与 ICS 导出**：提供 HTTP 与 Agent/MCP 工具接口，支持日历/事件 CRUD、重复实例展开、同步发件箱入队以及标准 RFC 5545 `.ics` 导出。
- **URI 解析与全文检索**：支持 `fdb://<space>/workspace-calendar/event/<id>` 资源解析与按空间过滤的全文搜索。
- **空间级联清理**：订阅 `space.deleted` CloudEvents，在空间删除时自动异步清理关联日历数据。

## 独立运行

```bash
CGO_ENABLED=0 go build -o bin/workspace-calendar ./workspace-calendar/cmd
FDBASE_WIRE_ENDPOINT=ws://127.0.0.1:8080/api/v1/ext/wire/ws \
FDBASE_PLUGIN_TOKEN=<token> \
DATABASE_URL=postgres://fdbase_workspace:<password>@127.0.0.1:5432/fdbase?sslmode=disable \
./bin/workspace-calendar -health-addr :18101
```
