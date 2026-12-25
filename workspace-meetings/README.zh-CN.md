# 协作会议 (`workspace-meetings`)

面向 FDBase 空间的纯 Apache-2.0 独立边车会议插件：完整提供 ADR-0011 Step 1–3 纯软件语音插件与企业声纹治理、专属热词与纠错飞轮、跨设备三层去重采集与显式晋升门禁、诚实 7 态检索与 HITL 本体动作提案、双墨 AI/确定性纪要增强、多格式导出、纯 Go 附件解析、保留期自动清理与 DECISIONS #26 宿主签名 `scoped-ticket` / `vfs-stream` 音频流能力。

[English README](README.md)

## 核心特性

- **独立 PostgreSQL Schema 隔离（`app_workspace_meetings`，11 张表）**：隔离管理 `meetings`、`meeting_rules`、`meeting_attachments`、`org_voiceprint_policies`、`speaker_voiceprints`、`voiceprint_prototypes`、`asr_glossary_terms`、`asr_evolution_candidates`、`capture_sessions`、`audio_segments`、`meeting_action_proposals` 共 11 张表，零跨 `public` 物理外键；同时兼容全新 PG17 建表与 `migrate-adopt-external` 非 owner 角色（`role_app_workspace_meetings`）接管存量表。
- **ADR-0011 Step 1 — 租户受控声纹与热词词库**：租户级 `org_voiceprint_policies`（默认 `disabled` 零生物特征，支持 `personal_only` / `org_opt_in`）、多原型声纹（上限 12 个原型 + EMA 质心 + 被遗忘权一键硬删）、0-GPU 认领发言人（`asr.reprocess`）、Top-24 动态热词/纠错词库与 `evolve-diff` 纠错审批飞轮。
- **ADR-0011 Step 2 — 跨设备采集去重与显式晋升**：支持 `desktop_dual_track > mobile_ios = mobile_android > usb_watch > omi_ble > webhook` 优先级裁决与 L1/L2/L3（`env32:v1` 音频包络余弦相似度）三层去重、扩展来源枚举（含 `tencent_meeting`、`external_sync`），以及显式跨空间晋升门禁（剥离原音频、说话人脱敏、PII 脱敏、声纹策略门禁）。
- **ADR-0011 Step 3 — 诚实 7 态检索与 HITL 本体动作提案**：确定性 7 态检索（`found|truncated|not_found|disabled|privacy_off|no_permission|no_coverage`）、CJK 双字切词 + 英文 FTS（`< 512 KiB` 上限）、`coverage_gaps` 漏录区间识别、防注入 `<untrusted_meeting_transcript>` 数据围栏、毫秒证据锚定（`#t=start_ms-end_ms` + 15 秒回放窗口 + `tone.blocks/v1` 审批预览卡）与 `approval.decided` 幂等单次执行。
- **严格多租户与空间 ACL 鉴权**：全量 HTTP 路由、Agent/MCP 工具、搜索（`ext:workspace-meetings`）与 URI 解析均强制校验 `Principal`。
- **宿主 DECISIONS #26 音频流契约**：通过宿主 `POST /api/v1/spaces/{slug}/files/scoped-ticket` 申请短时效单文件票据，并经 `/api/v1/ext/vfs-stream/{ticket}` 带外传输音频。
- **嵌入式 Tone UI v1.3 沙箱前端**：通过 `/apps/workspace-meetings/index.html` 提供严格 CSP 隔离的 L2 iframe 界面，内置「会议工作台」「声纹与热词」「采集与晋升」「诚实检索与动作提案」四大视图，全程经 MessageChannel `api_proxy` 通信。

## 独立运行

```bash
CGO_ENABLED=0 go build -o bin/workspace-meetings ./workspace-meetings/cmd
FDBASE_WIRE_ENDPOINT=ws://127.0.0.1:8080/api/v1/ext/wire/ws \
FDBASE_GATEWAY_URL=http://127.0.0.1:8080 \
FDBASE_PLUGIN_TOKEN=<token> \
./bin/workspace-meetings -health-addr :18102
```
