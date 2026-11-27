# 常见问题 FAQ

## 启动与登录

### Q1：启动后忘记管理员密码怎么办？
随机管理员密码仅在首次执行 `bootstrap`（或首次运行 `node salon.mjs`）时打印在终端。如果忘记密码，可采取以下方式之一：
- **本地重新初始化（仅限尚未有正式数据的测试环境）**：停止服务后备份并清空测试数据目录，重新运行 `node salon.mjs`。
- **使用已知密码初始化**：设置环境变量 `GALLERY_ADMIN_PASSWORD`（至少 12 位）后在空白数据目录执行 `bootstrap`。

### Q2：登录后台或提交创作时提示 `ORIGIN_FORBIDDEN`？
后端会对所有写请求和 WebSocket 握手校验请求头的 `Origin`：
- 请检查环境变量 `GALLERY_ALLOWED_ORIGINS` 是否包含了你当前浏览器地址栏中的**完整协议 + 域名 + 端口**（多个地址用英文逗号分隔，**不要带尾部 `/`**，例如 `http://127.0.0.1:5173,https://gallery.example.com`）。
- 确保前后端通过同一入口（Vite 开发代理或生产 Nginx）访问，不要跨端口直接向后端发起写请求。

### Q3：HTTPS 部署下登录后台后刷新又跳回登录页？
请确认：
1. 环境变量已设置 `GALLERY_COOKIE_SECURE=true`（仅在 HTTPS 入口启用；本机 HTTP 联调务必保持 `false`）。
2. Nginx 反向代理正确透传了 `Host` 和 `X-Forwarded-Proto $scheme`。

---

## 生成、配额与模型

### Q4：为什么新提交的作品变成了「灵感盲盒」？
出现以下任一情况时，任务会使用本地图库（`FALLBACK`）：
1. 后台「绘图服务」当前设为「本地图库」。
2. 管理员开启了「应急模式」。
3. 当前活动的 **API 生图配额已耗尽** 或 **被处理中的任务预占占满**（参与者页面会显示对应回退提示）。可在后台「活动」面板查看剩余与预占，点击「重置生图配额」或调大额度即可恢复。

### Q5：点击「获取模型列表」或 AI 生图报错怎么排查？
1. 进入后台「实时日志」，筛选 ERROR 级别并展开查看脱敏后的上游状态码、错误码与原始错误摘要。
2. 若在「绘图服务」填写了新的 API 根地址但未填写新密钥，请重新输入新地址对应的 API Key（服务端密钥按原根地址隔离）。
3. 如使用华为云 MaaS（`qwen-image`），确认：
   - 接口适配已选为「华为云 MaaS」；
   - 单次超时足够长（建议 `60000` ms）；
   - 组合后的最终提示词（画风模板 + 用户描述）不超过 800 个 Unicode 字符。

---

## 人机验证、海报与大屏

### Q6：开启人机验证后前端无法弹出验证或提示 `CAPTCHA_UNAVAILABLE`？
- 检查后台「人机认证 → 认证设置」是否已保存对应供应商的完整凭据（腾讯需同时配置 `AppId`、`AppSecretKey`、`SecretId`、`SecretKey`；阿里 PNVS 需配置 `AppId`、`AppKey`）。
- 检查云控制台中的域名白名单是否放行了当前访问域名。
- 使用代理时确认服务端设置了 `GALLERY_TRUSTED_PROXIES`（例如本机 Nginx 设为 `127.0.0.1,::1`）。

### Q7：双节点模式下生成海报失败，提示 `POSTER_FONT_UNAVAILABLE`？
国内节点渲染中文海报需要指定可读的简体中文 TTF/OTF 字体：
- 本地测试可在根目录运行 `node distributed-trial/scripts/install-poster-font.mjs` 自动下载并校验思源黑体。
- 生产服务器需在 `domestic-node` 环境中将 `TRIAL_POSTER_FONT` 指向有效的字体文件绝对路径。

### Q8：大屏 `/screen` 无法自动更新或直接显示离线内容？
1. 检查 Nginx `/ws` 路由是否正确配置了 `proxy_http_version 1.1`、`Upgrade` 与 `Connection "upgrade"`，且 `proxy_read_timeout` 至少设为 `90s`。
2. 确认 `GALLERY_ALLOWED_ORIGINS` 允许当前大屏访问域名。
3. 确认活动处于 `OPEN` 且开启了公开可见性。
