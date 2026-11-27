# 接口契约与权限

## 契约与请求入口

[docs/openapi.yaml](../openapi.yaml)维护 JSON DTO、路由和错误类型，[transport/application.go](../../backend/internal/transport/application.go)注册当前业务路由，[router.go](../../backend/internal/transport/router.go)提供请求编号、异常恢复和健康检查；日志按核心服务事件输出。

HTTP 请求使用 `/api` 前缀。时间采用 RFC 3339 UTC，业务 ID 与事件编号以字符串传输，变更版本使用数值。列表通常返回 `items` 与可选 `nextCursor`。任务创建和自动复审返回 `202`，响应字段分别为 `jobId`、`runId`。

JSON 请求由 `bind` 限制为 2 MiB，拒绝未知字段及尾随内容；素材上传另用 multipart 与图片大小限制。错误统一为 `code`、`message`、`requestId`，响应头含 `X-Request-ID`；服务端生成请求编号，用于关联运行日志。

| 状态码 | 常见含义与处理 |
| --- | --- |
| `401` | 缺少有效会话或登录凭据错误，恢复参与者会话或重新登录 |
| `403` | Origin 或 CSRF 校验失败，检查访问入口及令牌 |
| `404` | 活动或资源不可公开访问，或任务归属不匹配 |
| `409` | 版本、状态、幂等内容或配置冲突，重新读取当前数据后操作 |
| `422` | 字段、格式、画风比例或配置校验失败 |
| `429` | 会话仍忙、队列已满或 IP 限流，保留已有任务并稍后查看 |
| `503` | 服务退出或尚未就绪 |

供应商失败在任务与审核状态中表达，参与者错误保持简洁提示。已认证管理员的错误响应可附带 `details`，包含可选字段 `upstreamStatus`、`upstreamCode`、`upstreamType`、`upstreamRequestId`、`sourceMessage`。模型列表查询与草稿能力测试支持这些供应商诊断字段；源消息由后端提取、脱敏并限制为 2000 个字符，原始响应及内部堆栈保持服务端处理边界。后台普通业务校验至少呈现本地 HTTP 状态、`code` 和 `requestId`。

## 接口域与身份

| 接口域 | 身份要求 | 主要用途 |
| --- | --- | --- |
| `/api/health/live`、`ready` | 公开 | 进程存活、数据库及结构就绪 |
| `/api/activities/*`、`/api/styles` | 公开 | 公开活动、二维码代理、启用画风 |
| `/api/artworks`、`/api/artworks/:id`、图片 | 公开 | 当前可展示作品及授权媒体 |
| `/api/screen/*` | 公开且活动可见 | 快照/事件增量、已检查固定素材 |
| `POST /api/session` | 精确 Origin | 建立或复用匿名会话并获取 CSRF |
| `/api/generations*` | 参与者会话 | 提交创作、读取个人任务和历史 |
| `POST /api/artworks/:id/display` | 参与者会话 | 大屏报告实际 `WALL` 或 `REVEAL` 展示方式 |
| `/api/admin/login`、`session` | 登录或会话恢复入口 | 管理密码验证、恢复登录和 CSRF |
| 其余 `/api/admin/*` | 管理员会话 | 业务配置、巡视、复审、日志、导出及归档 |
| `/ws` | 精确 Origin，服务端分配身份组 | 活动公开事件或管理员事件 |

完整字段与方法查阅 OpenAPI；为同一接口增加字段时，同步后端绑定类型、应用校验、契约及前端生成类型。

## 配置与模型发现

绘图配置 `source` 为 `AI / FALLBACK`，生成协议 `provider` 为 `OPENAI / HUAWEI_MAAS`；读取旧配置时补齐 `OPENAI`。配置读取提供脱敏连接和生成能力描述。保存草稿、可选测试及激活使用独立接口；「保存并生效」依次调用保存与激活。保存执行参数校验，激活校验版本与应急状态，保留任务快照。未测试或测试失败的草稿均可激活，供应商诊断仅在管理员明确发起测试时执行。

