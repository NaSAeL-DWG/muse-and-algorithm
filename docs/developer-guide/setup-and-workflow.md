# 开发指南

本指南用于初始化、运行和联调当前三端应用。产品范围见 [产品边界](../specs/product-boundary.md)，架构见 [技术架构与选型](../specs/architecture-decisions.md)，部署和备份见 [部署与运维](./deployment-and-operations.md)。

## 环境与版本

| 工具或依赖 | 当前要求 |
| --- | --- |
| Go | `1.27.3`，由 `backend/go.mod` 固定 |
| Node.js | `>=22.12.0`，由 `frontend/package.json` 声明 |
| 前端 | Vue `3.5.44`、TypeScript `5.9.3`、Vite `7.3.7`、Tailwind CSS `4.1.14` |
| 组件与字体 | Naive UI `2.45.3`，本站构建提供 Bodoni Moda 与 Noto Serif SC |
| 后端 | Gin `1.11.0`、`modernc.org/sqlite` `1.39.0`、goose `3.25.0` |
| 验收与备份脚本 | Python 3；重新绘制示例素材时需要 Pillow |

前端使用 `package-lock.json` 与 `npm ci` 安装锁定依赖，后端使用 `go.mod` 和 `go.sum`。SQLite 驱动采用纯 Go 实现。以下命令在仓库根目录启动的 Bash 终端中执行，各代码块注明需要切换的工作目录。

## 一条命令启动

安装上述 Node.js、npm 和 Go 后，在项目根目录运行（PowerShell、CMD 与 Bash 均可）：

```bash
node salon.mjs
```

CLI 首次按锁文件安装前端依赖、构建 Go 程序、初始化管理员凭据并迁移数据库，然后在后台启动前后端。后续启动沿用数据和凭据；前端锁文件变化时重新安装依赖，每次启动构建当前后端代码。首次生成的管理员密码只在当前终端显示，请保存后用于后台登录；也可预先设置 `GALLERY_ADMIN_PASSWORD`。前端和后端代理均通过就绪检查后，终端输出参与者、后台与大屏地址。

默认入口为 `http://127.0.0.1:5173`，后台为 `/admin`，大屏为 `/screen`。数据库、媒体和秘密文件位于 `backend/data/`，AI 配置从项目根目录 `.env` 交给后端读取。

```bash
node salon.mjs status        # 查看地址与状态
node salon.mjs status --json # 输出机器可读状态
node salon.mjs logs          # 查看每个服务最近 40 行日志
node salon.mjs restart       # 沿用当前端口、数据目录和环境文件重启
node salon.mjs stop          # 停止服务，保留数据和日志
node salon.mjs --help        # 查看参数
```

需要在当前终端运行时使用 `node salon.mjs start --foreground`，按 Ctrl+C 或从另一终端运行 `stop` 结束。初始化和构建期间，Ctrl+C 会取消准备工作。CLI 通过本地认证控制接口管理自己创建的子进程，任一服务意外退出时关闭配套服务；占用端口时报告冲突。Windows 的停止操作结束所持有的开发进程树，正式部署的信号处理与停服流程见部署与运维。

自定义端口或使用独立数据集：

```bash
node salon.mjs start --port 5174 --api-port 8081 --data-dir backend/data/local --env .env
```

相对路径以项目根目录为基准。每个工作区同时管理一套开发实例，修改运行配置时使用 `restart` 加相应参数。CLI 将 HTTP 和 WebSocket 开发代理同步指向指定后端端口。运行状态、构建程序和日志位于 `.runtime/cli/`，停止后的状态文件归档到 `.deletedfiles/cli/`；这两个目录均由 Git 和 Docker 构建忽略。

## 分别启动后端

首次运行先创建秘密文件、执行独立迁移，再启动服务：

```bash
cd backend
go mod download
go run ./cmd/bootstrap
go run ./cmd/migrate
go run ./cmd/server
```

`bootstrap` 创建 `backend/data/secrets.json`，保存加密主密钥和管理员密码摘要。密码优先使用 `-password` 参数，其次使用 `GALLERY_ADMIN_PASSWORD` 环境变量，均省略时随机生成；仅随机密码在首次初始化时输出，提供的密码保持不回显。后台使用相应密码登录。秘密文件保持独立于 SQLite，后续启动沿用现有文件。

默认数据库为 `backend/data/gallery.db`，私有图片为 `backend/data/media/`，服务监听 `127.0.0.1:8080`。迁移命令创建父目录并应用嵌入的 SQL；服务启动时校验数据库结构版本。尚未迁移或版本不匹配的数据库先执行对应版本迁移。

