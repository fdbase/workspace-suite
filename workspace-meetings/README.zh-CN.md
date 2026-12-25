# 协作会议 (`workspace-meetings`)

面向 FDBase 空间的会议纪要、ASR 转写与 WAV 自动分片、双墨 AI/确定性纪要增强、发言人精修、多格式导出、纯 Go 附件解析、保留期自动清理与 DECISIONS #26 宿主签名 `scoped-ticket` / `vfs-stream` 音频流独立边车插件。

[English README](README.md)

## 核心特性

- **独立 PostgreSQL Schema 隔离（`app_workspace_meetings`）**：隔离管理 `meetings`、`meeting_rules`、`meeting_attachments` 3 张表，零跨 `public` 物理外键，且严禁跨会议声纹生物特征表（符合 BIPA/GDPR/PIPL）。
- **严格多租户与空间 ACL 鉴权**：全量 HTTP 路由、Agent/MCP 工具、搜索与 URI 解析均强制校验 `Principal`（`OrgID`、`SpaceRoles`/`SpaceSlug`、`Role` 与 `Scopes`）。
- **宿主 DECISIONS #26 音频流契约**：通过宿主 `POST /api/v1/spaces/{slug}/files/scoped-ticket` 申请短时效单文件票据，并经 `/api/v1/ext/vfs-stream/{ticket}` 带外传输音频（无本地伪造 HMAC 密钥、无 JSON-RPC Base64 缓冲）。
- **ASR 转写与 WAV 无损分片**：兼容 OpenAI Whisper `/v1/audio/transcriptions`，超 20 MiB PCM WAV 自动按帧边界分片并单调拼接毫秒级时间戳。
- **双墨纪要增强与跨会议 Recipe**：内置 5 套场景模板（`general`、`sales`、`review`、`interview`、`weekly`）与自定义模板，支持可选 LLM 增强并优雅降级至确定性引擎，切换模板绝不覆盖手写笔记 `user_notes_md`。
- **发言人/片段精修、多格式导出与附件解析**：支持单会发言人改名、逐字稿片段精修、Markdown/SRT/WebVTT/JSON 导出、纯 Go 解析 `.srt`/`.vtt`/`.docx`/`.pdf`/`.md`/`.txt` 附件、行动项推送至业务表/项目与 `burn_24h`/`burn_7d` 过期原料清理。
- **嵌入式 Tone UI v1.3 沙箱前端**：通过 `/apps/workspace-meetings/index.html` 提供严格 CSP 隔离的 L2 iframe 界面，全程经 MessageChannel `api_proxy` 通信。

## 独立运行

```bash
CGO_ENABLED=0 go build -o bin/workspace-meetings ./workspace-meetings/cmd
FDBASE_WIRE_ENDPOINT=ws://127.0.0.1:8080/api/v1/ext/wire/ws \
FDBASE_GATEWAY_URL=http://127.0.0.1:8080 \
FDBASE_PLUGIN_TOKEN=<token> \
./bin/workspace-meetings -health-addr :18102
```
