# 安全策略

## 安全设计原则

「缪斯与算法」在架构设计上坚持以下安全边界：

- **凭据服务端隔离**：AI 供应商 API Key、人机验证私钥、管理员密码摘要与 AES-GCM 主密钥仅存储在服务端（`.env` / `secrets.json` / 加密数据库字段），前端不持有任何敏感凭据。
- **同源会话与写保护**：管理员与参与者 Cookie 默认 `HttpOnly` 与 `SameSite=Strict`（HTTPS 下启用 `GALLERY_COOKIE_SECURE=true`），写操作与 WebSocket 握手强制校验 `Origin`（`GALLERY_ALLOWED_ORIGINS`）及 CSRF 令牌。
- **私有媒体与授权访问**：未通过审核、已撤展或所属活动关闭公开访问的作品，其图片接口与存储短链签发立即被服务端拒绝。
- **日志与错误脱敏**：服务运行日志及返回给前台的诊断信息均经过固定属性白名单和密钥脱敏处理，不泄露原始密钥、签名参数或完整验证票据。
- **TLS 证书信任基线**：Go 工具链固定 `1.27.3` 及以上版本，对外 HTTPS 请求与媒体下载启用标准证书校验。

## 生产部署核对清单

公开部署或上线活动前，请逐项核对：

1. 使用 `bootstrap` 生成独立的 `secrets.json` 与强管理员密码（至少 12 位），妥善限制文件权限（如 `0600`）。
2. 为 HTTPS 入口配置 `GALLERY_COOKIE_SECURE=true`，并将 `GALLERY_ALLOWED_ORIGINS` 精确设置为实际完整 Origin（不带尾部 `/`）。
3. 启用反向代理时，仅将直接连接的代理 IP/CIDR 配置进 `GALLERY_TRUSTED_PROXIES`。
4. 开启 remote 双节点模式时，`GALLERY_NODE_TOKEN` 保持至少 24 个随机字符，并通过 HTTPS 或受限 SSH 隧道传输。
5. 保持 `.env`、`secrets.json`、`gallery.db` 及备份快照仅留在本地或受控服务器中，避免提交到代码仓库。

## 报告安全漏洞

如发现潜在安全漏洞、认证绕过或敏感信息泄露风险，请勿直接在公开 Issue 中披露利用细节。建议通过仓库维护者公布的私有联系方式或 GitHub Security Advisories 私下提交报告，并附上复现步骤与影响范围说明，以便及时修复与发布通告。