`POST /api/admin/generation/config/models` 与 `POST /api/admin/moderation/config/models` 沿用管理会话、Origin 和 CSRF，接收当前表单的 `baseUrl`、`expectedVersion`，以及可选 `apiKey`、`apiKeys`、`clearApiKey`，返回 `items: [{ id }]`。模型名可为空，当前查询仅发现候选项，保持配置及能力测试记录。

[DiscoverModels](../../backend/internal/application/models.go)优先读取最新草稿，否则读取当前生效版本，要求与展示版本一致。新凭据以当前请求为准，池优先于单 Key；省略时仅在原根地址复用该版本服务端凭据。地址变化且要复用旧 Key 时返回 `MODEL_CREDENTIALS_REQUIRED`，由管理员提供新凭据或明确清空。根地址去除首尾空白与尾部 `/` 后比较。

[ListModels](../../backend/internal/ai/models.go)使用独立的凭据健康池调用供应商 `GET /models`，限制 15 秒、2 MiB 与 2000 条，模型 ID 去重并验证长度及控制字符。模型接口未提供、列表为空、鉴权失败和协议无效均返回固定诊断码，前端保留手填模型名。模型出现在列表中仅表示渠道返回了该标识，实际的绘图或审核能力需通过能力测试确认。

## Cookie、CSRF 与来源

[身份实现](../../backend/internal/application/content.go)将随机会话令牌的 SHA-256 摘要存入 `sessions`，Cookie 中保存原令牌。参与者 Cookie 为 `gallery_session`，有效期 365 天；管理员 Cookie 为 `gallery_admin`，有效期 12 小时。Cookie 使用 `HttpOnly`、`Path=/`、`SameSite=Strict`，HTTPS 或 `GALLERY_COOKIE_SECURE=true` 时加 `Secure`。

`POST /api/session` 和管理员登录先执行 Origin 校验，返回 CSRF 令牌。受保护写请求同时要求对应 Cookie、`X-CSRF-Token` 及允许的 Origin。前端令牌只保存在页面内存，Cookie 由浏览器管理。

Origin 必须是完整 HTTP(S) 来源且没有路径、用户信息、查询或片段；配置 `GALLERY_ALLOWED_ORIGINS` 时逐项精确匹配，否则匹配当前请求 Host。HTTP 和 WebSocket 采用相同公开入口。当前浏览器客户端使用相对 `/api` 和 `credentials: 'same-origin'`，独立 API 域名需要配套改造客户端基址、CORS、Cookie 和媒体策略。

管理员登录按 IP 限制每分钟 10 次，生成提交每分钟 60 次；速率窗口位于进程内。数据库约束另外保证单会话只能持有一个进行中任务。`SetTrustedProxies(nil)` 保持客户端地址提取边界，修改反向代理信任规则时同时复核 IP 限流。

## 业务授权与版本

任务读取限定匿名会话所有者或管理员。公开作品及图片同时校验活动为公开的 `OPEN/ENDED` 与作品 `APPROVED`；后台独立路由提供私有预览。`withdrawalReason` 随授权任务返回当前撤展版本的管理说明，公开画廊与事件保持展示字段范围。

管理变更使用 `expectedVersion` 或配置的 `expectedActiveVersion` 进行条件更新，冲突返回 `VERSION_CONFLICT`。生成提交的幂等键绑定参与者会话与请求摘要，重新揭幕和自动复审按操作范围保存幂等结果。前端重试同一意图时沿用幂等键，修改内容时重新生成。

## 活动 API 配额接口

活动创建和修改输入的可选 `apiImageQuota` 接受 `null`（无限制）或 `0–1,000,000,000` 的整数。编辑已有活动额度时提供 `expectedQuotaVersion`，活动资料仍使用 `expectedVersion`；省略配额字段保留现有值，相同额度保存保持余额。数值读取独立于公开 Activity DTO，公开活动、作品和事件均保持展示字段范围。

