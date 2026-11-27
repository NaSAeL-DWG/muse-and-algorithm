<div align="center">

# 缪斯与算法 · Muse & Algorithm

面向校园与现场活动的数字艺术 AI 创作沙龙系统

[![Vue 3](https://img.shields.io/badge/Frontend-Vue%203%20%2B%20TypeScript-42b883?style=flat-square)](./frontend/package.json)
[![Go 1.27](https://img.shields.io/badge/Backend-Go%201.27%20%2B%20Gin-00add8?style=flat-square)](./backend/go.mod)
[![SQLite](https://img.shields.io/badge/Database-SQLite%20(modernc)-003b57?style=flat-square)](./backend/migrations)
[![Docker](https://img.shields.io/badge/Deploy-Docker%20Compose-2496ed?style=flat-square)](./deploy/compose.yaml)
[![License: MIT](https://img.shields.io/badge/License-MIT-d4af37?style=flat-square)](./LICENSE)

[快速开始](#快速开始) · [用户文档](./docs/user-guide/README.md) · [开发文档](./docs/developer-guide/README.md) · [API 契约](./docs/openapi.yaml) · [安全策略](./SECURITY.md)

</div>

---

**「缪斯与算法」** 是一套为校园沙龙、展厅工作坊与互动展览设计的全栈数字艺术画廊系统。参与者通过手机 H5 扫码免注册提交文字描述与画风，系统经内容审核与 AI 创作后生成作品与可保存收藏海报，通过发布条件的作品即时同步至现场大屏逐一揭幕，活动主办方与管理员可通过后台完成配置、控场、巡视与数据归档。

## 核心特性

- **三端同源协同**：参与者 H5（`/`）、现场大屏（`/screen`）、管理员后台（`/admin`）统一通过同源入口提供服务，Cookie、CSRF 与 WebSocket 保持同源安全边界。
- **匿名会话与任务恢复**：参与者无需注册即可创作，同一浏览器可恢复进行中的任务与历史创作记录，支持幂等防重提交。
- **多源生成与灵感盲盒**：支持 OpenAI 兼容文生图接口、华为云 MaaS（如 `qwen-image`）以及预先检查的本地「灵感盲盒」图库；支持多 API Key 轮询、429 单凭据冷却与可配置鉴权失败隔离。
- **活动级 API 配额与自动回退**：按活动配置生图配额（默认无限制），受理预占、有效入库扣减；配额耗尽或被预占占满时自动平滑回退至本地图库。
- **三道可配置内容安全防线**：支持独立开关「关键词前审（内置精选中文词库 + 自定义词）」「AI 文本前审」「AI 图片后审」，任务遵循提交时配置快照；支持发布后人工巡视、撤展（含原因透传作者）、误撤恢复与显式自动复审。
- **多供应商人机验证**：支持腾讯验证码与阿里云 PNVS 图形认证，后台可热更新供应商与凭据、执行体验验证并查看认证统计与历史记录。
- **大屏实时揭幕与离线保护**：基于原生 WebSocket + HTTP 增量游标恢复，支持 6 秒中央揭幕队列、积压自动降级直入画墙、撤展即时清空与失联超时后切换固定预检素材。
- **双模式媒体与海报生成**：
  - **Local 模式（默认单机）**：私有本地目录存储 + 权限校验传图（或 Nginx `X-Accel-Redirect`），浏览器 Canvas 生成 `1080px` 宽高清收藏海报。
  - **Remote 模式（跨节点 + 对象存储）**：主服务衔接独立国内执行节点（`distributed-trial/domestic-node`）对接私有 COS/LHCOS，浏览器通过短期签名短链直接展示与下载原图/服务端合成海报。
- **应急控场与开箱即用 CLI**：管理员可一键切换至「应急模式」（切回已检查图库 + 强制开启关键词前审 + 关闭 AI 审核）；本地开发内置 `node salon.mjs` 一键启动、状态、日志与重启管理。

## 系统架构

```mermaid
flowchart LR
  H[参与者 H5 /] --> E[同源入口 Vite / Nginx]
  S[现场大屏 /screen] --> E
  A[管理后台 /admin] --> E

  E -->|静态资源| V[Vue 3 + TypeScript]
  E -->|/api/* 与 /ws| G[Go / Gin 主服务]

  G --> D[(SQLite WAL)]
  G -->|人机票据核验| C[腾讯验证码 / 阿里云 PNVS]
  G -->|文字前审 / 模型列表| P[AI 供应商]
  G -->|local 模式| M[私有媒体目录]
  G -->|remote 模式 /internal/v1| N[国内 Go 执行节点]

  N -->|生图 / 图片审核 / 海报| P
  N --> O[(私有对象存储 COS / LHCOS)]
  H -->|短期签名短链| O
  S -->|短期签名短链| O
```

## 页面入口一览

| 路由 | 面向角色 | 主要能力 |
| --- | --- | --- |
| `/` | 参与者 | 浏览当前开放活动、提交文字与画风、查看进度与「我的创作记录」、下载作品与海报、浏览公开馆藏 |
| `/activities/:activityId` | 访客 / 参与者 | 访问指定历史活动（已结束活动保留公开馆藏只读访问） |
| `/screen` | 现场大屏 | 馆藏画墙展示、新作品排队揭幕、WebSocket 实时同步与断线自动恢复、失联离线展示保护 |
| `/admin` | 管理员 | 活动与配额、画风预设、AI 绘图与审核配置、人机认证管理、关键词与素材池、巡视撤展、实时日志、应急与归档 |
| `/privacy`、`/terms` | 所有用户 | 隐私协议与使用条款 |

## 快速开始

### 环境要求

- **一键本地运行**：[Node.js](https://nodejs.org/) `>= 22.12.0`、[Go](https://go.dev/) `1.27.3`
- **容器化部署**：Docker Engine 与 Docker Compose `>= 2.24`
- **辅助脚本（可选）**：Python 3（使用备份或验收脚本；重新生成示例素材需安装 Pillow）

### 方式一：本地一键启动（推荐体验与开发）

在仓库根目录执行：

```bash
# 复制环境模板（按需配置，初次体验本地图库可保持默认）
cp .env.example .env

# 安装前端依赖、构建 Go 服务、初始化凭据与数据库并启动前后端
node salon.mjs
```

首次启动会在终端输出随机生成的管理员密码（也可提前在 `.env` 或环境变量中指定 `GALLERY_ADMIN_PASSWORD`）。就绪后访问：

- 参与者入口：`http://127.0.0.1:5173/`
- 现场大屏：`http://127.0.0.1:5173/screen`
- 管理后台：`http://127.0.0.1:5173/admin`

常用管理命令：

```bash
node salon.mjs status   # 查看运行状态与地址
node salon.mjs logs     # 查看前后端最近日志
node salon.mjs restart  # 重建后端并重启服务（保留数据与凭据）
node salon.mjs stop     # 停止开发服务
```

### 方式二：Docker Compose 部署

在仓库根目录执行：

```bash
cp .env.example .env
# 按需编辑 .env 中的 GALLERY_ALLOWED_ORIGINS、GALLERY_COOKIE_SECURE 等参数

# 首次初始化 secrets.json 并获取管理员密码
docker compose -f deploy/compose.yaml --profile setup run --build bootstrap

# 迁移数据库并启动 backend 与 nginx web 服务
docker compose -f deploy/compose.yaml up -d --build
```

默认监听 `http://127.0.0.1:8088`（生产环境建议置于 HTTPS 反向代理后，并将 `GALLERY_COOKIE_SECURE` 设为 `true`）。

### 首次活动配置（5 步走）

1. 打开 `/admin`，使用初始化得到的管理员密码登录。
2. 在「活动」面板创建并开放第一场活动，按需填写说明、二维码图片地址及 API 生图配额。
3. 在「画风」面板使用内置 8 套画风预设一键填入并保存。
4. 在「素材池」上传 `fixtures/fallback/` 提供的示例 PNG（或自备图片）并勾选已检查登记。
5. 在「绘图与审核」中先选择「灵感盲盒」或配置真实的 AI 绘图/审核供应商「保存并生效」，即可回到首页提交创作并打开 `/screen` 观察揭幕效果。

## 文档导航

仓库文档分为面向使用者的**用户文档**与面向工程人员的**开发/运维文档**：

### 用户文档（主办方 / 管理员 / 参与者）

| 文档 | 内容说明 |
| --- | --- |
| [用户文档首页](./docs/user-guide/README.md) | 角色导览与文档索引 |
| [零基础快速上手](./docs/user-guide/quick-start.md) | 启动服务、登录后台与完成第一场活动配置 |
| [管理员操作手册](./docs/user-guide/admin-manual.md) | 活动生命周期、配额、画风、AI/图库配置、审核与复审、人机验证、巡视撤展、应急与日志完整指引 |
| [参与者与现场大屏指南](./docs/user-guide/participant-and-screen.md) | H5 创作、记录恢复、海报保存与现场大屏揭幕/离线保护说明 |
| [常见问题 FAQ](./docs/user-guide/faq.md) | 登录、Origin 校验、配额回退、模型连通与大屏排障 |

### 开发与运维文档

| 文档 | 内容说明 |
| --- | --- |
| [文档总览](./docs/README.md) | 全库文档导航 |
| [开发文档索引](./docs/developer-guide/README.md) | 架构边界与开发维护准则 |
| [开发环境与工程工作流](./docs/developer-guide/setup-and-workflow.md) | CLI、前后端分离启动、环境变量、OpenAPI 生成、单测与浏览器回归 |
| [系统架构与模块职责](./docs/developer-guide/architecture.md) | 进程拓扑、目录入口、启动退出生命周期与扩展落点 |
| [后端数据与任务流程](./docs/developer-guide/backend-and-jobs.md) | SQLite 表结构、迁移、任务状态机、租约、重试、配额与发布事务 |
| [接口契约与安全权限](./docs/developer-guide/api-and-security.md) | 会话、CSRF/Origin、媒体授权、人机验证、WebSocket 与安全日志 |
| [前端实现与实时状态](./docs/developer-guide/frontend-and-realtime.md) | 三端页面、状态恢复、揭幕队列、离线保护与 Canvas 海报 |
| [双节点媒体与海报](./docs/developer-guide/dual-node-media.md) | remote 模式、国内执行器、短链签名与旧媒体迁移 |
| [部署与运维指南](./docs/developer-guide/deployment-and-operations.md) | 独立部署、Nginx/systemd、Docker Compose、双节点接入、备份恢复与 Go TLS 基线 |
| [OpenAPI 接口契约](./docs/openapi.yaml) | 完整 REST API 规范 |

### 产品与技术规格

| 文档 | 内容说明 |
| --- | --- |
| [产品边界](./docs/specs/product-boundary.md) | 业务流程、配额、容量目标、大屏与应急行为定义 |
| [审核系统规格](./docs/specs/moderation-spec.md) | 审核开关组合、词库、AI JSON Schema 协议、状态流转与复审规则 |
| [技术架构与选型](./docs/specs/architecture-decisions.md) | 工程边界与关键技术选型依据 |
| [人机认证管理方案](./docs/specs/captcha-design.md) | 多供应商人机认证与后台管理设计 |
| [国内节点与对象存储方案](./docs/specs/domestic-node-design.md) | 国内执行器与 COS/LHCOS 存储选型分析 |
| [双节点验证台指南](./docs/specs/dual-node-testbench.md) | 独立验证台与对象存储自测说明 |

## 目录结构

```text
.
├── backend/                  # Go 主服务（API、任务队列、审核、配额、SQLite 迁移、本地媒体）
├── frontend/                 # Vue 3 + TypeScript + Naive UI 三端单页应用与 Playwright 测试
├── distributed-trial/        # 独立国内执行器（domestic-node）及双节点联调验证台（main-node/web）
├── deploy/                   # Docker Compose、Nginx 与 systemd 模板
├── docs/                     # 用户文档、开发文档、产品与技术规格、OpenAPI 契约
├── fixtures/fallback/        # 开箱即用的原创几何示例图片与清单
├── scripts/                  # 停服备份恢复、HTTP 全链路验收、负载与双节点联调脚本
├── salon.mjs                 # 本地一键开发启动 CLI
└── .env.example              # 环境变量配置模板
```

## 自定义品牌与站点信息

在公开部署前，可按实际主办方信息调整以下位置（均为纯展示文案与可选链接）：

1. **页脚版权与组织链接**：位于 [`frontend/src/views/HomeView.vue`](./frontend/src/views/HomeView.vue) 底部 `<footer class="salon-footer">`（默认示例版权行与官网链接，可替换为你的组织名称或移除外链）。
2. **使用条款与隐私协议**：位于 [`frontend/src/views/LegalView.vue`](./frontend/src/views/LegalView.vue)，可补充组织联系方式；若自行接入第三方统计工具，请同步更新「访问统计与性能分析」说明。
3. **浏览器布局测试断言**：若修改了页脚链接文案，请同步更新 [`frontend/tests/browser/home-layout.spec.ts`](./frontend/tests/browser/home-layout.spec.ts)。

## 开源致谢与第三方声明

- **精选中文词库**：基于 [LDNOOBW](https://github.com/LDNOOBW/List-of-Dirty-Naughty-Obscene-and-Otherwise-Bad-Words) 精选适配，依据 CC BY 4.0 许可分发，署名与完整许可文本见 [`backend/internal/ai/lexicon/ATTRIBUTION.md`](./backend/internal/ai/lexicon/ATTRIBUTION.md)。
- **网页字体**：前端内嵌 Bodoni Moda 与 Noto Serif SC，许可文件位于 [`frontend/public/licenses/`](./frontend/public/licenses/)。
- **人机认证脚本**：阿里云 PNVS 官方网页加载器 `ct4.js` 位于 [`frontend/public/vendor/aliyun-captcha/`](./frontend/public/vendor/aliyun-captcha/)，保留原版权标识与校验说明。

## 开源许可

本项目以 [MIT License](./LICENSE) 开源发布。
