# 部署与运维

系统以一个权威 Go 主服务和 SQLite 运行业务，媒体可选 local 私有目录或 remote 国内执行器与私有桶。前端静态资源与 API 使用同一域名，Nginx 接收公开请求。生产运行前按[开发指南](./setup-and-workflow.md)验收，接口以[OpenAPI](../openapi.yaml)为准。

部署方式：

- [前后端分别启动](#前后端分别启动)：本机开发、联调，两个终端独立运行。
- [前后端独立部署](#前后端独立部署)：前端静态站点与后端二进制分别构建、运行、更新，可放在不同服务器。
- [Docker Compose](#docker-compose)：使用仓库现成的容器编排。
- [正式双节点部署](#正式双节点部署)：正式主服务与独立国内执行器，保留已有主库与账户。

## 运行配置与秘密

后端读取运行环境变量，也可通过 `-env` 指定环境文件。项目根目录的 `.env` 已加入 Git 和 Docker 构建忽略规则；前端的环境目录保持在 `frontend/`。

| 配置 | 用途 |
| --- | --- |
| `GALLERY_ADMIN_PASSWORD` | 管理员登录密码，至少 12 个字符 |
| `GALLERY_MASTER_KEY` | 32 字节加密主密钥的 Base64 编码 |
| `GALLERY_AI_BASE_URL` / `GALLERY_AI_API_KEY` / `GALLERY_AI_MODEL` | 后端初始化审核与生成连接的测试配置 |
| `GALLERY_AI_TIMEOUT_MS` / `GALLERY_AI_MAX_RETRIES` | 环境测试连接的超时和重试参数 |
| `GALLERY_GENERATION_PROVIDER` | 首次初始化的生成适配：`OPENAI`（默认）或 `HUAWEI_MAAS`；生成来源初始仍为灵感盲盒 |
| `GALLERY_COOKIE_SECURE` | HTTPS 入口使用 `true` |
| `GALLERY_ALLOWED_ORIGINS` | 允许的浏览器来源，多个完整 origin 用逗号分隔 |
| `GALLERY_CAPTCHA_ENABLED` | 人机认证初始开关，`true` 时核验新创作，默认关闭；后台保存后以数据库版本为准 |
| `GALLERY_CAPTCHA_PROVIDER` | 初始认证供应商：`TENCENT`（默认）或 `ALIYUN_PNVS` |
| `GALLERY_CAPTCHA_APP_ID` / `GALLERY_CAPTCHA_APP_SECRET_KEY` | 验证码应用编号与应用密钥，只有编号可返回浏览器 |
| `GALLERY_CAPTCHA_SECRET_ID` / `GALLERY_CAPTCHA_SECRET_KEY` | 用于调用腾讯云票据核验 API 的云凭据 |
| `GALLERY_CAPTCHA_ALIYUN_APP_ID` / `GALLERY_CAPTCHA_ALIYUN_APP_KEY` | 阿里云 PNVS 图形认证方案编号与密钥，仅编号返回浏览器 |
| `GALLERY_TRUSTED_PROXIES` | 可信代理的 IP/CIDR 列表，逗号分隔；默认忽略转发头 |
| `GALLERY_ACCEL_PREFIX` | 生产私有图片内部路径，Compose 配置为 `/_protected_media/` |
| `GALLERY_NODE_URL` | 非空启用 remote；HTTPS 或本机 HTTP 隧道入口 |
| `GALLERY_NODE_TOKEN` | 至少 24 字符，与国内 `TRIAL_NODE_TOKEN` 一致，仅后端持有 |

已有项目的 `VITE_AI_BASE_URL`、`VITE_AI_API_KEY`、`VITE_AI_DEFAULT_MODEL`、`VITE_AI_TIMEOUT_MS`、`VITE_AI_MAX_RETRIES` 由后端作为兼容别名读取。`GALLERY_AI_*` 优先。密钥只在后端使用，配置 API 返回是否已配置，数据库保存密文或环境秘密引用。

已有实例通过后台选择生成适配、获取或填写模型并「保存并生效」，也可分别保存和激活草稿；配置快照保持原任务的连接和凭据。能力测试为可选的真实供应商诊断，保存配置本身只处理本地校验和版本切换。华为云 MaaS 参数与实际 Key 验证步骤见[开发指南](./setup-and-workflow.md#配置华为云-maas-文生图)。

首次运行 `bootstrap` 创建独立的 `secrets.json`，其中包含加密主密钥和管理员密码摘要；生成的随机密码仅在初始化命令中显示。已存在的秘密文件保留原值。用环境变量注入密码和主密钥时，由部署环境负责持续提供它们。

验证码启用时，缺少连接凭据会使新生成请求返回 `CAPTCHA_UNAVAILABLE`，其他页面和管理入口仍可访问。使用环境文件或服务管理器向 Go 进程注入上述变量；Compose 部署需将变量传入后端容器。Nginx 同机代理时，可信代理可设为 `127.0.0.1,::1`；容器或独立前端服务器填写实际代理地址，保持原有 `X-Forwarded-For` 转发。验证码控制台的域名及服务权限按[开发指南](./setup-and-workflow.md#生图按钮的人机验证)核对。

人机认证管理使用 schema 6。升级时备份数据库和主密钥，运行 `migrate` 后更新主后端，再发布包含 `vendor/aliyun-captcha/ct4.js` 的完整前端目录。主服务直接访问供应商校验端点，国内生图节点无需更新。后台保存的配置加密存于主库，优先于 env；环境变量用于初始配置及显式恢复。正式启用阿里方案前，在后台使用「体验验证」完成一次实际挑战，确认历史结果为通过。

## 前后端分别启动

安装 Go `1.27.3`（或由 `go.mod` 自动选择工具链）、Node.js `>=22.12` 和 npm。以下两个终端都从仓库根目录开始，命令可在 PowerShell 或 Bash 中执行。

终端一启动后端：

```bash
cd backend
go mod download
# 新数据目录仅首次执行，保存输出的管理员密码。
go run ./cmd/bootstrap
go run ./cmd/migrate
go run ./cmd/server
```

后续启动已有数据集时执行 `migrate` 与 `server`，沿用现有 `data/secrets.json`。默认监听 `127.0.0.1:8080`，数据保存在 `backend/data/`，后端读取根目录 `.env`。本机 HTTP 联调时保持 `GALLERY_COOKIE_SECURE` 未设置或为 `false`；来源白名单若有设置，应包含实际前端地址，例如 `http://127.0.0.1:5173`。

终端二启动前端：

```bash
cd frontend
npm ci
npm run dev -- --port 5173 --strictPort
```

浏览器打开 `http://127.0.0.1:5173`，后台为 `/admin`，大屏为 `/screen`。Vite 把 `/api` 和 `/ws` 转发到后端 `127.0.0.1:8080`；两个进程可分别按 Ctrl+C 停止。

后端使用其他端口或运行在另一台开发机时，在启动 Vite 的终端设置 `GALLERY_DEV_API_TARGET`。后端端口可通过 `go run ./cmd/server -addr 127.0.0.1:8081` 指定；下面两组命令均在 `frontend/` 目录执行。

Bash：

```bash
GALLERY_DEV_API_TARGET=http://127.0.0.1:8081 npm run dev -- --port 5173 --strictPort
```

PowerShell：

```powershell
$env:GALLERY_DEV_API_TARGET = 'http://127.0.0.1:8081'
npm run dev -- --port 5173 --strictPort
```

该变量只用于 Vite 开发代理。生产环境采用下面的静态站点与反向代理配置。

## 前后端独立部署

### 1. 部署结构与准备

推荐拓扑：

```text
浏览器 → https://gallery.example.com（前端服务器 / Nginx）
            ├─ /、/admin、/screen、/assets/* → 前端 dist 文件
            ├─ /api/* → Go 后端
            └─ /ws    → Go WebSocket

Go 后端 → 本机 SQLite、secrets.json、私有 media 目录
```

前端与后端是独立产物、独立进程；同机时代理目标是 `127.0.0.1:8080`，分机时改为后端服务器的内网地址。浏览器始终访问前端域名，因此会话 Cookie、CSRF、图片和 WebSocket 保持同源。

| 位置 | 所需环境与产物 |
| --- | --- |
| 前端构建机 | Node.js `>=22.12`、npm、`frontend/` 源码与锁文件 |
| 前端服务器 | Nginx 或支持静态站点和 WebSocket 代理的网关、完整 `dist/`、域名和 HTTPS 证书 |
| 后端构建机 | Go `1.27.3` 工具链、`backend/` 源码及模块文件 |
| 后端服务器 | 对应系统/架构的二进制、可写本地磁盘、系统 CA 证书包；运行时无需 Node.js 或 Go 编译器 |

以下生产示例使用 Linux、systemd、Nginx，以及示例域名 `gallery.example.com`。将域名、证书路径和代理地址替换为实际值。前端托管平台若只支持上传静态文件，还需要能转发 `/api` 和 `/ws` 的入口网关。

### 2. 后端单独构建与部署

在构建机的仓库根目录执行，生成 Linux/amd64 的三个程序：

```bash
cd backend
mkdir -p bin/linux-amd64
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o bin/linux-amd64/server ./cmd/server
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o bin/linux-amd64/bootstrap ./cmd/bootstrap
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o bin/linux-amd64/migrate ./cmd/migrate
go version -m bin/linux-amd64/server
```

ARM64 服务器将三个命令中的 `GOARCH` 改为 `arm64`，并使用对应的输出目录。以上交叉编译命令采用 Bash 语法；Windows 构建机可在 Git Bash 中执行。SQL 迁移和关键词种子已嵌入程序，部署时上传这三个程序即可。

在后端服务器创建专用账号与目录（账号已存在时沿用）：

```bash
sudo useradd --system --user-group --home-dir /var/lib/ai-gallery --shell /usr/sbin/nologin ai-gallery
sudo install -d -m 0755 /opt/ai-gallery/bin
sudo install -d -o ai-gallery -g ai-gallery -m 0700 /var/lib/ai-gallery /var/lib/ai-gallery/media
sudo install -d -o root -g ai-gallery -m 0750 /etc/ai-gallery
```

将构建产物上传至后端服务器的 `/opt/ai-gallery/bin/`，程序由 `root` 持有、权限设为 `0755`，运行账号只需执行权限。将运行配置保存为 `/etc/ai-gallery/runtime.env`，由 `root:ai-gallery` 持有、权限设为 `0640`：

```dotenv
GALLERY_COOKIE_SECURE=true
GALLERY_ALLOWED_ORIGINS=https://gallery.example.com
GALLERY_ACCEL_PREFIX=
```

AI 连接可在后台配置，也可在这个仅服务端可读的文件中提供 `GALLERY_AI_*`。`GALLERY_ACCEL_PREFIX` 为空时，Go 在完成权限检查后直接传输图片，适合同机和分机部署。数据库、密钥与图片目录均保存在后端服务器，前端只部署静态文件。

上传程序并保存配置文件后设置权限：

```bash
sudo chown root:root /opt/ai-gallery/bin/server /opt/ai-gallery/bin/bootstrap /opt/ai-gallery/bin/migrate
sudo chmod 0755 /opt/ai-gallery/bin/server /opt/ai-gallery/bin/bootstrap /opt/ai-gallery/bin/migrate
sudo chown root:ai-gallery /etc/ai-gallery/runtime.env
sudo chmod 0640 /etc/ai-gallery/runtime.env
```

首次初始化新数据目录：

```bash
sudo -u ai-gallery /opt/ai-gallery/bin/bootstrap -secrets /var/lib/ai-gallery/secrets.json
sudo -u ai-gallery /opt/ai-gallery/bin/migrate -db /var/lib/ai-gallery/gallery.db
```

保存 `bootstrap` 输出的随机管理员密码。`bootstrap` 本身不读取 `runtime.env`；指定初始密码时通过该命令的进程环境提供 `GALLERY_ADMIN_PASSWORD`。已有数据集沿用其 `secrets.json`，并将数据库和 media 一起恢复到上述目录。

可先以前台方式单独启动后端，验证日志和监听地址：

```bash
sudo -u ai-gallery /opt/ai-gallery/bin/server \
  -addr 127.0.0.1:8080 \
  -db /var/lib/ai-gallery/gallery.db \
  -media /var/lib/ai-gallery/media \
  -secrets /var/lib/ai-gallery/secrets.json \
  -env /etc/ai-gallery/runtime.env
```

如果前后端分机，把 `-addr` 改为后端实际内网地址，例如 `10.0.0.20:8080`，并允许前端服务器访问该端口。HTTP 上游用于受控内网或 VPN；经公网连接后端时，在后端配置 HTTPS 入口，并在前端 Nginx 启用上游证书校验。

### 3. 后端常驻运行（systemd）

完成前台检查后先按 Ctrl+C 停止该进程。创建 `/etc/systemd/system/ai-gallery.service`：

```ini
[Unit]
Description=Muse and Algorithm API
Wants=network-online.target
After=network-online.target

[Service]
Type=simple
User=ai-gallery
Group=ai-gallery
WorkingDirectory=/var/lib/ai-gallery
ExecStart=/opt/ai-gallery/bin/server -addr 127.0.0.1:8080 -db /var/lib/ai-gallery/gallery.db -media /var/lib/ai-gallery/media -secrets /var/lib/ai-gallery/secrets.json -env /etc/ai-gallery/runtime.env
Restart=on-failure
RestartSec=3
TimeoutStopSec=30
UMask=0077
NoNewPrivileges=true

[Install]
WantedBy=multi-user.target
```

分机部署同步修改 `ExecStart` 中的监听地址。启用服务：

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now ai-gallery
sudo systemctl status ai-gallery --no-pager
sudo journalctl -u ai-gallery -n 100 --no-pager
```

该服务读取 `-env` 指定的文件，SQLite 迁移使用前一节的独立命令执行。后续可分别使用 `systemctl stop ai-gallery`、`systemctl start ai-gallery`、`systemctl restart ai-gallery` 管理后端。

### 4. 前端单独构建与部署

在前端构建机的仓库根目录执行：

```bash
cd frontend
npm ci
npm run build
```

将 `frontend/dist/` **内部全部文件**上传到前端服务器 `/srv/ai-gallery/frontend/`，保证 `index.html` 位于该目录根部，`assets/` 与其同级，Nginx 运行账号可读取。构建机与后端服务器可以完全独立；前端服务器只运行 Nginx，生产环境由 Nginx 托管构建产物。

在 Nginx 的 `http` 配置范围内（例如 `conf.d/ai-gallery.conf`）加入以下两个 `server`，证书路径使用已签发证书的实际位置：

```nginx
server {
    listen 80;
    server_name gallery.example.com;
    return 301 https://gallery.example.com$request_uri;
}

server {
    listen 443 ssl;
    server_name gallery.example.com;
    ssl_certificate /etc/letsencrypt/live/gallery.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/gallery.example.com/privkey.pem;

    root /srv/ai-gallery/frontend;
    index index.html;
    client_max_body_size 25m;
    add_header X-Content-Type-Options nosniff always;
    add_header Referrer-Policy same-origin always;

    location /api/ {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $http_host;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_read_timeout 350s;
    }

    location = /ws {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_set_header Host $http_host;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_read_timeout 90s;
        proxy_send_timeout 90s;
    }

    location /assets/ {
        try_files $uri =404;
        add_header Cache-Control "public, max-age=31536000, immutable";
    }

    location / {
        try_files $uri $uri/ /index.html;
        add_header Cache-Control "no-cache, must-revalidate";
    }
}
```

分机部署将**两处** `proxy_pass` 都改为后端内网地址，例如 `http://10.0.0.20:8080`。`proxy_pass` 采用无尾部 `/` 的写法，以保留完整的 `/api/...` 和 `/ws` 路径。静态站点的 SPA 回退支持直接刷新 `/admin`、`/screen` 与历史活动链接。`GALLERY_DEV_API_TARGET` 仅作用于本地开发服务器，生产环境由 Nginx 负责代理转发。

```bash
sudo nginx -t
sudo systemctl reload nginx
```

如果需要由 Nginx 加速私有图片传输，需额外配置 `internal` 媒体路径、同一媒体卷和相应读取权限，再设置 `GALLERY_ACCEL_PREFIX`；具体配置可参考 Compose 方案。分机且未共享媒体目录时保持本指南的 Go 传图方式。

### 5. 独立域名、验收与排错

当前前端 HTTP 使用相对 `/api`、`credentials: 'same-origin'`，WebSocket 根据页面域名连接 `/ws`，Cookie 使用 `SameSite=Strict`。因此，前后端分机时采用上述入口代理。`GALLERY_ALLOWED_ORIGINS` 用于写请求和 WebSocket 的精确来源校验，当前后端没有完整的 CORS 中间件。浏览器直接访问另一个 API 域名属于后续接口基址、CORS、Cookie 和媒体访问的配套改造范围。

按顺序检查：

1. 后端服务器执行 `curl -fsS http://127.0.0.1:8080/api/health/ready`，预期 `{"status":"ok"}`；分机监听时替换为绑定的内网地址。
2. 前端服务器请求同一个后端健康地址，确认代理服务器可达后端。
3. 执行 `curl -fsS https://gallery.example.com/api/health/ready`，确认 HTTPS 入口代理成功。
4. 浏览器访问 `/`、`/admin`、`/screen`，并直接刷新这些路径；首次空场属于正常状态。
5. 登录后台后检查「实时日志」，配置活动和素材，再验证提交、图片、海报以及大屏 WebSocket 的 `101` 升级与实时揭幕。

| 现象 | 核对项目 |
| --- | --- |
| `/api` 返回 `502` | 后端进程、监听地址、防火墙，以及两处代理目标 |
| `/api` 返回前端 HTML | API 代理必须优先于静态站点回退；检查网关路由与路径保留 |
| 登录后仍提示未登录 | HTTPS 与 `GALLERY_COOKIE_SECURE=true` 匹配，浏览器通过前端同源入口访问 |
| 写请求或大屏出现 `ORIGIN_FORBIDDEN` | `GALLERY_ALLOWED_ORIGINS` 包含实际的协议、域名、端口，值不带路径或尾部 `/` |
| 大屏无法实时连接 | `/ws` 的代理目标、Upgrade/Connection 头、代理超时，以及来源白名单 |
| 图片返回空内容或访问失败 | 独立部署的 `GALLERY_ACCEL_PREFIX` 为空，后端运行用户有媒体目录权限，作品仍为可公开状态 |
| 服务启动失败或未就绪 | 数据库迁移、秘密文件路径、目录权限，以及 systemd 和后台日志 |

### 6. 两端分别更新

前端更新：构建新的 `dist/`，先上传新版本 `assets/`，再切换 `index.html`，保留旧哈希资源供已打开的页面继续加载。旧版本文件需要清理时移入归档目录。前端更新通常无需重启 Go。

后端更新：先停止 `ai-gallery` 服务，按下文备份数据库、秘密文件和媒体；将旧二进制移入版本归档，再安装新版本的 `server`、`migrate`、`bootstrap`，以运行用户执行 `migrate` 后启动服务。现有数据集沿用原秘密文件。重启后检查健康接口、后台登录和大屏同步，确认 `go version -m` 显示期望的安全版本。

本节独立部署的数据目录为 `/var/lib/ai-gallery`，使用备份脚本时将下文示例的 `--data backend/data` 替换为该绝对路径。执行备份的运维环境需准备 Python 3 和仓库中的 `scripts/backup.py`，并具备读取数据目录的权限。

两端发布使用同一份 OpenAPI 契约；涉及不兼容接口变更时协调发布窗口。回退后端版本需核对数据库结构兼容性，必要时恢复与该版本对应的完整备份。

## Docker Compose

构建定义位于 `backend/Dockerfile`、`frontend/Dockerfile`，运行配置位于 `deploy/compose.yaml`。需要 Docker Engine 与支持可选 `env_file` 的 Docker Compose 2.24 或更新版本。

在仓库根目录执行：

```bash
docker compose -f deploy/compose.yaml --profile setup run --build bootstrap
docker compose -f deploy/compose.yaml up -d --build
docker compose -f deploy/compose.yaml ps
```

保存初始化命令给出的管理员密码。`migrate` 服务完成版本化迁移后，后端才开始启动；后端就绪后 Nginx 启动。默认入口为 `http://127.0.0.1:8088`，用于本机检查或接入已有 TLS 反向代理。

`gallery-data` 保存 SQLite 和秘密文件；`gallery-media` 保存私有图片与归档。Nginx 仅挂载只读图片卷，后端端口位于 Compose 内部网络。媒体工作进程与后端使用相同数字 UID，以便读取受限文件。发布到校园网络时，配置正式 HTTPS 域名及精确的 `GALLERY_ALLOWED_ORIGINS`，将 `GALLERY_COOKIE_SECURE` 设为 `true`。反向代理应保留公开 Host，WebSocket 空闲时限至少 90 秒。

常用操作：

```bash
docker compose -f deploy/compose.yaml logs --tail 100 backend
docker compose -f deploy/compose.yaml stop
docker compose -f deploy/compose.yaml start
```

`/api/*` 保持 API 错误语义；SPA 路由回退仅作用于前端路径。图片通过 Go 校验活动与作品状态后交给 Nginx `internal` 路径，后台预览遵循 `no-store`，公开图片重新验证可见性。

## 正式双节点部署

主服务使用正式 `backend/` 新版本，国内执行器独立构建 `distributed-trial/domestic-node/cmd/server`。前端发布正式 `frontend/dist/` 到站点静态资源目录，保留现有 `/api`、`/ws` 代理；`distributed-trial/web` 继续用作验证台。模式、状态与对象授权见[双节点媒体与海报](./dual-node-media.md)。

### 国内执行器

在国内机器独立构建：

```bash
cd distributed-trial/domestic-node
go mod download
go build -o data/domestic-node ./cmd/server
```

服务管理器设置独立工作目录、受限环境文件和持久化目录，启动该二进制。按模块 `.env.example` 配置 `TRIAL_ADDR=127.0.0.1:8092`、`TRIAL_DATA_DIR`、`TRIAL_NODE_TOKEN`、稳定的 32 字节 Base64 `TRIAL_MASTER_KEY`、`TRIAL_STORAGE_MODE=cos`、`COS_*` 及可读中文字体 `TRIAL_POSTER_FONT`。环境文件权限只允许服务账户读取；主密钥、数据库和暂存/恢复目录一起备份。真实桶保持私有，节点与桶同地域，SDK 使用实际验证的桶地址与地域。

正式 `/internal/v1` 使用主服务传来的生成与审核快照，后台继续管理模型和 Key；节点环境中的 `TRIAL_GENERATION_MODE`、华为云和审核默认参数用于兼容验证路由。配置节点令牌不改变已有管理账户，也不替换主库模型配置。

### 主机连接与原卷切换

当前连接采用 `salon-node-link.service` 维持受限 SSH 加密通道：主机 `127.0.0.1:18092` 转发到国内 `127.0.0.1:8092`。隧道只传 HTTP，专用账户和新密钥仅允许这一目标。服务配置使用 `ExitOnForwardFailure`、保活及自动重启，节点 API 绑定 loopback；SSH 账户限制转发目标、终端和命令执行。配置使用专用服务凭据，用户个人 PEM 保持原用途。

服务模板见 [`salon-node-link.service`](../../deploy/salon-node-link.service)，SSH 目标环境示例见 [`link.env.example`](../../deploy/link.env.example)。部署时将目标配置保存为 `/etc/salon-node/link.env`，在专用账户目录生成隧道密钥并固定已核验的国内服务器主机公钥；国内 SSH 配置仅允许该账户转发到 `127.0.0.1:8092`，关闭命令执行、终端分配与其他端口转发。

主后端设置 `GALLERY_NODE_URL=http://127.0.0.1:18092` 与匹配的 `GALLERY_NODE_TOKEN`。也可使用受 TLS 保护的节点地址 `https://domestic.example.com`。节点连接可达后，由管理员媒体诊断和显式能力测试验证实际链路。

`deploy/compose.node.yaml` 单独管理主 backend，使用 host network，服务仅监听 `127.0.0.1:8080`，以外部卷继续挂载原数据库、秘密及媒体。为部署环境设置 `GALLERY_NODE_MAIN_IMAGE`；`GALLERY_DATA_VOLUME` 与 `GALLERY_MEDIA_VOLUME` 指向当前实际卷名。先备份与迁移，再更新这一主服务，保留原账户和活动数据。

```bash
docker compose --env-file .env -f deploy/compose.node.yaml config --quiet
docker compose --env-file .env -f deploy/compose.node.yaml up -d
docker compose --env-file .env -f deploy/compose.node.yaml ps
docker compose --env-file .env -f deploy/compose.node.yaml logs --tail 100 backend
```

发布顺序为国内程序/字体/存储、加密通道、主服务停服备份与 schema 迁移、媒体迁移、正式主服务及前端。既有 schema 3 数据先由新 `migrate` 升级为 4；沿用原秘密文件，初始化命令仅用于新实例。发布后请依次核对健康接口、管理员登录、媒体诊断、大屏 WebSocket 与公开图片读取。

### 旧媒体迁移与双节点备份

停止主服务后，使用与目标运行程序一致的环境和数据路径：

```bash
cd backend
go run ./cmd/migrate -db /data/gallery.db
go run ./cmd/migrate-media -db /data/gallery.db -media /data/media -secrets /data/secrets.json -env /etc/salon/main.env
```

`migrate-media` 默认 `-archive-local=true`。它上传旧作品与图库、记录检查点、事务切换引用，再将旧文件移到媒体目录的 `.deletedfiles/migrated...`；中断可重复执行。现有外部 CDN 二维码保留 `qrUrl`，迁移跳过该URL。国内海报按需读取 CDN 二维码瞬态合成，外部二维码本身继续由原 CDN 提供；可选 `qrAssetId` 保持上传素材方式。核对迁移报告、原图与历史访问后再恢复业务，没有历史图片的库仍需 schema 迁移和完整状态检查。

remote 模式的导出与活动归档包含完整 `mediaIndex` 与二维码快照，桶内对象 key 保持稳定。备份时除了主机 `backup.py` 备份主库和秘密文件外，还需一并备份国内执行器数据目录、主密钥与私有桶对象。恢复到独立目录或实例后，逐项检查主库引用、国内素材/任务、对象摘要、原图/海报授权、撤展和历史访问。

## 活动开场检查

后台「实时日志」展示当前 Go 进程保留的最近 1000 条核心服务记录，可按级别、服务与消息筛选，并分别控制自动刷新和自动滚动。ERROR 展开显示脱敏后的节点和供应商详细错误。可选文件保存开关由 schema 5 的设置表持久化，部署前执行迁移。Compose 主服务日志固定在 `/data/logs/service-1.log` 至 `service-5.log`，每份 20 MiB，合计约 100 MiB 后停止写盘并提示；管理员归档这些文件后可重新启用。关闭保存保留历史文件。服务重启重新建立内存缓冲，标准输出与数据库审核、管理留档独立保留。

1. 登录后台，创建活动，设置说明与招新二维码，添加画风和模板。
2. 配置绘图来源与活动 API 生图配额，准备额度回退所用的已检查图库。素材上传前完成内容检查，示例位于 `fixtures/fallback/`；默认活动配额为无限制。
3. 配置三个独立审核开关，填写 AI 连接后「保存并生效」；需要诊断时显式运行可选草稿能力测试。
4. 开放活动，实际提交一次作品，核对海报、馆藏和大屏揭幕。
5. 确认撤展后图片访问失效，重新连接大屏能恢复当前馆藏；准备已检查的离线固定内容。

应急模式会为新任务切换图片池并开启关键词前审，进行中的任务继续使用原快照。退出应急模式恢复启用前的配置。已结束活动保留只读访问；关闭公开可见性后，公开列表和媒体均不可访问。

## 备份与恢复

停服后使用 `scripts/backup.py` 创建一致的数据集。SQLite 使用标准备份 API 读取已提交的 WAL 内容，图片和秘密文件随快照复制，清单记录每个文件的 SHA-256。脚本只向新目录写入，原始数据保留。

本地二进制部署示例：

```bash
python scripts/backup.py create --data backend/data --out backups/salon-backup --service-stopped
python scripts/backup.py verify backups/salon-backup
python scripts/backup.py restore backups/salon-backup --out backups/salon-restored
```

恢复后将 `-db`、`-media`、`-secrets` 指向恢复目录中的 `gallery.db`、`media` 和 `secrets.json`，启动独立实例检查活动、作品与图片。由环境提供的主密钥需要在恢复环境中继续提供；快照目录包含秘密材料，应设置受限文件权限。

Compose 部署先停服，再将后端 `/data` 完整复制到受控目录：

```bash
docker compose -f deploy/compose.yaml stop
docker compose -f deploy/compose.yaml cp backend:/data backups/container-data
python scripts/backup.py create --data backups/container-data --out backups/container-snapshot --service-stopped
docker compose -f deploy/compose.yaml start
```

在新的数据卷或独立目录验证恢复后，再决定切换。历史数据清理通过归档移动和索引维护完成，保留仍开放活动的图片访问。

## Go 证书信任安全基线

工程与后端 Docker 构建镜像固定 Go `1.27.3`，包含 [GO-2026-6809 / CVE-2026-111943](https://pkg.go.dev/vuln/GO-2026-6809) 的 `crypto/x509` 修复。官方修复版本为 `1.27.3` 和 `1.26.10`，通过拒绝一组失去信任的中间证书链加强验证；版本日期与修复说明见 [Go 发布记录](https://go.dev/doc/devel/release)。项目的供应商 HTTPS 请求和图片下载采用 Go 默认 TLS 校验，需以修复后的工具链重新构建运行程序。

本地 CLI 每次启动都会重新构建后端。已运行实例可通过 `node salon.mjs restart` 重启更新，独立二进制部署需重新编译并重启对应服务。修改 `go.mod` 或升级工具链后需重新编译并重启进程，可通过 `go version -m <后端程序路径>` 核对当前运行二进制的编译版本。

容器部署重新拉取构建基础镜像并构建，再更新服务：

```bash
docker compose -f deploy/compose.yaml build --pull --no-cache backend migrate bootstrap
docker compose -f deploy/compose.yaml up -d
```

目标服务器与运行镜像的 CA 信任库按其操作系统安全更新机制维护，保持证书验证开启。当前工作区没有修改全局系统信任库。

## 上线前核验清单

部署完成后建议逐项检查：HTTPS 证书与入口代理、管理员密码与加密主密钥备份、人机验证真实挑战、移动端海报保存与扫码、活动并发容量以及跨节点备份恢复。
