# 前端实现与实时状态

## 路由与状态组织

前端入口为[main.ts](../../frontend/src/main.ts)，路由定义位于[router.ts](../../frontend/src/router.ts)。页面使用 Vue Composition API 的局部响应式状态，共用逻辑位于 `api`、`realtime`、`composables` 与后台反馈工具中。

| 路由 | 页面及职责 |
| --- | --- |
| `/` | `HomeView.vue`：读取当前活动、提交、进度、个人历史、馆藏和作品详情 |
| `/activities/:activityId` | 同一 HomeView，读取指定活动；结束活动提供只读馆藏 |
| `/screen` | 懒加载 `ScreenView.vue`，通过 `useScreen` 维护画墙、揭幕与离线状态 |
| `/admin` | 懒加载 `AdminView.vue`，管理会话和活动选择，按选项卡挂载面板 |
| `/privacy`、`/terms` | 懒加载 `LegalView.vue`，分别展示隐私协议及使用条款 |
| 其他路径 | `NotFoundView.vue` |

新增跨页面业务状态时先判断状态的所有者与生命周期。当前参与者会话 CSRF、管理员 CSRF 位于 API 模块内存，活动及作品位于对应页面，大屏同步独立封装在组合式函数中。

首页与大屏页脚共用 [LegalLinks.vue](../../frontend/src/components/LegalLinks.vue)，协议入口在新标签页打开，保留原页面的创作与播放状态。[LegalView.vue](../../frontend/src/views/LegalView.vue)集中维护试行文案、日期与排版，支持直接访问和页内切换。内容描述当前匿名会话、本地存储、AI 数据处理、公开展示与活动留档；组织者可根据实际活动完善供应商、联系渠道和留存安排。隐私告知内容的维护可参考[个人信息保护法](https://www.cac.gov.cn/2021-08/20/c_1631050028355286.htm)。

## 访问统计

开源默认构建未在 `frontend/index.html` 内置第三方访问统计脚本。部署方如需接入 Cloudflare Web Analytics 等统计服务，应自行注入对应站点脚本并同步更新 `LegalView.vue` 中的隐私说明。

## HTTP 客户端与类型

[api/client.ts](../../frontend/src/api/client.ts)统一发送相对 `/api` 请求，自动处理 JSON/FormData、同源 Cookie、CSRF 与幂等键。`ensureSession` 复用正在建立的匿名会话请求，避免并发重复创建。

管理请求收到 `401` 后清空管理员 CSRF 并触发 `salon:admin-expired`，后台退出认证状态，当前面板随之卸载。`errorMessage` 将稳定错误码与请求编号转为用户可读信息；版本冲突要求刷新当前数据。

`adminErrorMessage` 在后台追加本地 HTTP 状态与错误码，沿用本地请求编号，并将可选 `details` 中的上游状态、错误码、类型、请求编号和脱敏源消息按纯文本分行显示。模型列表反馈与管理操作反馈共用该格式。参与者继续调用简洁的 `errorMessage`；源消息的权限、脱敏及 2000 字符上限由服务端落实。

[schema.d.ts](../../frontend/src/api/schema.d.ts)由 OpenAPI 生成，[types.ts](../../frontend/src/api/types.ts)提供常用别名、事件 payload 判断及任务展示标签。修改字段先维护[契约](../openapi.yaml)，运行 `npm run api:generate`，再更新调用点。生成文件随契约提交，人工类型补充集中在 `types.ts`。

## H5：受理、恢复与馆藏

[HomeView](../../frontend/src/views/HomeView.vue)按活动读取基本信息、画风与公开馆藏，再建立匿名会话、恢复任务。页面状态区分 `loading / ready / empty / error`，404 活动呈现空场或暂未开放访问。

提交前检查署名、提示词和画风，将请求内容与 UUID 幂等键存入 `sessionStorage` 的 `salon-submission`。网络结果不确定时，同内容重试继续使用这个键；受理后清除提交记录。署名保存在 `localStorage`，任务归属与恢复依赖服务端 Cookie。

页面每 4 秒读取个人任务，每 15 秒校准活动、画风与馆藏；后台标签页暂停这些定时读取。任务列表合并跨活动进行中记录与当前活动历史，防止活动切换后遗漏仍占用会话的任务。`jobFinished` 综合任务状态、后审阶段及作品状态，`UNKNOWN` 持续呈现待核实信息。

新作品发布后重新请求公开馆藏，打开详情时再次读取作品。馆藏校准发现撤展或活动隐藏后清理详情；最新结果与创作历史按纯文本显示 `withdrawalReason`。服务端决定图片访问，前端更新负责及时清理已挂载内容。

提交响应与个人 Job 的 `quotaFallback`、`notice` 用于呈现本次活动额度回退原因，耗尽与预占占满采用不同提示。H5 保留提交时返回的说明，并在进度、最新结果及个人历史中显示任务提示；公开页面展示来源和提示，数值由后台专属配额接口管理。手动图库任务沿用常规“灵感盲盒”说明。

## 大屏：事件与展示状态

[gallery.ts](../../frontend/src/realtime/gallery.ts)是可独立测试的画廊状态逻辑，保存 `items`、`queue`、`current`、作品版本表与已见事件集合。当前画墙最多挂载 48 件作品，独立揭幕停留 6 秒，预计排队超过 120 秒时直接入墙。

事件先去重再比较 `stateVersion`。撤展事件立即移除画墙、队列和当前揭幕，重新揭幕使用独立事件编号并复用作品。快照仅应用 `APPROVED` 作品，清理已失效揭幕，再按展示方式恢复画墙与排队。

[useScreen.ts](../../frontend/src/realtime/useScreen.ts)协调网络、同步与展示：

1. 读取活动、参与者会话和已检查固定素材，连接当前站点 `/ws`。
2. 在 HTTP 同步期间缓冲实时事件，应用一致快照或增量后合并缓冲，并排除已被 HTTP 游标覆盖的旧事件。
3. 揭幕前重新请求公开作品，核对最新状态和版本，报告实际 `REVEAL/WALL` 方式。
4. WebSocket 失败按 1–10 秒退避重连，连接建立超时为 5 秒；HTTP 同步使用可取消超时与响应序号隔离旧请求。
5. 定期校准 HTTP，正常默认最长间隔 5 秒；游标失效时重新获取快照。

持续失联达到配置时限后，清空实时画墙、队列与揭幕并切换固定素材。时限默认 30 秒、界面可设 5–300 秒，固定素材最多预载 24 张。local 预载为页面 Blob URL，remote 使用图片元素加载授权入口后的存储图片，已加载内容留在页面内存。恢复后取新快照并回到实时状态。卸载时中止请求、关闭 socket/音频并清理定时器和本页资源。

动效开关和离线阈值存入 `localStorage`；初始动效遵循 `prefers-reduced-motion`。声音由现场操作显式启用，运行时通过 Web Audio 播放短音。

## 后台面板

[AdminView](../../frontend/src/views/AdminView.vue)恢复管理员会话、加载活动列表并保存当前选择；Naive UI 提供表单、弹窗及状态反馈。多数选项卡采用 `display-directive="if"`，切离时卸载组件并清理所属任务。

| 面板 | 当前职责 |
| --- | --- |
| `ActivityPanel` / `StylesPanel` | 活动生命周期、公开设置、二维码、API 生图配额与补给；画风模板与内置预设初值 |
| `ConfigPanel` | 绘图及审核配置共用表单框架，获取模型列表、生成适配与预设、保存并生效、草稿管理及可选能力诊断 |
| `KeywordsPanel` | 词库版本、词条、来源与样例测试 |
| `RecordsPanel` | 审核执行和尝试，输入/输出自动复审 |
| `ArtworksPanel` | 已发布巡视、撤展、误撤恢复、重新揭幕与任务恢复操作 |
| `PoolPanel` | 已检查素材上传及管理预览 |
| `OperationsPanel` | 应急预设、恢复、操作记录、导出与归档 |
| `LogsPanel` | 运行日志增量读取、搜索、级别筛选和自动控制 |

[ConfigPanel](../../frontend/src/admin/ConfigPanel.vue)以当前表单根地址、展示版本与新填凭据发起模型列表 POST；保留原凭据时由后端按版本和根地址决定复用。返回模型进入可搜索下拉框，手工模型输入始终保留。请求使用 AbortController、20 秒页面时限与递增序号；连接、凭据、版本、生成协议或面板变化后清空候选列表，中止并隔离旧响应。

[ActivityPanel](../../frontend/src/admin/ActivityPanel.vue)单独读取配额，展示无限制或有限的配置/剩余/预占/可用数；默认每 5 秒刷新，也可手动读取。编辑时保存配额值和版本基线，后台轮询只更新实时读数，保留未提交的表单。普通资料保存省略未改的配额字段；明确修改带 `expectedQuotaVersion`，重置带当前配额版本。页面隐藏时暂停配额轮询；切换活动、会话失效及卸载时中止相关请求，保存或重置后重新读取。

生成配置分别保存 `source` 与 `provider`，前者选择 AI/本地池，后者选择 OpenAI/华为云 MaaS。华为云参数按钮填入 API 根地址、`qwen-image`、五种比例尺寸和 60 秒超时，填写 Key 后可直接「保存并生效」。候选模型选择和参数预设只更新表单；主操作先保存草稿再激活新版本，另保留「保存草稿」「激活草稿」及「测试草稿能力（可选）」。测试与激活针对已保存的草稿执行，未测试和失败结果均可激活；主保存流程只调用配置接口。完整参数见[开发指南](./setup-and-workflow.md#配置华为云-maas-文生图)。

[LogsPanel](../../frontend/src/admin/LogsPanel.vue)默认每 2 秒刷新，每次最多追赶 5 页、每页 200 条，页面保留服务端返回容量内的最近记录。自动刷新与自动滚动独立控制；关闭自动刷新会中止当前请求，清空只清当前视图并保留游标。切页或会话失效使面板卸载，轮询和请求随之清理。

## 海报、装饰与无障碍

[PosterDialog](../../frontend/src/components/PosterDialog.vue)使用同源作品图和活动二维码绘制 Canvas，宽度固定 1080px，高度按题名、完整题跋、图片比例与活动信息计算。生成前等待字体加载及图片 `decode()`，以 PNG Blob URL 提供下载。对话框处理焦点、Tab、Esc、滚动锁和关闭后的焦点恢复，生成链接替换按钮时接续键盘焦点。

上述 Canvas 路径用于 local。remote 通过海报 GET/POST 获取持久化状态，轮询 `PENDING`，READY 后直接导航存储链接；原图先获取 `/links`，临近到期时刷新并提示再次点击。海报与原图保持请求取消、旧响应隔离和撤展关闭。`MediaImage` 使用普通图片元素及 `no-referrer`，同源授权入口失败时有限重载以重新签发短链。后台展示媒体模式和节点诊断；活动二维码保留现有 CDN 地址，页面直接展示，亦可选择已检查素材。

[style.css](../../frontend/src/style.css)维护统一色板、布局和响应式断点，Bodoni Moda 与 Noto Serif SC 通过 Fontsource 随构建提供。`SalonDecoration`、`SalonSpecimen`、`SalonEmblem` 组织装饰，装饰忽略指针与读屏。馆藏和详情过渡由 Vue Transition 与 CSS 完成，减少动效设置下保留可操作的静态展示。页脚包含版权信息、协议链接与可配置的组织官网入口。

修改作品退场时保持“先停止交互并隐藏撤展内容，再移走空框”的顺序；修改大屏布局时让揭幕定位于页头与页脚之间的展区。对应浏览器检查覆盖窄屏、详情按钮、键盘、减少动效、撤展和揭幕分区，运行方式见[开发测试与发布](./setup-and-workflow.md)。