| 管理接口 | 请求与响应 |
| --- | --- |
| `GET /api/admin/activities/:id/quota` | 返回 `activityId`、`apiImageQuota`、`remaining`、`reserved`、`available`、`quotaVersion`、`exhausted` 和 `notice`，无提示时 `notice` 为空字符串 |
| `POST /api/admin/activities/:id/quota/reset` | 请求 `{ expectedVersion: quotaVersion }`，将剩余补满为当前配置额度，返回最新配额 |

无限制时 `apiImageQuota`、`remaining` 和 `available` 为 `null`；有限额度的可用数为剩余减去预占。额度变更与重置增长独立配额版本，任务预占、消费和释放保持该版本；普通 API 消费保持活动资料版本。新有限额度需覆盖当前预占，管理接口沿用管理员会话、写请求 Origin/CSRF 与 `no-store`。

`exhausted` 反映实际余额是否为零；全局生成来源为 `FALLBACK` 时，配额读取与重置响应的 `notice` 保持为空，手动图库任务也保持常规提示。全局使用 API 且发生配额回退时，按对应回退原因返回提示。

生成受理响应和授权 Job 可包含 `quotaFallback: EXHAUSTED | RESERVED` 与 `notice`，提供准确的来源回退说明。参与者 DTO 使用这一提示投影，配额数值保留在管理接口。`EXHAUSTED` 的文案固定为“本场活动生图配额已耗尽且自动回退至本地图库，请联系管理员进行配额补给”。手动图库任务保持常规来源与提示。

## 秘密与凭据

[config.go](../../backend/internal/application/config.go)读取独立秘密文件中的 32 字节加密主密钥和 bcrypt 管理员密码摘要。`GALLERY_MASTER_KEY`、`GALLERY_ADMIN_PASSWORD` 可在服务启动时覆盖相应值。主密钥用于解密配置快照中的 AES-GCM 供应商凭据，管理员登录使用密码摘要验证，两者用途独立。

首次初始化用 `cmd/bootstrap` 创建新秘密文件；既有文件由初始化命令保护，保持现存主密钥才能读取历史配置。当前仓库提供初始化命令，密码轮换与会话失效的管理操作需按实际部署维护流程处理；CLI 命令见[开发环境与工程工作流](./setup-and-workflow.md)。

生成与审核分别维护连接和 Key 池。配置读取只返回凭据已配置状态与数量，明文写入后由服务端加密；后台保存草稿并激活新的不可变版本，能力测试提供独立的可选诊断。普通任务保留原有快照，旧库的环境秘密引用保留兼容读取能力。

## 媒体授权与缓存

[serveMedia](../../backend/internal/transport/application.go)先经过作品授权，再将已校验的存储 key 转为文件路径。公开媒体返回 `no-cache, must-revalidate`，ETag 含图片摘要与作品状态版本；后台媒体使用 `no-store`。每次公开图片请求先校验最新状态，再处理 ETag。

local 的 `GALLERY_ACCEL_PREFIX` 为空时 Go 传输文件；启用后使用 Nginx `internal` 与 `X-Accel-Redirect`。二维码通过活动授权与受限下载成为同源图片，供 Canvas 使用。

remote 的图片入口返回 `302`，`/links` 返回原图/展示图/缩略图短链和 `expiresAt`；主服务签名前后复核业务权限并返回 `no-store`。撤展与隐藏立即关闭新授权，已签链接按 TTL 失效。公开海报 GET 需作品可见，POST 另需参与者会话与 CSRF；后台对应路径使用管理员身份。`GET /api/admin/media/status` 返回模式、可达性和海报支持状态，不返回节点地址或令牌。具体路径与响应见 OpenAPI。

