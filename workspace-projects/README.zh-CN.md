# 协作项目 (`workspace-projects`)

面向 FDBase 空间的项目管理、私有成员权限控制、多态 `fdb://` 关联、受控项目记忆（提案/审批/取代）与确定性 AI 上下文包独立边车插件。

[English README](README.md)

## 核心特性

- **独立 PostgreSQL Schema 隔离（`app_workspace_projects`）**：隔离管理 `projects`、`project_members`、`project_links`、`project_memory` 4 张表，零跨 `public` 物理外键。
- **受控项目记忆治理**：支持决策、约束、事实、术语等记忆的提案 → 审批 → 取代全流程，并在收到上游 `resource.upserted` / `resource.deleted` 事件时自动将关联记忆标脏（`stale=true`）。
- **确定性上下文包接口**：按 Token 预算拼装项目简介、活跃记忆与置顶资源链接，通过工具 `projects.context_pack` 与 HTTP `GET /projects/{id}/context-pack` 提供给 AI 推理。
- **URI 解析与全文检索**：解析 `fdb://<space>/workspace-projects/project/<id>` 并严格执行私有项目成员可见性校验。

## 独立运行

```bash
CGO_ENABLED=0 go build -o bin/workspace-projects ./workspace-projects/cmd
FDBASE_WIRE_ENDPOINT=ws://127.0.0.1:8080/api/v1/ext/wire/ws \
FDBASE_PLUGIN_TOKEN=<token> \
./bin/workspace-projects -health-addr :18103
```
