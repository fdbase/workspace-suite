# 协作项目 (`workspace-projects`)

面向 FDBase 空间的项目认知与白盒记忆独立边车插件：提供租户/空间/项目三级零信任 RBAC、多态 `fdb://` 关联、受控项目记忆全生命周期（提案/审批/驳回/归档/过期/版本 Diff）、确定性 7 段式 AI 上下文包（含 L2-07 `ext-pm` Section 7 联动）及内嵌 Tone UI v1.3 沙箱前端。

*（遵循 ADR-0008 / DECISIONS #29 职责边界：专职项目认知与白盒记忆，不重复实现 `ext-pm` 看板/甘特排期。）*

[English README](README.md)

## 核心特性

- **独立 PostgreSQL Schema 隔离（`app_workspace_projects`）**：隔离管理 `projects`、`project_members`、`project_links`、`project_memory` 4 张表（含 `source_links` 与 `search_tokens` GIN 索引），零跨 `public` 物理外键。
- **零信任多租户与三级 RBAC**：强制校验 `OrgID`、空间 `SpaceRoles`/`SpaceSlug`、公开频道 `channel_public` 降权只读与 `owner`/`editor`/`viewer` 角色矩阵；拦截自审（`proposed_by != approver_id`）与非法状态跃迁（仅 `proposed` 可审批/驳回），保护私有项目最后一位 Owner。
- **受控项目记忆治理**：支持 7 类结构化记忆的提案、审批、取代、驳回、归档、过期时间（`expires_at`）、版本 Diff 对比，以及 `resource.upserted` / `resource.deleted` 自动标脏（`stale=true`）。
- **确定性 7 段式上下文包与 `fdb.context.provider`**：按 Token 预算输出 `brief`、`decisions`、`constraints`、`glossary`、`sources`（经 ACL 过滤）、`sessions`、`tasks`（经 L2-07 `QueryInterface` 动态聚合 `ext-pm` 工作项）并保留 L1 安全不变量与可复现 `PackHash`，暴露 `context.build` / `context.provide` Wire 回调。
- **SQL 鉴权前置全文检索与 URI 解析**：在 SQL `LIMIT` 之前完成租户/空间/私有成员过滤并检索 `project_memory.search_tokens`，支持解析 `fdb://<space>/workspace-projects/{project|memory}/<id>`。
- **内嵌 L2 Tone UI 沙箱前端（`/apps/workspace-projects/*`）**：`//go:embed` 零 CDN 静态资产，严格兼容 `sandbox="allow-scripts allow-forms"` 与 `MessageChannel` `api_proxy`。

## 独立运行

```bash
CGO_ENABLED=0 go build -o bin/workspace-projects ./workspace-projects/cmd
FDBASE_WIRE_ENDPOINT=ws://127.0.0.1:8080/api/v1/ext/wire/ws \
FDBASE_PLUGIN_TOKEN=<token> \
./bin/workspace-projects -health-addr :18103
```
