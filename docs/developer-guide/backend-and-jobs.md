# 后端数据与任务流程

## 数据集与连接

默认数据集由 `backend/data/gallery.db`、`backend/data/media/`、`backend/data/secrets.json` 组成，启动参数可分别覆盖路径。恢复与迁移时保持三者对应同一实例。[store.Open](../../backend/internal/store/database.go)启用 WAL、外键、5000ms 锁等待，连接池的最大连接数及空闲连接数均为 `1`。

当前迁移版本为 `6`，由[嵌入迁移定义](../../backend/migrations/embed.go)固定。结构变更新增 SQL 迁移并更新版本，运行 `cmd/migrate` 后再启动对应服务。外部 HTTP 调用、图片下载和转码在事务之外完成，事务集中维护约束与状态一致性。remote 另有独立国内数据库、秘密与私有对象，恢复时保持跨节点引用对应。

## 数据对象

| 表或存储对象 | 作用与关联 |
| --- | --- |
| `activities`、`styles` | 活动与画风；活动 `DRAFT → OPEN → ENDED`，部分唯一索引保证最多一场 `OPEN` |
| `generation_quota_jobs` | API 任务预占、消费和释放标记；活动保存配置额度、剩余和独立配额版本 |
| `sessions` | Cookie 令牌摘要、角色、CSRF 与到期时间；任务绑定参与者会话摘要 |
| `config_versions`、`app_state` | 不可变的生成/审核/词库文档，当前生效版本和应急恢复点 |
| `jobs` | 提交文本、最终提示词、配置快照、处理阶段、占位、租约与上游恢复线索 |
| `artworks` | 一个生成任务对应一件作品；私有媒体引用、来源、内容/状态版本及展示方式 |
| `moderation_runs`、`moderation_attempts` | 单项检查的执行状态、结论、规则快照及每次调用记录 |
| `review_requests` | 显式输入/输出自动复审的整体状态与目标版本 |
| `publication_events` | 发布、撤展、重新揭幕的持久化事件，整数编号以字符串传输 |
| `admin_actions`、`operation_keys` | 管理审计与管理操作的幂等结果 |
| `archive_records` | 活动归档路径与清单索引 |
| `remote_media`、`media_migrations` | 国内对象 manifest、素材与检查记录、旧媒体上传/索引/归档检查点 |
| `media/assets`、`media/pool`、`media/archive` | 图片集合、素材通过记录、归档文件；素材池清单位于文件存储 |

具体字段与约束见[活动迁移](../../backend/migrations/00001_activities.sql)、[业务迁移](../../backend/migrations/00002_application.sql)、[配额迁移](../../backend/migrations/00003_activity_image_quota.sql)、[国内媒体迁移](../../backend/migrations/00004_domestic_media.sql)、[日志设置迁移](../../backend/migrations/00005_service_logs.sql)和[人机认证迁移](../../backend/migrations/00006_captcha_management.sql)。公开 DTO 位于[types.go](../../backend/internal/application/types.go)，内部存储快照与文件路径通过 `json:"-"` 等方式保留在服务端。

## 提交与快照

[Submit](../../backend/internal/application/jobs.go)将署名和提示词去除首尾空白后校验。署名为 1–8 个 Unicode 字符，提示词为 1–2000 字，幂等键为 1–128 字节。单次事务完成：

1. 按会话与幂等键查询既有任务。同键同内容返回原任务，同键不同内容返回 `IDEMPOTENCY_CONFLICT`。
2. 校验活动为公开且 `OPEN`，会话当前没有 `active=1` 的任务，等待队列未达配置上限。
3. 读取生效生成、审核及词库版本，校验画风属于该活动且启用，按活动配额固定有效生成来源；采用 API 时要求比例存在已配置的 `imageSizes` 映射。
4. 将画风模板的 `{{prompt}}` 替换为用户提示词；模板没有占位符时追加提示词，再追加宽高比，按生成适配验证完整文本，保存最终文本和各份配置快照。华为云 MaaS 限 800 个 Unicode 字符，超限在任务写入前返回 `GENERATION_PROMPT_TOO_LONG`。
5. 写入 `QUEUED / KEYWORD` 任务和相应 API 预占或图库回退标记并提交，唤醒领取器；HTTP 返回 `202 + jobId` 与可选回退提示。

