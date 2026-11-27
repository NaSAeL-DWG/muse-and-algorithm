# 腾讯云轻量存储产品特性说明

本文整理腾讯云轻量对象存储（LHCOS）的产品特性、边界限制与适配做法。独立验证台的实测命令与步骤见[双节点验证台指南](./dual-node-testbench.md#7-验证命令与交付边界)。

系统选用**轻量对象存储（Lighthouse 版，LHCOS）**承载国内执行节点生成的图片，海外主节点仅保存任务元数据和对象标识，浏览器通过短期签名直连读取对象存储，不经过额外 CDN。

## 关键结论

- LHCOS 支持对象级 COS SDK 操作、私有读写权限与预签名访问，适合作为国内生成节点的图片落点。
- LHCOS 仅支持对象级读写，不提供桶级 CORS 配置接口（即使放宽 CAM 权限也无法调用）。因此系统采用普通 `<img>` 展示、预签名链接直接下载，并由国内节点负责海报合成。
- 默认域名下的普通 `<img>` 元素可在浏览器正常加载展示；跨域 `fetch`、带 `crossOrigin` 的图片以及前端 Canvas 导出会受到 CORS 限制，上线前需在目标手机浏览器中验证下载体验。
- 如后续需要浏览器端跨域读取图片或使用自定义源站域名，可切换至标准 COS。

## 两种同名产品区分

| 项目 | 选用方案：Lighthouse 版 LHCOS | 另一产品：LightCOS |
| --- | --- | --- |
| 文档入口 | `product/1207` 下的轻量对象存储 | `product/1722` |
| 地域 | 桶归属指定地域 | 无固定地域 |
| 默认域名 | `<Bucket-Appid>.cos.<Region>.myqcloud.com` | `<Bucket-Appid>.light-cos.com` 体验域名 |
| 自定义源站域名 | 不支持 | 提供自定义域名并自带分发加速 |
| SDK 边界 | 支持 COS SDK 基本对象操作，桶级操作在控制台完成 | 需按其独立接口与权限文档核对 |

LHCOS 的域名、地域及 SDK 兼容范围参见[与对象存储 COS 对比](https://cloud.tencent.com/document/product/1207/108904)。LightCOS 主打无地域与自带分发加速，其体验域名限速 10 QPS 且不支持浏览器在线预览，与本项目的直接展示需求不同，参见[LightCOS 常见问题](https://cloud.tencent.com/document/product/1722/112503)。

## 国内地域及内网路径

LHCOS 国内支持北京 `ap-beijing`、上海 `ap-shanghai`、广州 `ap-guangzhou`、南京 `ap-nanjing`、成都 `ap-chengdu` 地域，国内执行服务器与桶应选在同一地域。[LHCOS 产品概述](https://cloud.tencent.com/document/product/1207/80957)

轻量应用服务器访问同地域桶默认走内网，跨地域走公网。[轻量应用服务器常见问题](https://cloud.tencent.com/document/product/1207/44569/) 部署前建议在国内节点执行以下命令验证 DNS 是否解析到内网链路：

```bash
nslookup <Bucket-Appid>.cos.<Region>.myqcloud.com
```

随后通过 Go SDK 完成一张测试图的 PUT、HEAD、GET 链路检查，确认解析地址、对象大小与摘要一致。上述内网链路仅覆盖轻量服务器与同地域对象存储，国内节点调用华为云 MaaS 属于跨云公网请求，建议单独评估请求耗时与重试策略。

## 私有桶、Go SDK 与对象响应

LHCOS 桶默认私有读写。[LHCOS 存储桶操作](https://cloud.tencent.com/document/product/1207/88116) 上传时 `StorageClass` 应设为 `DEFAULT` 或留空（勿填标准 COS 的 `STANDARD`）。[与对象存储 COS 对比](https://cloud.tencent.com/document/product/1207/108904)

COS Go SDK 通过 `Object.GetPresignedURL` 生成带有效期的 GET/PUT 签名链接，项目中根据业务需要签发 5–15 分钟短期 GET 链接。[Go SDK 预签名 URL](https://cloud.tencent.com/document/product/436/35059) 控制台分享链接默认 2 小时有效，属于控制台交互行为，不影响 SDK 签发时效。[LHCOS 产品概述](https://cloud.tencent.com/document/product/1207/80957)

上传对象时按实际格式写入 `ContentType`（`image/png`、`image/jpeg` 或 `image/webp`）、`ContentDisposition`、`ContentLength` 与 `CacheControl`。[腾讯官方 Go SDK 对象操作源码](https://github.com/tencentyun/cos-go-sdk-v5/blob/master/object.go) 浏览器仅获发 GET 签名，不接触 PUT 凭据；对象校验通过后，由国内节点将地域、对象键、尺寸、MIME 与摘要交由主节点保存。

## 默认域名的浏览器行为

对于 2024-01-01 后新建的 LHCOS 桶，使用默认域名从公网访问时响应会强制附加下载头（同地域内网访问不受影响）：

```http
x-cos-force-download: true
Content-Disposition: attachment
```

参考[LHCOS 存储桶域名使用安全管理通知](https://cloud.tencent.com/document/product/1207/101824)。预签名链接仅解决访问鉴权，默认域名仍会附带上述响应头。实测中，普通 `<img>` 子资源可正常显示，而带 `crossOrigin` 的图片或浏览器 `fetch` 会因缺少 CORS 响应头失败；因此项目使用普通 `<img>` 展示，原图与海报通过链接导航直接下载。

## CORS 与海报导出

LHCOS 与标准 COS 属于独立产品线，LHCOS 控制台和 API 均不提供 CORS、生命周期及版本控制等桶级配置，调用 `PutBucketCORS` 会被鉴权接口拒绝；`product/1722` 下的跨域配置文档仅适用于 LightCOS。[兼容范围](https://cloud.tencent.com/document/product/1207/108904) · [桶操作入口](https://cloud.tencent.com/document/product/1207/88116)

由于浏览器端跨域图片绘入 Canvas 需要服务端返回 CORS 头（参考 [MDN 跨域图片与 Canvas](https://developer.mozilla.org/en-US/docs/Web/HTML/How_to/CORS_enabled_image)），系统在双节点模式下改由国内节点在服务端直接合成 PNG 海报并上传为私有对象，浏览器只轮询状态并通过短期链接下载，前端无需读取图片原始字节。

上线前建议覆盖桌面 Chromium、iOS Safari 及微信内浏览器的图片加载、原图下载、海报生成下载、链接过期刷新及撤展失效测试。

## 计费与带宽预算

LHCOS 计费仅包含存储容量与外网下行流量两项，支持按量计费或资源包。[LHCOS 产品概述](https://cloud.tencent.com/document/product/1207/80957) · [LHCOS 产品定价](https://cloud.tencent.com/document/product/1207/88189)

部署预算可按以下公式估算：

- 存储占用 ≈ 作品数量 × 单件全部图片（原图 + 展示图 + 缩略图 + 海报）字节数
- 对象公网下行 ≈ 图片字节数 × 公网读取与下载总次数
- 峰值出带宽 ≈ 并发窗口内需加载的总字节数 × 8 ÷ 窗口秒数
- 服务器出向流量主要为调用 AI 接口与运维管理流量，图片传输直接走对象存储下行

## 备选方案：标准 COS 自定义源站

若后续需要前端 Canvas 跨域操作或自定义图片域名，可改用标准 COS 并开启自定义源站域名，将 CNAME 指向源站域名并配置 HTTPS 证书及桶级 CORS 规则，详见[开启自定义源站域名](https://cloud.tencent.com/document/product/436/36638)。切换标准 COS 时需同步调整计费预算（含 API 请求费用与标准存储/流量口径）。

## 已知特性与验证情况

- **已完成验证**：LHCOS 地域选择、内网 DNS 解析、Go SDK 上传与 HEAD/GET 校验、无签名 403 拦截、国内节点合成中文 PNG 海报及桌面浏览器直显直下。
- **使用边界**：LHCOS 不开放桶级 CORS 接口，系统通过国内服务端合成海报与直链导航绕开跨域限制。
- **上线前建议核实**：实际活动所用手机浏览器（iOS Safari / 微信内置浏览器）的下载交互，以及对应 AI 绘图模型的响应延迟与并发吞吐。
