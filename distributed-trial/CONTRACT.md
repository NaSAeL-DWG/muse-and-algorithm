# 双节点内部协议与验证台接口

正式业务主服务位于根目录 `backend/`，国内执行器位于本目录 `domestic-node/`，各自独立 Go module、数据库与构建。`main-node/` 和 `web/` 为兼容验证台。时间采用 RFC3339 UTC。正式外部 API 见[OpenAPI](../docs/openapi.yaml)，内部 DTO 见[formal_types.go](./domestic-node/internal/node/formal_types.go)。

## 正式内部协议 `/internal/v1`

所有接口使用 `Authorization: Bearer <TRIAL_NODE_TOKEN>`，令牌至少 24 字符。主服务通过 HTTPS 或本机 HTTP 加密隧道连接；请求 JSON 有界、拒绝未知字段与尾随内容。生成/审核请求包含执行所需的配置快照与凭据，国内节点加密保存；响应仅返回受控元数据，图片与明文凭据保持在响应之外。

| 方法与路径 | 请求与行为 |
| --- | --- |
| `PUT /internal/v1/jobs/{id}` | `{activityId,source,prompt,finalPrompt,contentVersion,poolAssetId?,generation,moderation}`；202受理或复用同语义任务，内容冲突409 |
| `GET /internal/v1/jobs/{id}` | 返回固定国内任务、phase、manifest、review、error与canRecover |
| `POST /internal/v1/jobs/{id}/links` | `{}`，返回 `{urls:{original,display,thumbnail},expiresAt}` |
| `POST /internal/v1/jobs/{id}/retry-upload` | 只重传已暂存图片 |
| `POST /internal/v1/jobs/{id}/recover` | `{action:RETRY_DOWNLOAD|CONFIRM_FAILED,resultUrl?}`，恢复既有结果或确认失败 |
| `PUT /internal/v1/reviews/{runId}` | `{assetId,contentVersion,moderation}`，固定独立图片复审，202返回执行状态 |
| `GET /internal/v1/reviews/{runId}` | 返回持久化状态、规范化结论与逐次尝试记录；同run的ERROR保持终态 |
| `PUT /internal/v1/assets/{id}/content` | 原始图片流≤20MiB，query `kind=POOL|QR|MIGRATION`、`activityId`；全局POOL可省活动 |
| `PUT /internal/v1/assets/{id}/url` | `{url,kind,activityId?}`，受限URL导入 |
| `GET /internal/v1/assets`、`GET /internal/v1/assets/{id}` | 查询素材元数据 |
| `POST /internal/v1/assets/{id}/links` | `{variant:original|display|thumbnail,download?,filename?}`，返回单变体 `{url,expiresAt}` |
| `PUT /internal/v1/posters/{posterId}` | 固定海报内容与二维码版本，受理或复用海报 |
| `GET /internal/v1/posters/{posterId}` | 查询 `QUEUED/RENDERING/UPLOADING/READY/ERROR` |
| `POST /internal/v1/posters/{posterId}/links` | READY时返回 `{url,expiresAt}` |
| `POST /internal/v1/diagnostics` | `{kind:GENERATION|MODERATION,generation,moderation}`，在国内执行显式能力测试，仅返回布尔能力或受限错误 |

`generation` 包含 provider、baseUrl、apiKeys、model、size、timeoutMs、maxRetries、allowedImageHosts、allowHttp、configVersion 等固定参数；`moderation` 另包含 enabled、apiStyle、responseFormat、policy、policyVersion、retryDelaysMs、stageTimeoutMs。正式任务始终使用这些快照，环境 mock 与默认供应商配置只作用于兼容验证路由。

任务状态与三种原图 manifest 沿用下述字段。国内保存每次审核尝试并返回 `attemptRecords`；主服务导入审核历史，按自身租约、版本和统一事务决定发布。`UNKNOWN` 不自动重绘，`canRecover=true` 表示已有上游结果URL；已完成manifest的管理恢复直接接纳对象清单。下载校验协议、主机/DNS、重定向、大小与解码尺寸，`allowHttp` 仅供明确允许的本地测试。