自定义实例将数据库、图片和秘密文件指向同一数据集；相对路径均以命令工作目录为基准：

```bash
go run ./cmd/bootstrap -secrets data/local/secrets.json
go run ./cmd/migrate -db data/local/gallery.db
go run ./cmd/server -db data/local/gallery.db -media data/local/media -secrets data/local/secrets.json -addr 127.0.0.1:8080
```

数据库迁移包含活动、画风、会话、配置版本、任务、作品、审核、复审、事件、管理与归档。当前 schema 为 `6`，包含配额、远程任务/对象索引、二维码引用、媒体迁移检查点、服务日志持久化与人机认证管理。已有活动默认无限配额，唯一索引保证同一实例最多一场 `OPEN`。启动初始化默认配置和精选词库，活动与素材保持空场。

## 双节点开发

未配置 `GALLERY_NODE_URL` 时沿用 local。remote 使用正式 `backend/` 和 `frontend/`，另启动独立国内执行器：

```bash
cd distributed-trial/domestic-node
go mod download
go build -o data/domestic-node ./cmd/server
```

按该模块 `.env.example` 准备受限环境文件，再通过环境启动程序：配置 `TRIAL_ADDR=127.0.0.1:8092`、独立 `TRIAL_DATA_DIR`、`TRIAL_NODE_TOKEN`（至少 24 字符）、稳定的 `TRIAL_MASTER_KEY`（32 字节 Base64）和 `TRIAL_POSTER_FONT`。真实对象模式使用 `TRIAL_STORAGE_MODE=cos` 及 COS 连接参数；字体安装可运行根目录的 `node distributed-trial/scripts/install-poster-font.mjs`。生产启动与网络限制见部署与运维。

主服务后端环境配置同一个节点令牌，以及 `GALLERY_NODE_URL=https://domestic.example.com`；同机或 SSH 隧道可使用 `http://127.0.0.1:18092`。这些变量只交给后端。重启主服务后在后台检查媒体模式与节点可达性，再导入已检查素材。正式任务的生成、图片审核模型与凭据由管理后台快照决定，节点默认供应商配置仅服务兼容验证接口。

