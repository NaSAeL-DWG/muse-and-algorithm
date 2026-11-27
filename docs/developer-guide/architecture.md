# 架构与模块

## 运行结构

系统采用单仓库、前端与 Go 主服务独立工程。主服务提供 HTTP、WebSocket、文字前审、配额和发布事务，SQLite 保存权威业务数据。local 模式使用私有媒体目录；remote 模式连接独立国内执行器，浏览器直连私有桶短链。

```mermaid
flowchart LR
  H[参与者 H5] --> E[同源入口]
  S[现场大屏] --> E
  A[管理后台] --> E
  E -->|静态资源| V[Vue 构建产物]
  E -->|/api 与 /ws| G[Go / Gin 服务]
  G --> D[(SQLite)]
  G -->|local| M[私有图片目录]
  G -->|文字前审 / 模型发现| P[供应商]
  G -->|remote 内部HTTP| N[国内 Go 执行器]
  N -->|生图 / 图片审核| P
  N --> C[私有 COS / LHCOS]
  H -->|签名链接| C
  S -->|签名链接| C
```

开发入口由 Vite 托管，`/api` 和 `/ws` 代理到 Go；生产入口由 Nginx 托管静态资源及代理路径。前后端分机时保持浏览器访问同一个公开入口，部署配置见[部署与运维](./deployment-and-operations.md)。当前运行方式使用单应用实例，任务队列与数据库连接策略围绕这一前提组织。

## 技术基线

| 范围 | 当前实现 | 版本来源 |
| --- | --- | --- |
| 前端 | Vue 3、TypeScript、Vite 7、Vue Router | [package.json](../../frontend/package.json)及锁文件 |
| 样式与组件 | Tailwind CSS 4、CSS 变量、Naive UI | 前端依赖及 `src/style.css` |
| 后端 | Go `1.27.3`、Gin、原生 HTTP server | [go.mod](../../backend/go.mod) |
| 数据库 | `database/sql`、`modernc.org/sqlite`、goose | 后端模块与嵌入 SQL |
| 实时通信 | 浏览器 WebSocket、`coder/websocket` | HTTP 快照增量与持久化发布事件 |
| 媒体 | Go image、JPEG/PNG 编码、WebP 解码 | `internal/media` |
| 日志 | `slog` JSON 标准输出、进程内有界缓冲 | `internal/logmonitor` |

## 目录与职责

| 目录或文件 | 职责与关键入口 |
| --- | --- |
| [salon.mjs](../../salon.mjs) | 开发 CLI：准备依赖、构建、初始化、启动监督及状态/日志/停止 |
| [backend/cmd/server/main.go](../../backend/cmd/server/main.go) | 加载环境、打开数据库、校验结构、读取秘密、组装应用、HTTP 生命周期 |
| `backend/cmd/bootstrap` / `cmd/migrate` / `cmd/probe` / `cmd/migrate-media` | 首次秘密初始化、独立迁移、供应商能力检查、停服媒体迁移 |
| [backend/internal/transport](../../backend/internal/transport/application.go) | 路由、JSON 绑定、Cookie/CSRF、身份、媒体响应和 WebSocket |
| [backend/internal/application](../../backend/internal/application/types.go) | 业务服务、事务、任务调度、审核、配置、事件、导出与归档 |
| [backend/internal/ai](../../backend/internal/ai/provider.go) | OpenAI/华为云 MaaS 生成、模型发现、单次供应商请求、错误分类、Key 池、严格审核解析、关键词归一化 |
| [backend/internal/media](../../backend/internal/media/media.go) | 图片验证、下载、派生图、存储 key、素材池及清单 |
| [backend/internal/domestic](../../backend/internal/domestic/client.go) | 国内节点连接、内部 DTO、有界上传与短链校验 |
| [distributed-trial/domestic-node](../../distributed-trial/domestic-node/go.mod) | 独立国内执行器；`formal_*.go` 提供正式任务、图片审核、素材、海报及诊断 |
| [backend/internal/store](../../backend/internal/store/database.go) | 数据库连接、结构版本校验和基础活动查询 |
| [backend/internal/logmonitor](../../backend/internal/logmonitor/logs.go) | 安全日志投影、1000 条环形缓冲、增量游标 |
| [backend/migrations](../../backend/migrations/embed.go) | 版本化业务 SQL 与嵌入迁移，当前结构版本为 `6`（含配额、远程媒体、实时日志与人机认证迁移） |
| [frontend/src/router.ts](../../frontend/src/router.ts) | 当前活动、历史活动、大屏、后台及未匹配路由 |
| `frontend/src/views` / `admin` / `components` | 三端视图、后台面板和作品/海报/装饰组件 |
| `frontend/src/api` / `realtime` / `composables` | 契约类型、HTTP 客户端、画廊同步和反馈状态 |
| `scripts` / `deploy` / `fixtures/fallback` | 验收与备份脚本、部署定义、已检查示例素材 |