正式海报请求固定 `{assetId,contentVersion,activityId,activityName,title,nickname,inscription,prompt,collectionNumber,source,qrAssetId,qrUrl,qrVersion,allowHttp}`，`qrVersion` 为字符串。编号按语义摘要固定，二维码可引用已检查POOL，也可保留外部CDN的 `qrUrl`。国内按需安全读取CDN图片瞬态合成，外部二维码保持原CDN资源，迁移跳过该URL。成图宽1080px、高度自适应，保留完整题名、署名、题跋、馆藏号、活动、图库标记与二维码。主服务对外将前三个执行阶段映射为PENDING，READY附授权短链；外部GET/POST均返回200。

国内短链默认300秒。主服务只接受有效期在未来且≤15分钟的链接，签名前后复核作品/活动权限；撤展立即关闭新授权，已发链接按TTL失效。导出与归档保留对象清单及二维码元数据，桶内对象key稳定。

## 兼容验证台内部接口

内部接口使用 `Authorization: Bearer <TRIAL_NODE_TOKEN>`，响应仅返回 JSON 元数据，不返回图片正文或供应商凭据。错误统一为 `{code,message}`。

- `GET /internal/health/ready` 返回 `{ok:true,storageMode:"mock"|"cos",generationMode:"mock"|"huawei"}`。
- `PUT /internal/jobs/{id}`：请求 `{activityId:"trial",source:"AI"|"FALLBACK",prompt:"用户原始提示词",finalPrompt:"绘图完整提示词",contentHash:"sha256"}`。摘要为按该顺序组织的四个字符串数组 `[activityId,source,prompt,finalPrompt]` 的紧凑 JSON UTF-8 SHA256（Go 编码应关闭 HTML 转义）。ID 为 1–80 位字母数字、横线或下划线。先落库后返回 202，重复同摘要返回原任务，不同内容返回409。国内节点重新计算摘要验证。
- `GET /internal/jobs/{id}`：返回下述任务结果。
- `POST /internal/jobs/{id}/links`：请求 `{}`，对已完成对象签发链接，返回 `{expiresAt,urls:{original,display,thumbnail}}`。内部鉴权的主节点负责作品可见性检查。有效期默认300秒。
- `POST /internal/jobs/{id}/retry-upload`：只恢复已暂存图片的上传，不重新生图。
- `POST /internal/jobs/{id}/poster`：请求 `{}`，为 `COMPLETED` 且审核 `PASS/SKIPPED` 的作品受理或复用海报，返回 202；`ERROR` 由此次显式请求重试。
- `GET /internal/jobs/{id}/poster`：查询海报状态，未创建返回 `404 POSTER_NOT_FOUND`。
- `POST /internal/jobs/{id}/poster/links`：请求 `{}`，海报 `READY` 时返回 `{url,expiresAt}`。

海报状态为 `{jobId,status,object?,error?}`，`status` 为 `QUEUED / RENDERING / UPLOADING / READY / ERROR`。`object` 为 `{variant:"poster",key,sha256,bytes,mime:"image/png",width:1200,height:1600}`，对象键为 `activities/{activityId}/artworks/{jobId}/poster-v1.png`。海报独立落库、按作品复用，与原图三项清单和生图配额分别管理。缺失或无法加载中文字体时，新海报返回 `503 POSTER_FONT_UNAVAILABLE`；已完成海报继续签发链接。

任务结果：`{id,contentHash,source,phase,resultVersion,manifest?,review?,error?,createdAt,updatedAt}`。phase 为 `QUEUED / GENERATING / UPLOADING / STORED / REVIEWING / COMPLETED / FAILED / UNKNOWN`。`manifest` 为 `{bucket,region,objects:[{variant:"original"|"display"|"thumbnail",key,sha256,bytes,mime,width,height}]}`。`review` 为 `{verdict:"PASS"|"DENIED"|"SKIPPED"|"ERROR",reason}`，`error` 为 `{code,message}`。对象上传完毕即可提供 manifest，后审结果另行更新；失败且已有有效 manifest 时仍算作已生成。状态为 `UNKNOWN` 的任务保持挂起等待核实，不自动重绘。上传故障保持 `UPLOADING` 并附带 error。

