# 国内执行器与双节点验证工程

本目录包含正式应用复用的独立国内执行器，以及用于供应商/对象存储验证的独立主节点和测试台。正式业务使用根目录 `backend/`、`frontend/`，通过 `/internal/v1` 连接这里的 `domestic-node/`；两个后端分别构建、启动和持久化。local 模式继续支持本地媒体。

## 目录

```text
distributed-trial/
  main-node/          # 海外主节点，独立 Go module
  domestic-node/      # 正式国内执行器及兼容验证协议，独立 Go module
  web/                # 测试工作台，由主节点提供静态文件
  scripts/verify.mjs  # 隔离数据与端口的本地联调验收
  lib/               # 启动器排他锁与所有者校验
  run.mjs             # 前台启动器
  CONTRACT.md         # 正式内部协议与兼容验证台接口
  .runtime/           # 本地测试数据、随机凭据与构建产物，Git 忽略
```

## 正式应用接入

正式主服务配置 `GALLERY_NODE_URL` 和至少 24 字符的 `GALLERY_NODE_TOKEN`，连接国内节点 HTTPS 或本机 SSH 隧道 HTTP；国内使用相同 `TRIAL_NODE_TOKEN`、独立 `TRIAL_MASTER_KEY`、数据目录、私有桶及中文字体。未配置节点的主服务继续 local。主服务负责会话、文字前审、配额、发布和 WS；国内按后台任务快照执行生图、图片后审/复审、素材/二维码和海报。

管理员图片经主服务有界流式转交，浏览器通过授权短链直接展示和下载。正式接口、迁移与归档见[双节点媒体与海报](../docs/developer-guide/dual-node-media.md)，部署见[部署与运维](../docs/developer-guide/deployment-and-operations.md#正式双节点部署)。完整联调从根目录运行 `node scripts/verify-distributed.mjs --browser`。

现有活动二维码继续使用 CDN `qrUrl`，媒体迁移保留原地址；国内海报按需读取并瞬态合成，外部二维码保持原 CDN 资源。后台也支持选择已检查素材 `qrAssetId`，活动在两种来源中选择一种。

以下启动器和测试台用于独立链路验证，其管理员 Token 与正式 Cookie 会话分别管理。

## 一条命令启动本地测试

在项目根目录执行：

```bash
node distributed-trial/scripts/install-poster-font.mjs
node distributed-trial/run.mjs mock
```

需要 Node.js 22.12 以上与项目使用的 Go 1.27.3 工具链，首次构建会下载各 Go module 的依赖。启动器在当前终端运行，默认地址：

| 服务 | 地址 |
| --- | --- |
| 测试台及主节点 | `http://127.0.0.1:8091` |
| 国内任务节点 | `http://127.0.0.1:8092` |
| 模拟私有对象服务 | `http://127.0.0.1:8093` |

终端会显示随机管理员测试 Token，将其填入测试台后连接。测试凭据保存在本目录 `.runtime/local.env`；只使用本测试版生成的凭据，根目录 `.env` 保持原用途。按 Ctrl+C 停止本次启动的节点，重新执行命令会复用数据。Windows 启动器通过终止所持有的子进程停止服务，持久化任务按重启恢复规则处理。

默认使用模拟生成的几何图片和模拟图库。图片服务验证签名及有效期，浏览器通过普通图片元素显示，并通过链接直接下载。字体安装脚本从官方固定版本下载思源黑体及许可、核对 SHA-256，保存于 `.runtime/fonts/`；可通过 `TRIAL_POSTER_FONT` 指定其他可用中文 TTF/OTF 字体。缺少字体时，国内节点仍可处理生图，新海报请求提供明确错误。

## 操作路径

1. 连接管理员测试 Token，填写原始提示词和可选画风提示词，提交任务。
2. 查看任务阶段：主节点受理、国内生图、对象上传、图片后审和自动发布。
3. 从公开馆藏查看实际对象域名、短期链接到期时间。原图直接打开下载链接；点击制作海报，等待国内节点合成、上传完成后，点击海报下载链接。
4. 将配额设为 `1`，完成一次 API 来源测试任务后再提交，检查图库回退提示及剩余额度；点击重置补给。
5. 撤展作品或隐藏活动，确认馆藏移除并停止签发新链接；误撤恢复后重新取链接。
6. 停止并启动某一节点，检查已有任务、配额与对象仍可恢复。

模拟模式的 `AI` 表示走模拟 API 生成路径，不会请求真实模型，也不会产生真实模型费用。启用真实华为云后，同一操作会调用所配置模型。前审只发送原始用户提示词，画风提示词用于绘图；前审在主节点、图片后审在国内节点执行，各自默认关闭。

## 两台服务器独立部署

配置和命令见 [独立部署与验收指南](../docs/specs/dual-node-testbench.md)。国内节点先启动；主节点通过 `TRIAL_WORKER_URL` 连接国内节点。每个后端都可以直接编译成单独二进制运行，启动器仅提供开发便利。

建议先用 `mock` 生成与 `cos` 存储的组合验证测试桶，再切换 `huawei` 生成。先确认私有对象 PUT/HEAD、签名访问、普通图片展示、原图直接下载及国内海报，再测量国内节点到华为云的大响应接收。LHCOS 不提供桶级 CORS，本链路直接适配其能力。

## 本地验收

```bash
cd distributed-trial/main-node
go test ./...
go vet ./...
cd ../domestic-node
go test ./...
go vet ./...
cd ..
node --test scripts/launcher-lock.test.mjs
node scripts/verify.mjs
```

已经安装主项目前端的 Playwright 依赖和浏览器时，可附加真实浏览器验收：

```bash
node distributed-trial/scripts/verify.mjs --browser
```

上述最后一条从项目根目录运行；Windows 使用现有 Edge，其他系统使用 Playwright Chromium。验收前安装中文字体或设置 `TRIAL_POSTER_FONT`。脚本使用随机端口、随机 Token、独立 `.runtime/verify-时间戳/` 数据，结束后停止所启动的进程，保存 JSON 报告、日志与可选截图。脚本固定模拟模式，并故意不给测试页面 CORS 授权，验证直显和下载路径。

## 范围

独立验证台提供单活动工作台、异步任务、配额、对象直连与可见性验证。正式 Vue/Go 应用提供匿名会话、多活动历史、画风、关键词、复审、二维码、WebSocket 大屏、旧媒体迁移和归档，并复用这里的国内执行器。正式生产页面使用 `frontend/dist`。

私有签名链接具有有限有效期。撤展立即停止新授权，已发链接在到期前仍可能有效。LHCOS 公网默认域名会附带强制下载响应头，海报和原图通过导航链接直接下载，前端无需读取图片字节，主节点只返回 JSON；上线前可在目标手机浏览器中验证保存体验。