`jobs(session_hash,idempotency_key)` 唯一约束与 `active=1` 的会话部分唯一索引共同保护并发受理。排队容量、单会话占位和 HTTP IP 限流分别维护资源边界。

生成快照的 `provider` 为 `OPENAI` 或 `HUAWEI_MAAS`，旧快照缺省按 `OPENAI` 解释；业务来源继续为 `AI / FALLBACK`。华为云同步生成发送模型、完整提示词、映射尺寸与 `response_format=b64_json`，原生结果经过统一解码和私有保存，接续相同审核与发布流程。生成适配的能力描述可返回输出格式、提示词上限与现有查询/幂等支持范围。

## 活动配额与来源固定

[quota.go](../../backend/internal/application/quota.go)协调活动额度和任务预占，[迁移 00003](../../backend/migrations/00003_activity_image_quota.sql)增加 `api_image_quota`、`api_image_remaining`、`quota_version` 与任务回退标记。旧活动默认 `null` 无限，历史 API 任务纳入在途预占或已消费去重记录。

任务提交在同一事务读取活动配额。无限制的 API 任务也建立预占记录，便于管理额度变更时统计在途工作；有限配额按 `remaining - reserved` 判断可用数。`remaining=0` 记录 `quotaFallback=EXHAUSTED`，剩余大于零但预占占满记录 `RESERVED`，两者均将该任务生成快照固定为 `FALLBACK`，再按有效来源执行比例和提示词校验。手动图库任务保留常规来源字段，配额回退提示只随实际回退任务返回。

| 配额记录阶段 | 余额与预占行为 |
| --- | --- |
| `RESERVED` | 受理 API 任务时创建，计入预占，剩余保持原值 |
| `CONSUMED` | 有效 API 图片与作品成功入库的事务中将剩余减一，释放预占；重复恢复复用已消费标记 |
| `RELEASED` | 前审拒绝、明确失败或确认未生成时释放预占，剩余保持原值 |
| `UNKNOWN` 任务 | 保留 `RESERVED`，等待供应商核实或恢复结果 |

输入复审和历史任务在生成前重新核对预占；已经释放的任务重新预占或固定图库来源。输出复审复用已有图片，消费记录保持原值。后审拒绝或错误发生在有效 API 图入库之后，已消费次数保留。可选能力测试没有活动归属，保持各活动余额。

管理员修改额度值时将余额设为新额度，重置将余额补至当前配置额度，二者保留所有在途预占；有限新值小于预占时拒绝。相同额度保存保持余额。`quotaVersion` 仅随额度变更或重置增长，普通消费保持它和活动 `stateVersion`。管理与消费使用数据库事务串行化，避免并发超领及补给覆盖消费。补给后只影响后续来源判断，已有图库快照保持原值。

## 任务、作品和检查状态

| 对象 | 当前状态含义 |
| --- | --- |
| 任务 `QUEUED` / `CHECKING_INPUT` / `GENERATING` | 等待领取、执行前审、调用绘图 |
| 任务 `SUCCEEDED` | 图片已保存并建立作品；是否公开继续读取作品状态与任务阶段 |
| 任务 `DENIED` / `ERROR` | 输入拒绝或执行失败；错误码及阶段用于区分原因 |
| 任务 `UNKNOWN` | 绘图可能已受理，保留占位与恢复线索，等待核实 |
| 作品 `PENDING` / `APPROVED` | 待自动后审结论、已发布 |
| 作品 `DENIED` / `ERROR` / `WITHDRAWN` | 后审拒绝、后审失败、发布后撤展；媒体保持管理权限 |
| 检查执行状态 | `RUNNING / SUCCEEDED / ERROR` |
| 检查结论 | 成功执行时为 `PASS / DENIED / SKIPPED`，执行失败的 verdict 为空 |