## 主节点测试 API

管理写入及任务状态接口使用独立 `Authorization: Bearer <TRIAL_ADMIN_TOKEN>`；测试台 Token 仅保留内存。公开画廊只返回已发布记录，数值配额仅管理接口返回。

- `GET /api/health/ready` 返回 `{ok:true}`。
- `GET /api/admin/status` 返回 `{visible,quota:{limit,remaining,reserved,available,version,notice},worker:{ok,message?,storageMode?,generationMode?},jobs:[Job]}`。
- `PUT /api/admin/quota` 请求 `{limit:整数或null,expectedVersion:整数}`；仅值变化补满。
- `POST /api/admin/quota/reset` 请求 `{expectedVersion}`；显式补满。
- `POST /api/jobs` 请求 `{prompt,stylePrompt?,source?:"AI"|"FALLBACK"}`，必须 `Idempotency-Key`；返回202 Job。同键不同请求409。
- `GET /api/jobs/{id}` 返回 Job。
- `GET /api/artworks` 返回 `{items:[Job]}`，仅 PUBLISHED 且活动可见。
- `GET /api/artworks/{id}/links` 返回内部签名接口相同形状；只有已发布且活动可见可访问。
- `POST /api/artworks/{id}/poster` 受理或复用海报，返回 202；`GET` 同一路径查询并返回 200。响应为 `{status,error?,url?,expiresAt?}`，只有 `READY` 附带短期对象链接。两者均仅对已发布且活动可见作品开放，返回链接前再次核对可见性。
- `POST /api/admin/jobs/{id}/withdraw` 请求 `{reason}`；已发布才可撤展。
- `POST /api/admin/jobs/{id}/restore` 请求 `{}`；仅恢复已发布后撤展作品。
- `POST /api/admin/jobs/{id}/retry-upload` 代理国内节点的元数据操作。
- `PUT /api/admin/visibility` 请求 `{visible:boolean}`。

Job：`{id,prompt,source,status,phase,notice?,withdrawalReason?,manifest?,review?,error?,createdAt,updatedAt}`。status 为 `QUEUED / PROCESSING / PUBLISHED / DENIED / ERROR / UNKNOWN / WITHDRAWN`。管理接口可返回 manifest，公开接口仅返回展示字段。签名链接按需签发，不持久化；公网错误不透传供应商原始信息与配置。

## 配置与边界

共同：`TRIAL_NODE_TOKEN` 至少24字符。主节点：`TRIAL_ADMIN_TOKEN` 至少24字符、`TRIAL_WORKER_URL`、`TRIAL_ADDR`、`TRIAL_DATA_DIR`、`TRIAL_WEB_DIR`。国内节点：`TRIAL_ADDR`、`TRIAL_DATA_DIR`、`TRIAL_GENERATION_MODE=mock|huawei`、`TRIAL_STORAGE_MODE=mock|cos`、`TRIAL_MASTER_KEY`（32字节Base64，用于任务固定连接配置加密）、`HUAWEI_BASE_URL`、`HUAWEI_API_KEY`、`HUAWEI_MODEL`、`COS_BUCKET_URL`、`COS_SECRET_ID`、`COS_SECRET_KEY`、`COS_REGION`、`COS_BUCKET`、`TRIAL_OBJECT_ADDR`、`TRIAL_OBJECT_PUBLIC_URL`、`TRIAL_CORS_ORIGIN`。本地启动器产生测试凭据，不读取根 .env。真实凭据仅通过各自节点环境读取。

国内节点通过 `TRIAL_POSTER_FONT` 指定可读的简体中文 TTF/OTF 字体。海报从已校验的展示图或原图合成，复用暂存文件，必要时通过私有对象 SDK 读取并校验。字体和许可随国内节点部署，主节点和浏览器只查询海报元数据。

兼容验证台固定单活动，采用管理员Token提交；正式应用通过Cookie会话、完整活动/画风、关键词、自动复审、二维码、WebSocket和媒体迁移使用v1协议。两者的公开馆藏均采用普通图片元素及签名链接导航，适配缺少CORS的LHCOS。模拟对象服务保持独立端口验证浏览器网络边界。
