# FDBase 官方办公协作套件 (`github.com/fdbase/workspace-suite`)

面向 [FDBase](https://github.com/fdbase/fdbase) 的官方进程外办公协作边车套件 —— 基于 **`extsdk v0.10.0`**、《[FDBase 扩展开发规范 v1](https://github.com/fdbase/fdbase/blob/main/docs/EXTENSION_STANDARD.md)》（`DECISIONS #24`）、L2-02 `app_schema` 隔离协议与 L2-03 `/apps/<slug>/*` 沙盒静态代理（`ADR-0006` 方案 B），按「一物一插件」拆分为 4 个独立子插件。每个插件内置零外部 CDN 的 **Tone UI v1.3** 亮/暗双色 Web UI（通过 `MessageChannel` `api_proxy` 协议与主壳通信），装上边车后浏览器端开箱即用、零断档。

[English README](README.md)

## 包含插件（4 款）

| 插件目录 | 隔离 Schema（表数） | L2-03 Web UI 入口 | 核心能力 |
| :--- | :--- | :--- | :--- |
| [`workspace-calendar`](workspace-calendar/) | `app_workspace_calendar`（5 表） | `/apps/workspace-calendar/index.html` | 周/月日程视图、事件增删改查、RFC 5545 `.ics` 导出、`space.deleted` 清理、`fdb://<space>/workspace-calendar/event/<id>` 解析 |
| [`workspace-meetings`](workspace-meetings/) | `app_workspace_meetings`（3 表） | `/apps/workspace-meetings/index.html` | 会议列表、纪要/笔记/转写查看与保存、行动项勾选、`DECISIONS #26` 签名 `scoped-ticket` / `vfs-stream` 音频附件上传与播放 |
| [`workspace-projects`](workspace-projects/) | `app_workspace_projects`（4 表） | `/apps/workspace-projects/index.html` | 项目空间、私有成员权限、多态 `fdb://` 资源关联、受控项目记忆提案/审批与自动标脏、Token 预算上下文包预览 |
| [`workspace-hub-chat`](workspace-hub-chat/) | `app_workspace_hub_chat`（6 表） | `/apps/workspace-hub-chat/index.html` | 频道与私聊列表、消息流、未读游标与标记已读、`DECISIONS #20` 公开频道最小可见交集守卫、多 Agent 无头编排触发 |

## 一键接管与边车挂载（生产 `/opt/fdbase` 与标准 Compose）

### 1. 零停机接管存量数据表（存量升级可选）

若从旧版单仓升级，先在宿主机执行 `migrate-adopt-external` 将存量业务表通过 `ALTER TABLE ... SET SCHEMA` 无损迁入独立隔离 Schema：

```bash
for slug in workspace-calendar workspace-meetings workspace-projects workspace-hub-chat; do
  fdbase migrate-adopt-external --plugin "$slug"
done
```

4 个边车启动时自动按 `FDBASE_APP_SCHEMA_DSN` → `FDBASE_PLUGIN_DATABASE_URL` → `DATABASE_URL` 优先级建连，并在所有连接上强制限定 `search_path=app_workspace_<slug>`，平滑对接接管后的存量表与全新隔离 Schema。

### 2. 一键挂载到现有 `fdbase-prod` 控制面（`/opt/fdbase`）

```bash
export FDBASE_DOCKER_NETWORK=fdbase-prod_fdbase-internal   # 默认适配 fdbase-prod；可按需覆写
export FDBASE_GATEWAY_URL=http://fdbase:8080              # 自动推导 ws://.../api/v1/ext/wire/ws
export FDBASE_PLUGIN_TOKEN=<你的插件令牌>
export DATABASE_URL=postgres://<用户>:<密码>@postgres:5432/fdbase?sslmode=disable

docker compose -f deploy/docker-compose.workspace.yml up -d
```

若需在无 `fdbase-prod` 网络的环境中独立拉起，可先创建本地网络（`docker network create fdbase-local && export FDBASE_DOCKER_NETWORK=fdbase-local`）。

所有容器均以非 root `UID 10002:10002` 运行，默认启用 `read_only: true`、`cap_drop: [ALL]`、`no-new-privileges:true` 与 `/healthz` 健康检查。

## 本地校验与打包

```bash
# 代码静态检查与 -race 并发单测（5/5 包）
GOPROXY=https://proxy.golang.org,direct CGO_ENABLED=0 go vet ./...
GOPROXY=https://proxy.golang.org,direct go test -race -count=1 ./...

# 校验全部清单、SVG 图标、双语 README、SQL Schema 隔离与仓库卫生
python3 scripts/validate_manifests.py

# 打包确定性分架构 Tier 2 .fdbpkg 安装包（输出至 dist/）
bash scripts/pack-all.sh --plugins all --targets linux/amd64,linux/arm64,darwin/arm64 --version 0.9.0
```

## 开源许可

Apache License 2.0 — 版权所有 © 2026 **宁波星核创智科技有限公司（Ningbo Xinghe Chuangzhi Technology Co., Ltd.）**。详见 [LICENSE](LICENSE) 与 [NOTICE](NOTICE)。
