import { createServer } from 'node:http';
import { readFile, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { chromium } from '../../frontend/node_modules/playwright/index.mjs';

// 输入文件包含短期授权链接，只在内存中使用；报告不保存链接或查询参数。
const [linksFile, reportFile, originText = 'http://127.0.0.1:8091'] = process.argv.slice(2);
if (!linksFile || !reportFile) throw new Error('用法：node probe-storage-browser.mjs LINKS_JSON REPORT_JSON [LOCAL_ORIGIN]');
const origin = new URL(originText);
if (origin.protocol !== 'http:' || !['127.0.0.1', 'localhost'].includes(origin.hostname) || origin.pathname !== '/' || origin.search || origin.hash) {
  throw new Error('验证页面应使用独立本机 HTTP origin');
}
const links = JSON.parse(await readFile(linksFile, 'utf8'));
const display = new URL(links.urls.display);
if (!['http:', 'https:'].includes(display.protocol)) throw new Error('对象链接协议无效');
const html = `<!doctype html><html lang="zh-CN"><meta charset="UTF-8"><title>对象存储浏览器验证</title>
<style>body{font:16px system-ui;background:#f5f3ed;color:#203d36;margin:40px;line-height:1.7}main{max-width:1000px;margin:auto}img{width:300px;min-height:120px;object-fit:contain;border:1px solid #bccac2;margin:12px}pre{white-space:pre-wrap;background:white;padding:24px;border-radius:12px}</style>
<main><h1>对象存储直连验证</h1><p>图片正文由浏览器直接向存储服务请求。本机页面服务只返回此 HTML。</p><div id="images"></div><pre id="result">正在检查普通图片展示、跨域读取与 Canvas 导出…</pre></main></html>`;
const server = createServer((request, response) => {
  if (request.url !== '/') { response.writeHead(404); response.end(); return; }
  response.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8', 'Cache-Control': 'no-store' });
  response.end(html);
});
await new Promise((resolve, reject) => {
  server.once('error', reject);
  server.listen(Number(origin.port || 80), origin.hostname, resolve);
});
let browser;
try {
  browser = await chromium.launch({ headless: true, channel: process.platform === 'win32' ? 'msedge' : undefined });
  const page = await browser.newPage({ viewport: { width: 1100, height: 900 } });
  await page.goto(origin.origin);
  const result = await page.evaluate(async ({ url, expiresAt }) => {
    const signedLinkValidAtStart = new Date(expiresAt).getTime() > Date.now();
    async function loadImage(cors) {
      const image = new Image();
      if (cors) image.crossOrigin = 'anonymous';
      image.referrerPolicy = 'no-referrer';
      image.alt = cors ? '设置跨域模式的图片' : '普通图片元素';
      document.getElementById('images').append(image);
      const loaded = await new Promise(resolve => {
        const timer = setTimeout(() => resolve(false), 20_000);
        image.onload = () => { clearTimeout(timer); resolve(true); };
        image.onerror = () => { clearTimeout(timer); resolve(false); };
        image.src = url;
      });
      return { image, loaded };
    }
    const [plain, cors] = await Promise.all([loadImage(false), loadImage(true)]);
    const report = {
      checkedAt: new Date().toISOString(), origin: location.origin,
      signedLinkValidAtStart,
      plainImageLoaded: plain.loaded, corsImageLoaded: cors.loaded,
      fetchReadable: false, canvasExported: false,
    };
    try {
      const response = await fetch(url, { mode: 'cors', credentials: 'omit', referrerPolicy: 'no-referrer', signal: AbortSignal.timeout(20_000) });
      report.fetchReadable = response.ok && (await response.blob()).size > 0;
    } catch { /* 跨域失败保持为 false，避免把含签名的浏览器异常写入报告。 */ }
    if (cors.loaded) {
      try {
        const canvas = document.createElement('canvas');
        canvas.width = cors.image.naturalWidth;
        canvas.height = cors.image.naturalHeight;
        canvas.getContext('2d').drawImage(cors.image, 0, 0);
        const blob = await new Promise(resolve => canvas.toBlob(resolve, 'image/png'));
        report.canvasExported = Boolean(blob?.size);
      } catch { /* 画布污染或编码失败独立记录。 */ }
    }
    document.getElementById('result').textContent = JSON.stringify(report, null, 2);
    return report;
  }, { url: display.href, expiresAt: links.expiresAt });
  await writeFile(reportFile, JSON.stringify(result, null, 2) + '\n', { mode: 0o600 });
  await page.screenshot({ path: path.join(path.dirname(reportFile), `${path.basename(reportFile, '.json')}.png`), fullPage: true });
  console.log(JSON.stringify(result));
} finally {
  if (browser) await browser.close();
  await new Promise(resolve => server.close(resolve));
}