remote 活动二维码保留外部 CDN `qrUrl`，二维码入口经活动授权后直接跳转原 CDN；可选上传素材 `qrAssetId` 则签发私有短链。两种来源互斥，保存活动只校验并保留外链；媒体迁移跳过该URL。国内海报按需读取 CDN 图片瞬态合成。

## WebSocket 与同步

`/ws?activityId=...` 由服务端验证管理员 Cookie，否则检查活动公开可见性。订阅队列容量为 32，写入超时 5 秒，每 15 秒进行心跳；管理员身份和公开活动可见性在发送及心跳时重新校验。慢连接的队列满后关闭订阅，客户端通过 HTTP 恢复。

持久化事件为 `artwork:published`、`artwork:removed`、`artwork:reveal`；`moderation:updated` 仅发管理员组。事件携带活动、作品、`stateVersion` 及独立 `eventId`。客户端按事件编号去重、按状态版本过滤旧结果。

`GET /api/screen/sync` 在同一只读事务取得快照与游标。首次返回最多 300 件已发布作品，增量每页最多 200 个事件；不合法或超前游标返回 `CURSOR_EXPIRED`，客户端重取快照。前端缓冲同步期间的 WebSocket 帧，合并后继续增量，细节见[前端实现与实时状态](./frontend-and-realtime.md)。

## 人机认证

`GET /api/captcha/config` 返回启用状态、供应商、公开 AppId 与配置版本，页面按需加载腾讯或阿里 SDK。`GenerationInput.captcha` 携带对应票据，服务端匹配当前配置；配置变化返回 `CAPTCHA_CONFIG_CHANGED`。已受理任务先执行幂等恢复，新提交进行本地受理预检、凭证检查和供应商核验，任务事务再次校验认证版本。

`internal/captcha` 提供固定端点的腾讯与阿里适配器、票据格式检查及安全错误投影。`application/captcha_settings.go` 管理加密配置和原子热更新，`captcha_records.go` 保存历史、凭证摘要消费约束、统计和服务日志。schema 6 新增认证设置、记录与消费摘要表；后台配置优先于环境初始值。配置读取只返回密钥是否存在，写入支持保持、替换与明确清空。

管理员 `/api/admin/captcha/config`、`restore-env`、`test`、`records`、`stats` 分别提供设置、环境恢复、独立挑战测试、历史和聚合。写请求校验 CSRF，体验验证限频；历史默认最近 30 天、最长查询 366 天，每页最多 100 条。通过率按明确通过/拒绝计算，供应商异常、入口拦截及测试用途独立标识。

原始票据、AppKey、IP 和用户提示词不进入历史或日志。ERROR 保留脱敏后的上游错误码、消息和必要诊断字段；`captcha_args` 等原始供应商对象不持久化。认证中断在服务重启时标记为 `INTERRUPTED`，历史结果与明确完成的供应商调用分别统计。

## 实时日志

管理员 `GET /api/admin/logs?after=...&limit=...` 增量读取进程内日志，默认 200 条、上限 500 条。缓冲容量为 1000，游标携带进程标识；重启或淘汰通过 `reset` 和 `resetReason` 提示。该接口与健康请求省略访问日志，响应沿用管理接口的 `no-store`。

[logmonitor](../../backend/internal/logmonitor/logs.go)投影固定核心服务事件，记录 `service`、`operation`、`message` 与安全标量属性；`details` 为最多 4096 字符的脱敏错误诊断，包含内部节点与供应商错误。逐条 HTTP 访问事件退出日志流；新增监控点同步维护白名单和脱敏测试。`GET /api/admin/logs/config` 返回 `fileEnabled`、`fileWriting`、可选 `fileError` 及文件容量边界；`PUT` 仅接收必填布尔值 `fileEnabled`，要求管理员与 CSRF。开关持久化、文件配额与输出目录见[技术选型评审](../specs/architecture-decisions.md#39-实时日志监控)。业务审计与审核尝试继续保存在数据库。