remote 素材上传经主服务有界流式转交；活动二维码继续使用现有 CDN `qrUrl`，也可选择已检查素材作为 `qrAssetId`。国内海报按需读取 CDN 二维码合成，外部二维码保持原地址，迁移工具跳过该URL。浏览器通过授权入口与短链直读作品桶，海报在国内节点生成；local 继续使用私有文件和 Canvas。旧实例停服、迁移到 schema 4 后可执行 `cmd/migrate-media`，步骤见[部署与运维](./deployment-and-operations.md#旧媒体迁移与双节点备份)。双后端独立测试运行 `node scripts/verify-distributed.mjs --browser`，脚本使用独立数据与假供应商。

## 服务端 AI 配置

服务默认从项目根目录 `.env` 读取测试连接，也支持 `-env` 指定其他文件；进程已有环境变量优先。连接只由 Go 后端读取，前端在 `frontend/` 内启动和构建，供应商密钥保存在后端。

| 当前变量 | 兼容别名 |
| --- | --- |
| `GALLERY_AI_BASE_URL` | `VITE_AI_BASE_URL` |
| `GALLERY_AI_API_KEY` | `VITE_AI_API_KEY` |
| `GALLERY_AI_API_KEYS` | — |
| `GALLERY_AI_MODEL` | `VITE_AI_DEFAULT_MODEL` |
| `GALLERY_AI_TIMEOUT_MS` | `VITE_AI_TIMEOUT_MS` |
| `GALLERY_AI_MAX_RETRIES` | `VITE_AI_MAX_RETRIES` |
| `GALLERY_GENERATION_PROVIDER` | —，生成适配为 `OPENAI`（默认）或 `HUAWEI_MAAS` |

`GALLERY_AI_*` 优先，`VITE_*` 仅作为已有环境文件的服务端兼容名称。首次启动将连接和凭据以 AES-GCM 密文固化到版本化配置；后续轮换通过后台「保存并生效」创建并激活新版本，也可分别保存和激活草稿，已有任务沿用所用快照。绘图与审核分别配置服务和模型，默认仅开启关键词检查，默认绘图来源为灵感盲盒。

`GALLERY_GENERATION_PROVIDER` 设置首次初始化的生成适配，生成来源仍为灵感盲盒；已有实例在后台调整生成适配后点击「保存并生效」。旧配置和任务快照缺省的 `provider` 按 `OPENAI` 解释。

`GALLERY_AI_API_KEYS` 支持逗号或换行分隔的多凭据。Key 池以轮询分配单次请求，429 只冷却对应凭据。绘图与审核设置分别提供“鉴权失败冷却时间”：范围 0–86400 秒，旧配置默认 300 秒，0 关闭 401/403 隔离；已生效的新值用于后续调用快照，原任务保持原快照。当前调用可在预算内切换另一健康 Key，单个坏 Key 不重复调用；终态任务由用户重新提交。池在内存中保存凭据哈希和健康状态，后台只返回已配置状态和凭据数量。绘图配置按画风比例显式映射供应商 `size`，任务保存所选尺寸快照。

在 `backend/` 可使用固定安全文本和原创抽象图片测试真实供应商连接（示例模型名可按实际渠道替换）：

```bash
go run ./cmd/probe -model <model-id> -image ../fixtures/fallback/salon-1.png
```

该命令会发出真实供应商请求，只输出脱敏能力结论。`-generation=false` 只测试审核；`-format JSON_OBJECT` 显式测试 JSON mode，服务端保留相同的严格字段校验。

### 获取绘图与审核模型列表

在后台「绘图服务」或「审核设置」填写 API 根地址与服务密钥，点击模型名旁的「获取模型列表」，即可搜索选择返回的模型，也可手动填写。拉取使用当前表单的地址和新填凭据；凭据留空时复用当前展示版本对应的服务端 Key。批量 Key 优先于单 Key，勾选清除后可按无凭据方式查询。

更换 API 根地址时，填写对应的新 Key，或明确清除已有 Key 后查询。服务端凭据按原根地址隔离，版本发生变化时重新读取配置。模型列表请求经后端调用供应商的 `GET /models`，时限 15 秒、响应上限 2 MiB、模型上限 2000 个，仅返回模型标识。

获取和选择模型只修改当前页面，点击「保存并生效」依次保存草稿并激活新版本；也可先「保存草稿」，再「激活草稿」。「测试草稿能力（可选）」用于管理员主动诊断绘图、文字审核和图片审核能力。未测试或测试失败的配置均可激活，保存与激活继续执行参数校验、版本检查和应急状态限制，任务保持提交时快照。保存操作本身只处理配置，供应商调用由获取模型列表、可选能力测试或实际任务明确发起。

模型列表获取和草稿能力测试失败时，后台显示本地 HTTP 状态、错误码和请求编号；供应商返回可用诊断时，还会显示上游状态、错误码、类型、请求编号及源错误消息。源消息由后端脱敏并限制为 2000 个字符，诊断详情仅向已认证管理员提供。普通业务校验保留本地 HTTP 状态、错误码及请求编号，参与者页面继续使用简洁提示。

### 配置华为云 MaaS 文生图

在后台「绘图服务」选择「AI 绘图服务」，将「生图接口适配」设为「华为云 MaaS」，再点击「填入华为云默认参数」：

| 参数 | 填入值 |
| --- | --- |
| API 根地址 | `https://api.modelarts-maas.com/v1` |
| 模型 | `qwen-image`，也可填写账号自定义接入点对应的 model 参数 |
| 单次调用超时 | `60000` 毫秒 |
| `1:1` / `3:2` / `2:3` | `1024x1024` / `1536x1024` / `1024x1536` |
| `16:9` / `9:16` | `1536x864` / `864x1536` |

使用已开通对应模型服务的 MaaS API Key，填入后台服务密钥后点击「保存并生效」。认证通过 `Authorization: Bearer` 发送；适配器调用 `/images/generations`，请求 `b64_json`，支持纯 Base64 以及包在该字段中的图片 Data URI。参数和服务开通要求可查阅[华为云文生图调用示例](https://support.huaweicloud.com/model-call-maas/model-call-012.html)及[图片生成 API 规范](https://support.huaweicloud.com/model-call-maas/model-call-023.html)。

华为云适配的最终提示词上限为 800 个 Unicode 字符，包含画风模板、用户描述及追加的比例文本。服务端在受理前完整计数，超限返回 `GENERATION_PROMPT_TOO_LONG`，可缩短描述或调整画风模板，避免上游截断绘图内容。AI 文字前审单独发送用户填写的提示词；画风模板继续参与绘图，图片后审检查实际成图。

可选草稿能力测试会为尺寸映射中的每个条目分别发起真实绘图调用；默认参数包含五个条目。测试结果用于诊断，配置可直接保存并生效。当前华为云接入的真实账号权限、模型可用性、图片效果及各尺寸成功结果，需使用实际 MaaS Key 完成验证。业务的 `source` 继续使用 `AI` 或 `FALLBACK`，审核服务可独立选择现有兼容连接。

## 生图按钮的人机验证

主项目的用户生成入口支持腾讯验证码和阿里云 PNVS 图形认证。管理员进入「人机认证 → 认证设置」，选择供应商、填写凭据并开启总开关，点击「保存并生效」即可应用到后续提交。保存执行字段校验；「体验验证」是独立的可选检查，使用当前表单完成真实挑战，记录为管理员测试，保持生成任务与配额不变。两家配置分别保留，密钥留空保持原值，也可替换或明确清空。

环境文件提供初始配置，数据库已有后台设置时优先使用数据库版本，重启保持管理员设置。可通过「从环境配置恢复」将当前进程环境保存为新的配置版本；修改磁盘 `.env` 后先重启服务。示例文件仅保留空凭据，真实值放入被忽略的 `.env` 或服务器环境：

| 供应商 | 配置 |
| --- | --- |
| 共用 | `GALLERY_CAPTCHA_ENABLED=true`，`GALLERY_CAPTCHA_PROVIDER=TENCENT` 或 `ALIYUN_PNVS` |
| 腾讯 | `GALLERY_CAPTCHA_APP_ID`、`GALLERY_CAPTCHA_APP_SECRET_KEY` 为验证码应用凭据；`GALLERY_CAPTCHA_SECRET_ID`、`GALLERY_CAPTCHA_SECRET_KEY` 为具备票据校验权限的云 API 凭据 |
| 阿里 | `GALLERY_CAPTCHA_ALIYUN_APP_ID`、`GALLERY_CAPTCHA_ALIYUN_APP_KEY` 为 PNVS 图形认证方案凭据 |

旧环境未指定 provider 时继续使用腾讯。前端构建无需秘密。阿里官方 `ct4.js` 保存在 `frontend/public/vendor/aliyun-captcha/`，随前端部署，来源及校验值见目录内说明。

页面提交时通过 `GET /api/captcha/config` 获取供应商、公开 AppId 与配置版本，按需加载对应脚本。用户取消、脚本失败或验证超时会保持表单并允许重试。腾讯票据由 `DescribeCaptchaResult` 校验，阿里票据由主节点生成 HMAC 签名并调用官方二次核验接口；只有明确通过才进入任务受理。服务异常、缺少凭据和容灾票据保持拦截。

原始票据只存在当前请求和页面内存中，数据库保存不可逆消费摘要以阻止重放。业务幂等键继续绑定会话与创作内容，已受理请求重放返回原任务，验证码不重复核验；新任务核验失败时不写任务或预占配额。配置在挑战期间发生变化会返回 `CAPTCHA_CONFIG_CHANGED`，保留表单并提示重新验证。后台登录与 AI 内容审核保持各自的流程。

「数据概况」统计实际到达服务端的校验、通过/拒绝/服务异常、入口拦截和耗时趋势，默认排除管理员测试；通过率为通过数除以明确通过与拒绝之和。「认证历史」支持活动、供应商、结果、用途、时间及请求/任务编号筛选，详情展示脱敏错误。记录存数据库，独立于实时日志文件开关，默认查询最近 30 天。浏览器取消和未到达后端的加载失败不纳入服务端校验量。

`GET /api/admin/captcha` 保留配置诊断兼容入口；配置、历史、统计接口见 OpenAPI。`CAPTCHA_REQUIRED` 表示需完成验证，`CAPTCHA_INVALID` 表示票据未通过，`CAPTCHA_UNAVAILABLE` 表示配置或服务暂不可用。真实部署需核对供应商控制台的应用类型、域名限制和套餐，并在目标浏览器完成真实挑战。

代理后的用户 IP 通过 `GALLERY_TRUSTED_PROXIES` 显式配置，例如单机 Nginx 使用 `127.0.0.1,::1`。前后端分机时填写实际代理源 IP 或受控 CIDR；后端默认忽略未经信任的转发头。前端构建无需任何验证码秘密。

接入依据：[腾讯 Web 客户端](https://cloud.tencent.com/document/product/1110/36841)、[腾讯服务端票据校验](https://cloud.tencent.com/document/product/1110/75489)、[阿里 H5 客户端](https://help.aliyun.com/zh/pnvs/developer-reference/integrate-the-sdk-with-h5-pages)、[阿里服务端校验](https://help.aliyun.com/zh/pnvs/developer-reference/graphical-authentication-server-integration)。独立 `distributed-trial/` 管理测试台继续使用其独立 Token，本节描述主项目用户入口。

## 分别启动前端

在另一个终端从仓库根目录执行：

```bash
cd frontend
npm ci
npm run api:generate
npm run dev
```

打开 Vite 输出的本地地址，默认是 `http://127.0.0.1:5173`。Vite 将 `/api` 和 `/ws` 代理到 `127.0.0.1:8080`；环境变量 `GALLERY_DEV_API_TARGET` 可指定开发代理目标，例如 `http://127.0.0.1:8081`，CLI 自动设置此变量。该变量仅由开发服务器读取。HTTP 与 WebSocket 使用相同公开路径，写操作使用 Cookie、同源校验和 CSRF 令牌。

| 页面 | 当前内容 |
| --- | --- |
| `/` | 当前活动、匿名创作、任务恢复、个人作品和馆藏、结果海报 |
| `/activities/:activityId` | 指定活动入口；已结束活动提供公开作品只读访问 |
| `/screen` | 按活动展示馆藏、排队揭幕、同步状态及离线固定内容 |
| `/admin` | 管理员登录、活动与画风、配置、词库、素材池、审核与巡视、应急及留档 |

页面使用沙龙色板，Bodoni Moda 与 Noto Serif SC 随构建提供。local 海报使用 Canvas，桌面 PNG 保存与成图已验证；remote 海报由国内节点合成后直接打开存储链接。手机实际保存和二维码扫码列入目标环境验收。

## 配置第一场活动

1. 打开 `/admin`，使用初始化时提供或生成的密码登录，创建活动并填写活动说明和二维码图片地址。API 生图配额留空表示无限制，也可填写 `0` 或正整数。
2. 在「画风」页选择内置预设并点击「填入预设」，按需编辑后「保存画风」；也可自行填写名称、介绍和模板。模板中的 `{{prompt}}` 由参与者描述替换，内置预设默认使用 `1:1`，其他比例需与绘图服务的尺寸映射匹配。
3. 进入素材池，上传 `fixtures/fallback/` 中已检查的原创 PNG，确认已检查并填写依据。运行时生成私有原图、派生图、摘要和检查记录；复制文件到媒体目录与素材池登记分别处理。
4. 在绘图设置选择灵感盲盒并「保存并生效」。启用 AI 前审或后审时，在审核设置填写对应连接与模型并「保存并生效」；需要诊断连接时，单独保存草稿并运行可选能力测试。
5. 开放活动并启用公开访问，从首页提交一件作品，核对馆藏、海报和 `/screen` 的展示。

示例图由 `scripts/create_demo_pool.py` 按几何公式生成，属于原创程序绘制素材；来源、尺寸和 SHA-256 见 [示例素材说明](../../fixtures/fallback/README.md)。上传接口要求 `checked=true` 和检查依据，素材有明确通过记录后才参与抽样。生成来源为 `FALLBACK` 的作品显示“灵感盲盒”。

### 管理活动 API 生图配额

后台「活动」面板展示配置额度、剩余、处理中预占和可用额度，支持实时刷新及重置。配额留空为无限制，有限值范围为 `0–1,000,000,000` 的整数；数值只在管理接口和后台展示，参与者页面只显示来源与相应提示。

编辑额度为新值并保存后，剩余数重置为新额度；保存普通资料或相同额度保持现有余额。需要按原额度补给时使用「重置生图配额」，保留在途预占。修改额度与重置使用独立配额版本，若其他管理员已操作，重新读取后再提交。新的有限值需大于或等于当前预占。

API 生图任务受理时预占，取得有效图片并将作品入库时才扣除 1 次，后审拒绝也已消费；本地图库及无活动归属的可选能力测试保持余额。`UNKNOWN` 保留预占，确认未生成释放，恢复已知有效图片保持单次消费。

配置使用 API 且额度耗尽后，新提交固定为图库来源，后台与对应任务显示：

> 本场活动生图配额已耗尽且自动回退至本地图库，请联系管理员进行配额补给

预占占满但尚有剩余时，任务采用单独的占用提示。手动选择图库的任务保留常规图库说明。补给后新任务重新判断 API 可用额度，已受理图库任务继续原快照；全局绘图与审核配置保持当前值。现场使用图库回退前准备已检查的素材，完整规则见[产品边界](../specs/product-boundary.md#51-活动-api-生图配额)。

### 内置画风预设

| 预设 | 视觉特点 | 适合的主题 |
| --- | --- | --- |
| 国风水墨 | 宣纸、浓淡墨色、留白与青绿点染 | 山水、花鸟、校园建筑 |
| 印象油画 | 厚涂笔触、冷暖色块、自然光感 | 花园、日落、生活片段 |
| 透明水彩 | 通透叠色、水痕与柔和纸纹 | 花草、校园、温柔故事 |
| 复古版画 | 刻线、有限配色、油墨压印 | 建筑、植物、有力量的构图 |
| 霓虹未来 | 青紫霓虹、反射材质、科幻光影 | 未来校园、城市、科技想象 |
| 梦境拼贴 | 剪纸边缘、复古纸纹、超现实空间 | 梦境、愿望、奇妙组合 |
| 像素街景 | 统一像素网格、有限调色板、清晰层次 | 街道、角色、游戏世界 |
| 纸艺微景 | 层叠彩纸、裁切边缘、微缩棚拍光 | 小屋、动物、掌心场景 |

预设作为新建表单的初值，保存后归属所选活动，可继续编辑或停用。AI 绘图使用保存的提示词模板；灵感盲盒按已检查的素材池抽取图片，模板的视觉效果由 AI 绘图服务实现。

## 接口契约

`docs/openapi.yaml` 描述当前公开、参与者和管理接口。修改契约后，在 `frontend/` 执行 `npm run api:generate`，生成 `src/api/schema.d.ts`，再执行构建检查类型兼容性。主要接口域如下：

| 接口 | 当前行为 |
| --- | --- |
| `/api/health/*`、`/api/activities/*`、`/api/styles` | 健康检查与公开活动、画风 |
| `/api/session`、`/api/generations/*` | 匿名会话、幂等提交与任务所有者查询 |
| `/api/artworks/*`、`/api/screen/*`、`/ws` | 已发布馆藏、授权媒体、快照增量与实时事件 |
| `/api/admin/*` | 管理员会话、配置版本、自动复审、发布后管理、应急与留档 |

错误响应包含 `code`、`message` 和 `requestId`，响应头包含 `X-Request-ID`，用于定位同次请求。活动接口的 `404` 使用 `ACTIVITY_NOT_FOUND`，前端将它呈现为空场或暂未开放访问。

## 开发检查

后台「实时日志」选项卡展示当前服务的最近运行日志，支持级别筛选、消息/编号搜索、立即刷新、清空当前视图，以及独立的自动刷新和自动滚动开关。自动刷新默认每 2 秒执行一次；关闭后仍可手动读取。清空只影响当前页面，后续从既有游标继续接收。服务重启或较早日志超出保留范围时，页面提示并接续当前可用记录。

日志按 `LEVEL: [Service](Operation): message` 展示核心服务事件，支持服务筛选，ERROR 可展开查看国内节点与上游的脱敏诊断。文件保存开关控制数据库同级 `logs/` 下的 JSON Lines 文件；每份 20 MiB，最多五份，满额停写并提示归档。开关意图与实际写入状态分别显示，关闭保存保留历史文件，内存日志保持可用。

CLI 验收从根目录执行，使用随机空闲端口和 `.runtime/cli-smoke/` 下的独立数据，覆盖后台启动、页面与健康代理、重复启动、重启保留凭据、端口冲突、停止和前台退出。运行前先停止当前 CLI 实例；测试数据保留供排查。

```bash
node scripts/cli-smoke.mjs
```

后端在 `backend/` 执行：

```bash
go test ./...
go vet ./...
go build ./...
```

前端在 `frontend/` 执行：

```bash
npm run api:generate
npm test
npm run build
```

浏览器回归检查在 `frontend/` 执行 `npm run test:browser`，覆盖 320–1440px 首页布局、详情操作尺寸、海报键盘操作、撤展原因，以及实时日志控制和 1920px/390px 大屏的揭幕分区与实时撤展。测试启动独立的 `18173` 端口 Vite 实例，使用固定接口内容，不依赖活动数据或供应商。Windows 使用已安装的 Edge；其他系统先运行 `npx playwright install chromium`。截图与失败轨迹存放于项目 `.runtime/playwright/`。

新实例启动后可先检查健康与空场：

```bash
curl -i http://127.0.0.1:8080/api/health/live
curl -i http://127.0.0.1:8080/api/health/ready
curl -i http://127.0.0.1:8080/api/activities/current
curl -i http://127.0.0.1:8080/api/activities/missing
```

两个健康检查预期返回 `200`，两个活动查询返回 `404`。首页显示活动尚未开放；指定历史链接展示暂未开放访问。活动创建与开放后，页面进入实际创作流程。

HTTP 全链路验收在独立测试实例执行，脚本会创建活动、上传素材并修改测试配置。在仓库根目录提供该实例的管理员密码后运行：

```bash
GALLERY_TEST_PASSWORD='<验收实例密码>' python scripts/smoke.py --base-url http://127.0.0.1:18080
GALLERY_TEST_PASSWORD='<验收实例密码>' python scripts/smoke.py --base-url http://127.0.0.1:18080 --ai
```

`--ai` 会启用真实 AI 前后审，并使用服务端已配置的连接。备份、验证和恢复命令见[部署与运维](./deployment-and-operations.md)。

## 测试范围与发布协作

### 开发一个功能增量

先定位产品或审核规则，再按[架构与模块](./architecture.md)确定实现位置。接口改动同步维护 OpenAPI、后端参数及权限、前端类型与状态反馈；数据库变更新增嵌入迁移并更新期望版本。

变更提交前核对工作区，仅暂存本任务文件，采用约定式提交并按已配置分支关系推送。代码注释与文档使用中文，描述当前行为。注意保持文档与接口契约同步更新。

### 按改动范围验证

测试文件与实现同包放置，覆盖状态和权限等业务边界。优先运行改动包或对应浏览器场景；接口、状态机或依赖基础变动再扩大验证范围。

| 变更范围 | 优先检查 | 目的 |
| --- | --- | --- |
| AI 协议、模型列表、Key 池、关键词 | `go test ./internal/ai` | 单次调用、华为云请求与 Base64 结果、模型响应边界、凭据轮询和归一化 |
| 图片、下载与存储 key | `go test ./internal/media` | 字节/像素边界、协议主机、EXIF、派生图与路径 |
| 任务、复审、发布与恢复 | `go test ./internal/application` | 快照、幂等、会话占位、租约、重试、配额预占/单次消费/补给与事务 |
| HTTP、Cookie、媒体与 WebSocket | `go test ./internal/transport` | 身份、CSRF、Origin、资源归属、配额数值隔离、公开字段和连接失效 |
| 日志缓冲 | `go test ./internal/logmonitor`；并发修改时加 `-race` | 容量、游标、白名单投影与并发访问 |
| 画廊事件、离线、反馈状态 | 前端 `npm test` | 去重、撤展、排队和恢复状态 |
| 页面、海报、布局、管理日志 | 前端 `npm run test:browser` | 真实浏览器交互、截图和网络恢复 |
| 开发 CLI | 根目录 `node scripts/cli-smoke.mjs` | 初始化、监督、代理、端口、重启与退出 |

后端命令均在 `backend/` 执行。需要发布级综合检查时：

```bash
cd backend
go test ./...
go vet ./...
go build ./...
```

前端在 `frontend/` 执行：

```bash
cd frontend
npm run api:generate
npm test
npm run build
```

`build` 包含 `vue-tsc --noEmit` 与 Vite 生产构建。契约生成后检查 `schema.d.ts` 的差异，确认响应新增字段、空值与枚举均有对应处理。

### 浏览器与独立实例验收

[Playwright 配置](../../frontend/playwright.config.ts)启动独立 `18173` 端口 Vite，单 worker 运行固定 API 内容，Windows 使用已安装 Edge。其他系统准备 Chromium 后执行 `npm run test:browser`；截图与失败轨迹位于 `.runtime/playwright/`。测试涵盖首页 320–1440px、海报键盘操作、撤展原因、实时日志控制及大屏揭幕分区。

CLI 验收会操作本工作区开发实例，执行前先停止现有 CLI。其独立数据位于 `.runtime/cli-smoke/`，保留数据便于排错。

HTTP 全链路用[scripts/smoke.py](../../scripts/smoke.py)在独立服务与数据集执行，配置该测试实例的 `GALLERY_TEST_PASSWORD` 后运行：

```bash
python scripts/smoke.py --base-url http://127.0.0.1:18080
```

该脚本会创建活动、上传素材并变更配置。`--ai` 发起真实审核，`cmd/probe` 发起真实能力请求；按[开发指南](./setup-and-workflow.md)准备供应商连接。本地池容量由 `scripts/load_test.py` 验证，停服备份与恢复由 `scripts/backup.py` 验证。生产部署与备份恢复命令见[部署与运维](./deployment-and-operations.md)。

### 构建与发布协作

前端交付正式 `frontend/dist/`，主后端交付 `server`、`migrate`、`bootstrap` 和需要迁移旧媒体时的 `migrate-media`。remote 另在 `distributed-trial/domestic-node/` 独立构建 `./cmd/server`，部署其数据库、主密钥、恢复目录与私有桶。SQL 与关键词种子嵌入主程序，Node.js 用于开发构建。生产 Nginx 代理主服务 `/api`、`/ws`；验证台页面保留独立用途。

双节点改动在两个 Go module 下分别运行 `go test ./...`，前端运行类型生成、单元测试和构建；`node scripts/verify-distributed.mjs --browser` 会启动独立主/国内后端及模拟供应商，验证完整业务流程。上线前再结合真实对象存储、供应商凭据与实际网络环境完成联调检查。

发布前记录源码版本、Go 构建版本和迁移版本。前端上传新哈希资源后切换入口 HTML，保留旧资源供已打开页面使用；后端停服、备份、安装产物、迁移、启动，再检查就绪、后台登录、媒体和大屏同步。工具链升级须重建并重启运行程序，`go version -m <程序路径>` 可核对实际编译版本。

数据回退按对应应用版本和完整备份评估迁移兼容性。密码摘要与主密钥用途独立，恢复时保持配置密文所用主密钥可用；生产参数、Compose、systemd、Nginx 和停服快照命令见[部署与运维](./deployment-and-operations.md)。上线前请在目标服务器核验 TLS、容器权限、实际绘图、并发容量与移动端保存体验。

## 故障定位

先取得页面错误中的请求编号，再关联后台实时日志、进程标准输出与数据库的任务/审核记录。后台日志仅保留当前进程最近 1000 条；较长时间问题使用部署采集的标准输出。

| 现象 | 定位顺序 |
| --- | --- |
| 新实例首页空场 | 检查活动是否已创建、开放且公开；初始 404 为正常空场响应 |
| 启动失败或 ready 失败 | 检查数据库路径、迁移版本、秘密读取和运行账号目录权限 |
| `SESSION_BUSY` | 查同一会话的进行中任务，特别是保留占位的 `UNKNOWN` |
| `QUEUE_FULL` 或等待较长 | 检查等待量、当前租约、并发配置、供应商和审核耗时 |
| 绘图 `UNKNOWN` | 查看请求编号及已知结果线索；供应商核实后选择确认未生成或恢复已知结果 |
| 配置测试失败 | 核对 API 根地址、模型能力、响应格式、Key 池健康和图片下载允许主机 |
| API 额度回退至图库 | 后台检查剩余与预占、任务回退原因及素材池；`UNKNOWN` 保留预占，核实后恢复或释放 |
| 配额编辑或重置冲突 | 重新读取独立 `quotaVersion`；普通消费保持该版本，其他管理员的额度变更与补给会更新它 |
| 模型列表获取失败 | 检查根地址与当前版本、模型枚举权限；换地址后填新 Key 或明确清空；未提供 models 时手填模型名 |
| 华为云提示词超限 | 将画风模板、用户描述及追加比例文本合计缩短至 800 个 Unicode 字符以内 |
| 登录或写操作失败 | 核对 Cookie Secure 与 HTTPS、完整 Origin、CSRF；401 后重新建立对应身份 |
| API 返回 HTML / 502 | 检查静态回退和 API 路由优先级、后端监听及代理目标 |
| 图片不可访问 | 检查活动公开状态、作品状态、存储清单；启用加速时检查 internal 路径及共享卷 |
| 大屏实时中断 | 检查 `/ws` 的 101、Origin、Upgrade 头和超时，再观察 HTTP 同步和固定内容保护 |
| 日志重置提示 | `restart` 为新进程，淘汰为缓冲追赶不足；按现有游标继续读取 |
| 海报生成失败 | 检查作品与二维码同源接口、字体资源、图片解码；查看对应请求编号 |

排查数据库或日志时使用任务、作品、run 和请求编号，保持凭据、Cookie、请求体及图片 Base64 在受控服务端范围内。
