# FDBase 官方办公协作套件 (`github.com/fdbase/workspace-suite`)

面向 [FDBase](https://github.com/fdbase/fdbase) 的官方进程外办公协作边车套件 —— 严格遵循《[FDBase 扩展开发规范 v1](https://github.com/fdbase/fdbase/blob/main/docs/EXTENSION_STANDARD.md)》（`DECISIONS #24`）与 `ADR-0006` 方案 B，按「一物一插件」拆分为 4 个独立子插件。每个插件拥有独立的 PostgreSQL Schema（`app_workspace_<slug>`）、零跨 `public` 物理外键、静态 Go 二进制、标准清单、图标与双语用户文档。

[English README](README.md)

## 包含插件（4 款）

| 插件目录 | 隔离 Schema（表数） | 核心能力 |
| :--- | :--- | :--- |
| [`workspace-calendar`](workspace-calendar/) | `app_workspace_calendar`（5 表） | 日历、日程事件、重复展开实例、同步发件箱、提醒派发、RFC 5545 `.ics` 导出、`space.deleted` 清理、`fdb://<space>/workspace-calendar/event/<id>` 解析 |
| [`workspace-meetings`](workspace-meetings/) | `app_workspace_meetings`（3 表） | 会议纪要、转写模板/规则、附件管理、行动项、`DECISIONS #26` 风格签名 `scoped-ticket` / `vfs-stream` 音频流契约、`fdb://<space>/workspace-meetings/meeting/<id>` 解析 |
| [`workspace-projects`](workspace-projects/) | `app_workspace_projects`（4 表） | 项目空间、私有成员权限、多态 `fdb://` 关联、提案/审批/取代结构化项目记忆与自动标脏、Token 预算上下文包接口、`fdb://<space>/workspace-projects/project/<id>` 解析 |
| [`workspace-hub-chat`](workspace-hub-chat/) | `app_workspace_hub_chat`（6 表） | 团队频道、私聊、侧栏分组、线程未读游标、Agent 编排室配置、`DECISIONS #20` 公开频道最小可见交集守卫、调用主仓 Headless Agent Run API（零耦合主仓 `agent_runs` 表） |

## 一键 Compose 启动

一条命令将 4 个办公协作边车挂载至运行中的 `fdbased`：

```bash
export FDBASE_WIRE_ENDPOINT=ws://fdbase:8080/api/v1/ext/wire/ws
export FDBASE_PLUGIN_TOKEN=<你的插件令牌>
export FDBASE_HOST_API_URL=http://fdbase:8080
export WORKSPACE_PG_DSN=postgres://fdbase_workspace:<密码>@postgres:5432/fdbase?sslmode=disable

docker compose -f deploy/docker-compose.workspace.yml up -d
```

所有容器均以非 root `UID 10002:10002` 运行，默认启用 `cap_drop: [ALL]` 与 `no-new-privileges:true`。

## 本地校验与打包

```bash
# 代码静态检查与 -race 并发单测
GOPROXY=https://proxy.golang.org,direct CGO_ENABLED=0 go vet ./...
GOPROXY=https://proxy.golang.org,direct go test -race -count=1 ./...

# 校验全部清单、SVG 图标、双语 README、SQL Schema 隔离与仓库卫生
python3 scripts/validate_manifests.py

# 打包确定性分架构 Tier 2 .fdbpkg 安装包（输出至 dist/）
bash scripts/pack-all.sh --plugins all --targets linux/amd64,linux/arm64,darwin/arm64 --version 0.9.0
```

## 开源许可

Apache License 2.0 — 版权所有 © 2026 **宁波星核创智科技有限公司（Ningbo Xinghe Chuangzhi Technology Co., Ltd.）**。详见 [LICENSE](LICENSE) 与 [NOTICE](NOTICE)。
