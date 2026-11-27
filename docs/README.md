# 项目文档总览

「缪斯与算法」采用 Vue 3 + TypeScript 前端与 Go 后端，为校园及线下活动提供 AI 文生图、创意题跋海报和现场实时大屏画廊。

## 用户文档（面向主办方、管理员与参与者）

| 文档 | 内容 | 查阅时机 |
| --- | --- | --- |
| [用户文档首页](./user-guide/README.md) | 按角色划分的使用指引 | 首次接触项目或组织活动 |
| [零基础快速上手](./user-guide/quick-start.md) | 本地一键启动、Docker 启动与 5 分钟活动初始化 | 快速体验系统完整流程 |
| [管理员操作手册](./user-guide/admin-manual.md) | 活动配额、画风预设、AI/图库、审核复审、人机验证、巡视撤展与实时日志 | 筹备活动与现场后台控场 |
| [参与者与现场大屏指南](./user-guide/participant-and-screen.md) | 扫码创作、任务恢复、海报下载、大屏排队揭幕与离线保护 | 现场布置大屏或引导参与者 |
| [常见问题 FAQ](./user-guide/faq.md) | 登录报错、配额回退、模型与验证码故障排查 | 遇到运行或配置问题时 |

## 开发与运维文档

| 文档 | 内容 | 查阅时机 |
| --- | --- | --- |
| [开发技术文档索引](./developer-guide/README.md) | 模块边界、阅读顺序与开发约束 | 接手开发或规划新功能 |
| [开发环境与工程工作流](./developer-guide/setup-and-workflow.md) | 一键启动 CLI、前后端分离运行、环境变量、测试矩阵与发布规范 | 本地开发与提交验证 |
| [系统架构与模块职责](./developer-guide/architecture.md) | 进程拓扑、目录入口、生命周期与修改落点 | 定位代码位置 |
| [后端数据与任务流程](./developer-guide/backend-and-jobs.md) | 数据模型、迁移、任务状态机、租约、重试、配额与发布事务 | 修改后端业务逻辑 |
| [接口契约与安全权限](./developer-guide/api-and-security.md) | HTTP 规范、会话/CSRF/Origin、媒体授权、人机验证、WS 与安全日志 | 接口联调与权限审查 |
| [前端实现与实时状态](./developer-guide/frontend-and-realtime.md) | 三端页面、状态恢复、揭幕队列、离线保护与 Canvas 海报 | 开发前端交互与大屏 |
| [双节点媒体与海报](./developer-guide/dual-node-media.md) | remote 模式、国内执行器、短链授权与旧媒体迁移 | 部署或排查跨节点媒体 |
| [部署与运维指南](./developer-guide/deployment-and-operations.md) | 独立部署、Nginx/systemd、Docker Compose、双节点接入与备份恢复 | 生产部署与运维 |
| [OpenAPI 契约](./openapi.yaml) | 公开、参与者与管理员 HTTP 接口定义 | 联调与生成前端类型 |

## 产品与技术规格

| 文档 | 内容 | 查阅时机 |
| --- | --- | --- |
| [产品边界](./specs/product-boundary.md) | 参与者流程、活动周期、API 生图配额、容量、大屏、应急与留档 | 核对产品规则 |
| [审核系统规格](./specs/moderation-spec.md) | 三个审核开关、词库、AI 协议、状态流转与复审规则 | 实现审核与内容控制 |
| [技术架构与选型](./specs/architecture-decisions.md) | 工程边界、技术栈选型与数据一致性依据 | 理解架构决策 |
| [多供应商人机认证与后台管理方案](./specs/captcha-design.md) | 腾讯与阿里图形认证、热更新、统计与历史设计 | 扩展人机认证 |
| [腾讯云国内节点与对象存储方案](./specs/domestic-node-design.md) | 国内节点与 LHCOS/COS 存储边界及设计依据 | 评估云存储与跨区架构 |
| [LHCOS 产品核实记录](./specs/lhcos-product-notes.md) | 轻量对象存储能力边界与 CORS 实测依据 | 核对对象存储特性 |
| [双节点对象存储测试版指南](./specs/dual-node-testbench.md) | 独立验证台的启动、模拟与真实桶验收步骤 | 单独测试国内执行器与桶 |

## 第三方许可与补充材料

- [精选词库署名与许可](../backend/internal/ai/lexicon/ATTRIBUTION.md)：LDNOOBW 词库来源、筛选说明与 CC BY 4.0 许可。
- [双节点工程说明与内部协议](../distributed-trial/README.md)：国内执行器与 `/internal/v1` 协议文档。
- [示例素材说明](../fixtures/fallback/README.md)：原创几何抽象示例图生成与校验说明。
