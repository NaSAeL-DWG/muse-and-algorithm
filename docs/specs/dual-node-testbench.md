# 双节点对象存储测试版

## 定位与节点边界

验证工程位于 [`distributed-trial/`](../../distributed-trial/README.md)。其中 `main-node/` 与 `web/` 为独立测试台，`domestic-node/` 同时提供正式主服务使用的 `/internal/v1` 执行器。各后端拥有独立 Go module、入口、环境、数据库和构建产物；本指南命令面向验证台，正式部署见[部署与运维](../developer-guide/deployment-and-operations.md#正式双节点部署)。

```text
浏览器 ──业务 JSON──> 主节点 ──任务 JSON──> 国内节点 ──生图──> 华为云
    │                  │                    │
    │                  └──仅存对象清单      └──图片上传──> LHCOS
    └────────────────短期签名链接直接下载─────────────────┘
```

主节点持有管理员测试台、单活动配额、任务、原始提示词与绘图提示词、对象清单、发布及撤展状态。国内节点持有供应商连接快照、任务执行状态、待上传图片、派生图和海报。图片字节、海报合成与视觉审核请求在国内节点处理，主节点的媒体查询只返回元数据和链接。

节点与验证台接口见 [`CONTRACT.md`](../../distributed-trial/CONTRACT.md)，产品依据见[国内生图节点与对象存储方案](./domestic-node-design.md)。正式业务已接入 remote，正式接入架构见[双节点媒体与海报](../developer-guide/dual-node-media.md)。

## 1. 本地启动

在项目根目录运行：

```bash
node distributed-trial/scripts/install-poster-font.mjs
node distributed-trial/run.mjs mock
```

访问 `http://127.0.0.1:8091`，将终端显示的随机管理员 Token 填入测试台。国内节点监听 `127.0.0.1:8092`，模拟私有对象服务监听 `127.0.0.1:8093`。Token 保存在本目录 `.runtime/local.env`，本地数据分别位于 `.runtime/main-data` 与 `.runtime/domestic-data`。首次执行需要可用的 Go 1.27.3 和 Node.js 22.12 以上。

字体安装脚本下载官方固定版本思源黑体及许可，校验 SHA-256 后保存到测试版 `.runtime/fonts/`。模拟启动器自动读取该路径，也可用 `TRIAL_POSTER_FONT` 覆盖。模拟对象服务有独立地址及签名校验；浏览器普通图片元素显示作品，原图和国内合成海报通过链接直接下载。

启动器串行处理陈旧锁回收，并按所有者收尾。初始化被强行中断且提示遗留 `.claim.json` 时，先确认该文件记录的进程已退出，再将文件移到测试目录的 `.deletedfiles/` 后重新运行；日常退出由启动器自动归档锁。

## 2. 国内节点配置

在国内腾讯云服务器准备独立目录，例如 `/opt/salon-trial/domestic-node`。从仓库复制 `distributed-trial/domestic-node/`，其构建不依赖主节点源码。

```bash
cd /opt/salon-trial/domestic-node
go build -o bin/server ./cmd/server
```

以该节点的 [`.env.example`](../../distributed-trial/domestic-node/.env.example) 为配置模板。真实模式的核心配置为：

```dotenv
TRIAL_ADDR=127.0.0.1:8092
TRIAL_DATA_DIR=/var/lib/salon-trial-domestic
TRIAL_NODE_TOKEN=<与主节点一致的独立随机Token>
TRIAL_MASTER_KEY=<32字节随机数的Base64>
TRIAL_GENERATION_MODE=mock
TRIAL_STORAGE_MODE=cos
COS_BUCKET=<Bucket-Appid>
COS_REGION=ap-guangzhou
COS_BUCKET_URL=https://<Bucket-Appid>.cos.ap-guangzhou.myqcloud.com
COS_SECRET_ID=<仅测试桶所需权限的SecretId>
COS_SECRET_KEY=<对应SecretKey>
TRIAL_REVIEW_ENABLED=false
TRIAL_POSTER_FONT=/var/lib/salon-trial-domestic/fonts/NotoSansCJKsc-Regular.otf
```

先使用 `mock + cos` 验证存储；它会上传测试图片。通过后将生成模式设为 `huawei` 并填写：

```dotenv
TRIAL_GENERATION_MODE=huawei
HUAWEI_BASE_URL=https://api.modelarts-maas.com/v1
HUAWEI_API_KEY=<已开通模型的MaaS凭据>
HUAWEI_MODEL=qwen-image
HUAWEI_SIZE=1024x1024
TRIAL_POOL_DIR=/var/lib/salon-trial-domestic/pool
```

`TRIAL_POOL_DIR` 存放已检查的真实图库素材，用于真实模式的配额回退。国内节点读取图片、验证、生成派生图并上传，主节点只得到清单。对象存储与服务器选同地域；内网访问路径以节点实际 DNS 和请求测量为准。

图片后审通过该节点的 `TRIAL_REVIEW_*` 配置单独开启。持久化配置快照用 `TRIAL_MASTER_KEY` 加密，该密钥与国内节点数据库一起制定恢复方案，密钥独立保存。

将字体安装脚本获取的 `NotoSansCJKsc-Regular.otf` 与 `LICENSE` 一并放入国内节点字体目录，设置服务用户可读。字体缺失或无效时，服务保持运行，新海报返回 `POSTER_FONT_UNAVAILABLE`。修改字体路径后重启国内服务；已生成海报保持原对象，模板版本固定为 `poster-v1.png`。

点击制作海报后，独立海报任务进入 `QUEUED → RENDERING → UPLOADING → READY`，生成 1200×1600 PNG。重启时渲染任务可重新合成，上传阶段复用暂存文件；失败后显式点击重试。海报从已完成且审核通过或跳过的作品读取，原图三项清单与生图配额保持原值。

对象链接通过 `TRIAL_LINK_TTL_SECONDS` 设置有效期，范围为 10–3600 秒，默认 300 秒。测试台在到期前主动续签；最短值用于快速过期验证，常规试运行保留默认值。

在同一数据目录从模拟存储切换到 COS 时，历史模拟作品仍使用原对象地址，国内节点会继续监听模拟对象端口；保持 `TRIAL_OBJECT_PUBLIC_URL`、端口及访问路由可用。也可为真实部署使用新数据目录，将本地模拟场景与真实桶验证分别保存。

## 3. 海外主节点配置

准备 `/opt/salon-trial/main-node` 与 `/opt/salon-trial/web`，分别复制对应目录。只需编译主节点：

```bash
cd /opt/salon-trial/main-node
go build -o bin/server ./cmd/server
```

基于主节点的 [`.env.example`](../../distributed-trial/main-node/.env.example) 配置：

```dotenv
TRIAL_ADDR=127.0.0.1:8091
TRIAL_DATA_DIR=/var/lib/salon-trial-main
TRIAL_WEB_DIR=/opt/salon-trial/web
TRIAL_WORKER_URL=https://worker.example.com
TRIAL_NODE_TOKEN=<与国内节点一致的独立随机Token>
TRIAL_ADMIN_TOKEN=<另一组独立随机Token>
TRIAL_MASTER_KEY=<主节点独立的32字节Base64密钥>
TRIAL_PRECHECK_ENABLED=false
```

需要文字前审时配置 `TRIAL_PRECHECK_ENABLED=true`、`TRIAL_MODERATION_BASE_URL`、`TRIAL_MODERATION_API_KEY`、`TRIAL_MODERATION_MODEL`。主节点只把原始用户提示词送给审核模型，模板保留在生成请求中。

管理 Token 和节点 Token 分开，浏览器只输入管理 Token；国内接口验证节点 Token。管理 Token 仅保留在页面内存，刷新页面需重新连接。页面的公开馆藏不返回活动配额数值。

可用 Node.js 生成随机值，每次执行产生一组新值：

```bash
node -e "console.log(require('node:crypto').randomBytes(32).toString('hex'))"
node -e "console.log(require('node:crypto').randomBytes(32).toString('base64'))"
```

第一条适用于 Token；第二条适用于加密主密钥。两个节点的节点 Token 必须相同，其余秘密按各自用途保管。已有任务的加密密钥保持可恢复。

## 4. 进程与 HTTPS

开发时可通过启动器读取独立环境文件：

```bash
node distributed-trial/run.mjs domestic --env domestic-node/.env
node distributed-trial/run.mjs main --env main-node/.env
```

两条命令分别在对应服务器的终端运行；`--env` 相对路径基于 `distributed-trial/`，数据路径建议使用绝对路径。直接部署二进制时通过进程环境提供同样变量，Node.js 仅用于开发启动器。

Linux 可使用两份独立 systemd 单元，以下是国内节点模板，替换目录和服务用户后使用：

```ini
[Unit]
Description=Salon Trial Domestic Node
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=salon
Group=salon
WorkingDirectory=/opt/salon-trial/domestic-node
EnvironmentFile=/etc/salon-trial/domestic.env
ExecStart=/opt/salon-trial/domestic-node/bin/server
Restart=on-failure
RestartSec=3
TimeoutStopSec=30
UMask=0077
NoNewPrivileges=true

[Install]
WantedBy=multi-user.target
```

主节点单元将描述、工作目录、环境文件与 ExecStart 替换为主节点对应路径。由部署用户预先创建数据目录并赋予服务用户写权限；环境文件设置受限读取权限。

两台服务器的 Go 服务监听本机地址，通过各自 Nginx 提供 HTTPS。国内域名只代理 `/internal/` 至 `127.0.0.1:8092`，并通过防火墙或 Nginx 来源限制只允许主节点出口访问；主节点域名代理测试台与 `/api/` 至 `127.0.0.1:8091`。节点接口采用短请求接纳与轮询，HTTP 超时不取消持久化生图任务。图片域名直接使用目标对象存储，不配置主节点媒体反向代理。

仓库提供国内节点的[首次安装脚本](../../distributed-trial/deploy/install-domestic.sh)、[受限 systemd 单元](../../distributed-trial/deploy/salon-trial-domestic.service)和[模拟节点验收脚本](../../distributed-trial/deploy/verify-domestic.mjs)。安装脚本使用专用非 root 账户，把程序、数据和环境分别放入 `/opt/salon-trial/domestic-node`、`/var/lib/salon-trial-domestic`、`/etc/salon-trial/domestic.env`，遇到现有目标会停止供运维核对。

对象存储尚未配置时，可先部署 `mock + mock` 并仅监听本机 `8092/8093`，通过 SSH 隧道执行鉴权、幂等、签名图片及重启恢复验证。真实环境文件使用受限权限单独传递，SSH 私钥直接通过客户端 `-i` 参数引用。维护命令为 `sudo systemctl status salon-trial-domestic` 和 `sudo systemctl restart salon-trial-domestic`；完成对象存储配置后再建立主节点的受控 HTTPS 通道。

## 5. LHCOS 目标桶验收

1. 在腾讯控制台确认产品为 Lighthouse 版轻量对象存储、桶私有读写、正确地域与 endpoint；节点使用限定测试桶和对象前缀的凭据。
2. 使用 `mock + cos` 提交一幅测试图，检查国内节点完成原图、展示图、缩略图上传与元数据校验，主节点只持有对象清单。
3. 在真实测试台域名打开馆藏，核对浏览器 Network 中图片请求直接发往桶域名。
4. 点击原图下载，再制作海报、等待准备完成并点击海报下载，确认请求直达桶域名且得到实际文件，分别记录桌面、iOS Safari 和微信浏览器结果。
5. 去掉对象链接中的授权参数，确认私有访问拒绝；等待短期链接到期，确认旧链接失效且重新授权后可用。
6. 撤展、隐藏活动后确认新授权被拒绝。旧链接的剩余有效期是当前访问边界。
7. 最后改为 `huawei + cos`，测量国内节点接收完整生图响应、上传、后审和浏览器读取的耗时与错误。

腾讯云客服确认 LHCOS 不提供桶级 CORS 接口，依据及实测见[产品核实](./lhcos-product-notes.md)。测试台展示使用不带 `crossOrigin` 的普通图片，下载通过签名链接导航；海报由国内节点生成后上传轻量桶。整个用户流程无需浏览器读取跨域图片字节，主节点只传 JSON。

## 6. 恢复与配额检查

同一任务编号和摘要重投复用国内任务；摘要不同返回冲突。生成结果已暂存时，上传重试复用文件；国内节点在生成受理边界中断时记录 `UNKNOWN`，保持主节点预占。主节点提交或查询暂时失败后继续协调同一任务。

对象清单成功接纳与配额消费在主节点事务中执行，重复查询与重启保持一次消费。图片后审拒绝或异常保留已消费额度。额度耗尽或被在途任务预占时，新任务固定为图库来源；真实图库为空时显示任务错误，按来源保持原余额。

验证台提供待上传任务重试。正式应用另有已有结果恢复、确认失败与独立自动复审入口，沿固定国内编号和执行快照运行；具体边界见[双节点媒体与海报](../developer-guide/dual-node-media.md)。

## 7. 验证命令与交付边界

```bash
cd distributed-trial/main-node
go test ./...
go vet ./...
cd ../domestic-node
go test ./...
go vet ./...
cd ..
node --test scripts/launcher-lock.test.mjs
node scripts/verify.mjs --browser
```

浏览器验收复用原前端已安装的 Playwright 依赖；Windows 使用 Edge。先安装中文字体或设置 `TRIAL_POSTER_FONT`；纯 HTTP 联调可以省略 `--browser`。测试数据保存在独立 `.runtime/verify-时间戳/`，脚本结束时关闭自身启动的节点。模拟对象服务不提供 CORS 响应头，以贴近真实轻量桶环境并验证普通图片显示和直接下载流程。

本地自动化检查覆盖幂等受理、配额与回退、对象直连、私有签名、可见性、重启恢复、海报复用及直接下载。部署到实际服务器时，可继续结合真实 COS 桶、华为云模型凭据与目标手机浏览器完成最终实测。

在部署了中文字体和真实对象存储的国内节点上，可按以上链路验证 `mock` 或 `huawei` 生图与私有桶上传：原图、展示图、缩略图、清单及 1200×1600 PNG 海报均可上传校验，未签名请求返回 403，主节点仅返回 JSON 元数据，浏览器通过普通图片元素展示并通过导航链接直接下载原图和海报。

已存在公开作品时，可执行[直显与下载验收](../../distributed-trial/deploy/verify-direct-download.mjs)：

```bash
node distributed-trial/deploy/verify-direct-download.mjs \
  http://127.0.0.1:8091 \
  distributed-trial/.runtime/direct-download-report \
  <公开作品编号>
```

脚本会为该作品请求海报、实际保存两个下载文件、检查 PNG 尺寸及内容、私有访问、窄屏布局和主节点 JSON 响应，输出脱敏报告及截图；签名链接只在内存使用。省略作品编号时选择公开列表中的第一件作品。

[服务器对象探针](../../distributed-trial/deploy/verify-cos.go)只读取已完成任务，执行 HEAD、签名及未签名 GET、清单比对、GetBucketCORS 和 OPTIONS，并记录 DNS 与实际连接远端。它使用国内节点模块已有 SDK 依赖构建，环境文件只从服务器本地读取，报告省略凭据和授权链接：

```bash
cd distributed-trial/domestic-node
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o .runtime/bin/verify-cos ../deploy/verify-cos.go
# 将工具部署至国内节点后，以有权读取环境文件的身份执行：
sudo /opt/salon-trial/domestic-node/bin/verify-cos /etc/salon-trial/domestic.env <已完成的测试任务编号>
```

可使用[浏览器对象探测脚本](../../distributed-trial/deploy/probe-storage-browser.mjs)分别检查普通图片、跨域图片、下载读取和 Canvas。脚本读取只保存在受限运行目录的短期链接 JSON，不在报告中输出授权链接：

```bash
node distributed-trial/deploy/probe-storage-browser.mjs \
  .runtime/deploy-domestic/links.json \
  .runtime/deploy-domestic/browser-report.json
```

默认测试 origin 为 `http://127.0.0.1:8091`，运行前请保持该端口空闲。脚本复用项目 Playwright 依赖，执行结束会关闭临时页面服务，保存脱敏结果和截图。上线前可针对实际域名与目标手机浏览器补充实测。
