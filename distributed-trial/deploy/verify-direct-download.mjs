#!/usr/bin/env node
// 对已有公开作品验证真实浏览器直显和直接下载；授权链接仅留在内存。
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { chromium } from '../../frontend/node_modules/playwright/index.mjs';

const [baseText, directory, requestedID] = process.argv.slice(2);
if (!baseText || !directory) throw new Error('用法：node verify-direct-download.mjs MAIN_URL REPORT_DIRECTORY [ARTWORK_ID]');
const base = new URL(baseText).origin;
const output = path.resolve(directory);
await mkdir(output, { recursive: true });
const gallery = await (await fetch(`${base}/api/artworks`)).json();
const job = gallery.items?.find(item => !requestedID || item.id === requestedID);
if (!job) throw new Error('未找到可公开访问的作品，请先在测试台完成一次创作');
const links = await (await fetch(`${base}/api/artworks/${encodeURIComponent(job.id)}/links`)).json();
const objectOrigin = new URL(links.urls.original).origin;
assert.notEqual(objectOrigin, base, '图片须来自独立对象域名');
const browser = await chromium.launch({ channel: process.platform === 'win32' ? 'msedge' : undefined, headless: true });
try {
  const context = await browser.newContext({ viewport: { width: 1440, height: 1000 }, acceptDownloads: true });
  const page = await context.newPage();
  const metadataOnly = [];
  page.on('response', response => {
    const url = new URL(response.url());
    if (url.origin === base && url.pathname.startsWith('/api/')) {
      metadataOnly.push((response.headers()['content-type'] || '').includes('application/json'));
    }
  });
  await page.goto(base);
  const card = page.locator(`[data-artwork-id="${job.id}"]`);
  await card.locator('img').waitFor();
  assert.equal(await card.locator('img').getAttribute('crossorigin'), null);
  assert.equal(await card.locator('img').evaluate(img => img.complete && img.naturalWidth > 0), true);
  await card.getByTestId('generate-poster').click();
  await page.waitForFunction(id => document.querySelector(`[data-artwork-id="${id}"] [data-testid="poster-status"]`)?.dataset.status === 'READY', job.id, { timeout: 120_000 });
  const posterURL = await card.getByTestId('poster-ready-link').getAttribute('href');
  assert.equal(new URL(posterURL).origin, objectOrigin);
  const posterEvent = page.waitForEvent('download', { timeout: 60_000 });
  await card.getByTestId('poster-ready-link').click();
  const posterDownload = await posterEvent;
  await posterDownload.saveAs(path.join(output, 'poster.png'));
  const poster = await readFile(path.join(output, 'poster.png'));
  assert.equal(poster.subarray(0, 8).toString('hex'), '89504e470d0a1a0a');
  assert.equal(poster.readUInt32BE(16), 1200);
  assert.equal(poster.readUInt32BE(20), 1600);
  const originalEvent = page.waitForEvent('download', { timeout: 60_000 });
  await card.getByTestId('download-original').click();
  const originalDownload = await originalEvent;
  const originalName = `original${path.extname(originalDownload.suggestedFilename()) || '.jpg'}`;
  await originalDownload.saveAs(path.join(output, originalName));
  const original = await readFile(path.join(output, originalName));
  assert.ok(original.length > 100);
  const posterResponse = await fetch(posterURL);
  const canonicalPoster = Buffer.from(await posterResponse.arrayBuffer());
  const digest = bytes => createHash('sha256').update(bytes).digest('hex');
  assert.equal(digest(canonicalPoster), digest(poster));
  const unsigned = new URL(posterURL);
  unsigned.search = '';
  assert.equal((await fetch(unsigned)).status, 403);
  const corsBlocked = await page.evaluate(async url => {
    try { await fetch(url, { credentials: 'omit', signal: AbortSignal.timeout(20_000) }); return false; }
    catch { return true; }
  }, posterURL);
  await page.screenshot({ path: path.join(output, 'desktop.png'), fullPage: true });
  await page.setViewportSize({ width: 390, height: 844 });
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
  await page.screenshot({ path: path.join(output, 'mobile.png'), fullPage: true });
  assert.ok(metadataOnly.length > 0 && metadataOnly.every(Boolean));
  const report = {
    checkedAt: new Date().toISOString(), artworkID: job.id,
    objectOrigin, plainImageDisplayed: true, originalDownloaded: true,
    posterDownloaded: true, posterBytes: poster.length, posterSHA256: digest(poster),
    originalBytes: original.length, unsignedPosterRejected: true,
    browserCrossOriginReadBlocked: corsBlocked, mainResponsesJSONOnly: true,
    posterContentDisposition: posterResponse.headers.get('content-disposition'),
    posterHasCORSHeader: posterResponse.headers.has('access-control-allow-origin'),
    narrowLayoutPassed: true,
  };
  await writeFile(path.join(output, 'report.json'), JSON.stringify(report, null, 2) + '\n');
  console.log(JSON.stringify(report));
} catch (error) {
  // 浏览器异常可能包含带签名的请求地址，仅回报无链接的首行。
  console.error(`浏览器直连验收失败：${String(error.message).split('\n')[0].replace(/https?:\/\/\S+/g, '[授权地址已省略]')}`);
  process.exitCode = 1;
} finally { await browser.close(); }