正常阶段为 `KEYWORD → PROMPT_AI → GENERATE → IMAGE_AI → DONE`。实现见[worker.go](../../backend/internal/application/worker.go)。关键词检查任务快照中的署名、用户提示词与最终绘图提示词；AI 文字前审的 user 消息仅传任务的 `Prompt`，规则仍通过 system 消息传递。输入自动复审沿用这一范围，后台审核详情保留完整本地文本快照供排查。绘图使用包含画风模板的完整提示词，完成后先私有保存图片，再创建 `PENDING` 作品，执行 AI 图片后审。关闭的检查写入 `SKIPPED` 记录，后审通过或跳过进入发布事务。

前端通过 `jobFinished` 合并任务和作品状态，避免将“生成成功、仍在后审”呈现为可保存作品。后审拒绝或失败的作者查询会得到相应状态，图片由服务端过滤。

## 调度、并发与租约

`App.Start` 创建 32 个领取 goroutine，领取器在数据库事务内依据当前生成配置的 `concurrency` 限制有效租约数量；默认并发 `2`、队列 `50`。这 32 个 goroutine 是领取上限，实际业务并发由配置控制。前审、绘图、转码与后审共用任务槽位。

领取成功写入独立 `lease_token` 与 6 分钟有效期，执行期间每 20 秒续租。状态推进及结果提交匹配租约和状态版本；失去执行权的结果只可留作历史，业务提交由条件更新隔离。新增异步操作沿用这一执行权规则。

worker 由应用生命周期 context 控制。审核单次尝试发出前先落库次数，响应、下一次退避或终态在事务中写回。审核默认单次 10 秒、阶段 50 秒、最多重试 3 次，间隔 1/2/4 秒；429 结合 `Retry-After` 和阶段预算处理。

生成的有限重试由[generation.go](../../backend/internal/application/generation.go)维护持久化尝试数、截止时间和下一次尝试时间。明确未受理的可恢复错误按预算重试；可能已经受理的调用进入 `UNKNOWN`。具体错误分类保留在 `ai.CallError`。

## 发布、复审与恢复

发布事务核对任务租约、任务和作品状态版本、当前审核 run 及结论，然后更新作品为 `APPROVED`、结束任务、写入 `publication_events`，提交后广播。撤展和恢复同样先完成状态、事件及审计事务，再通知客户端。持久化事件供 HTTP 同步重放，进程内广播用于低延迟通知。

输入自动复审使用当前配置，并强制重跑原阻断检查；输出自动复审实际执行新的图片检查，通过后发布已有图片。复审保存新的快照与执行记录，内容修改创建新的生成任务。规则详见[审核系统规格](../specs/moderation-spec.md)。

启动恢复清理租约并将未结束调用标记为 `INTERRUPTED`。local 中断绘图按受理不确定边界进入 `UNKNOWN`；remote 已持久化国内任务编号时继续查询同一任务。审核沿用剩余预算，已知结果 URL 通过恢复接口重新下载；确认供应商未生成后可记录依据释放占位。实现见[jobs.go](../../backend/internal/application/jobs.go)、[recovery.go](../../backend/internal/application/recovery.go)与[remote.go](../../backend/internal/application/remote.go)。

## 图片与留档

[media.Service.Save](../../backend/internal/media/media.go)限制输入 20 MiB、单边 8192px、总量 4000 万像素，支持 JPEG、PNG 和 WebP 解码，修正 JPEG EXIF 方向。原图及清单保留，展示图长边 1600px、缩略图 480px；小图保持原尺寸，含透明通道的派生图输出 PNG，其余输出 JPEG。

整组文件先写入 `staging/<assetId>`，再原子转入 `assets/<assetId>`；失败暂存保留定位清单。素材登记要求明确通过记录与检查依据，抽取时再核对原图摘要。活动归档保持数据库引用与文件索引一致，停服备份将数据库、媒体和秘密材料作为整体恢复。操作步骤见[部署与运维](./deployment-and-operations.md)。

以上文件路径用于 local。remote 图片验证、派生、私有桶上传和图片审核位于国内节点；主服务保存完整 manifest、尺寸、摘要和业务引用。schema 4 的 `remote_job_id`、`remote_pool_id` 固定跨节点身份，`qr_asset_id` 固定二维码引用。迁移、对象归档与海报见[双节点媒体与海报](./dual-node-media.md)。