`application` 当前按职责拆分同一 Go 包，SQL 事务与状态变更位于该层。`transport` 负责 HTTP 输入与输出，`ai` 和 `media` 承担外部调用和文件处理。理解业务时优先从应用方法及其测试进入，再查看调用适配器。

## 服务启动与退出

[server 入口](../../backend/cmd/server/main.go)依次执行：加载服务端环境、`store.Open`、`store.CheckSchema`、`ReadSecrets`、`application.New`、`App.Start`，然后启动 `http.Server`。迁移由独立命令执行，服务启动与就绪检查只校验迁移版本。

`application.New` 提供 `Options.Generate`、`Moderate`、`Download` 与 `Node` 边界。未配置 Node 时使用本地适配器；配置后生成和图片审核交给国内节点，文字前审仍在主服务。首次业务初始化写入默认生成、审核及精选词库版本，活动和素材由后台配置。

服务接收中断或终止信号后调用 `BeginShutdown`，关闭新任务受理并取消工作生命周期，再对 HTTP 执行限时关闭，等待 worker 收尾并释放资源。持久化任务供下次启动恢复，目标操作系统的信号与退出时限需按实际部署环境验证。

## 功能修改的落点

| 修改目标 | 主要位置 | 一并检查 |
| --- | --- | --- |
| 新增活动字段或画风规则 | `application/content.go`、迁移、对应后台面板 | OpenAPI、公开字段投影、版本冲突 |
| 活动 API 配额 | `application/quota.go`、`jobs.go`、`worker.go`、`ActivityPanel.vue` | 预占/消费事务、UNKNOWN 恢复、配额版本、数值权限与图库快照 |
| 生成协议或供应商 | `ai/provider.go`、`application/generation.go` | 单次请求边界、受理不确定性、图片下载范围 |
| 模型列表与配置连接 | `ai/models.go`、`application/models.go`、`admin/ConfigPanel.vue` | 展示版本、根地址与凭据隔离、查询取消、草稿能力测试 |
| 审核协议或规则 | `ai/moderation.go`、`application/worker.go`、`moderation.go` | 严格解析、持久化预算、复审与发布条件 |
| 作品管理 | `application/artworks.go`、`transport/application.go` | 状态版本、审计、事件及私有媒体授权 |
| 国内媒体与海报 | `application/remote.go`、`poster.go`、`domestic/client.go`、国内 `formal_*.go` | 固定任务编号、快照、短链授权、二维码版本及恢复 |
| 旧媒体迁移与归档 | `application/media_migration.go`、`remote_archive.go` | 停服、检查点、索引事务和原文件归档 |
| 大屏展示与断线恢复 | `realtime/gallery.ts`、`useScreen.ts`、`ScreenView.vue` | 事件去重、快照、撤展中断及离线固定内容 |
| 运行日志 | `logmonitor/logs.go`、`application/logs.go`、`LogsPanel.vue` | 固定消息与属性白名单、容量及游标语义 |

数据及任务机制见[后端数据与任务流程](./backend-and-jobs.md)，联调权限见[接口契约与权限](./api-and-security.md)。
