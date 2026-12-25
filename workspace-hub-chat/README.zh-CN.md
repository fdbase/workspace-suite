# 协作频道与编排室 (`workspace-hub-chat`)

面向 FDBase 空间的多人频道、私聊、侧栏分组、线程未读游标与多 Agent 编排室独立边车插件（`ADR-0006` 方案 B）。

[English README](README.md)

## 核心特性

- **独立 PostgreSQL Schema 隔离（`app_workspace_hub_chat`，6 张表）**：隔离管理 `conversation_groups`、`conversations`、`conversation_participants`、`conversation_messages`、`conversation_thread_reads`、`agent_profiles`，零跨 `public` 物理外键，**零耦合主仓 `agent_runs` 表**。
- **`DECISIONS #20` 公开频道最小可见交集守卫**：凡 `visibility == "space"` 的公开频道，即使发起人是 `owner`/`admin`，仍强制将有效权限主体收缩为 `["space:<space_id>"]`，从根源杜绝私密文档泄露至公开频道。
- **主仓 Headless Agent Run API 集成**：通过 `POST <host_api_url>/api/v1/agent/runs` 触发推理，仅在消息中保存软引用 `run_id` UUID，并通过订阅 `agent.run.finished` CloudEvents 异步回填最终答复。
- **URI 解析与安全检索**：解析 `fdb://<space>/workspace-hub-chat/conversation/<id>` 与 `fdb://<space>/workspace-hub-chat/agent/<slug>`，严格隔离私聊可见性。

## 独立运行

```bash
CGO_ENABLED=0 go build -o bin/workspace-hub-chat ./workspace-hub-chat/cmd
FDBASE_WIRE_ENDPOINT=ws://127.0.0.1:8080/api/v1/ext/wire/ws \
FDBASE_HOST_API_URL=http://127.0.0.1:8080 \
FDBASE_PLUGIN_TOKEN=<token> \
./bin/workspace-hub-chat -health-addr :18104
```
