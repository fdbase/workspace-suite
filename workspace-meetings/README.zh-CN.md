# 协作会议 (`workspace-meetings`)

面向 FDBase 空间的会议纪要、行动项、转写规则、附件与签名 `scoped-ticket` / `vfs-stream` 音频流（`DECISIONS #26`）独立边车插件。

[English README](README.md)

## 核心特性

- **独立 PostgreSQL Schema 隔离（`app_workspace_meetings`）**：隔离管理 `meetings`、`meeting_rules`、`meeting_attachments` 3 张表，零跨 `public` 物理外键，且严禁跨会议声纹生物特征表（符合 BIPA/GDPR/PIPL）。
- **带外音频流契约（`scoped-ticket` / `vfs-stream`）**：签发短时效 HMAC-SHA256 签名票据，严格绑定 `meeting_id`、`space_slug`、`actor_id` 与操作类型（`audio_upload`/`audio_download`），彻底杜绝大音频经 JSON-RPC Base64 缓冲。
- **纪要与行动项管理**：提供 HTTP 与 Agent/MCP 工具管理转写稿、人工笔记、AI 增强纪要与结构化行动项。
- **URI 解析与全文检索**：解析 `fdb://<space>/workspace-meetings/meeting/<id>` 并支持按空间过滤的全文搜索。

## 独立运行

```bash
CGO_ENABLED=0 go build -o bin/workspace-meetings ./workspace-meetings/cmd
FDBASE_WIRE_ENDPOINT=ws://127.0.0.1:8080/api/v1/ext/wire/ws \
FDBASE_PLUGIN_TOKEN=<token> \
MEETINGS_TICKET_SECRET=<hmac-secret> \
./bin/workspace-meetings -health-addr :18102
```
