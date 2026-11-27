#!/usr/bin/env node
// 隔离数据和随机端口的双节点验收；仅调用模拟绘图，不读取任何真实环境文件。
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { randomBytes, createHash } from 'node:crypto';
import { createWriteStream } from 'node:fs';
import { mkdir, readdir, readFile, writeFile } from 'node:fs/promises';
import net from 'node:net';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const runDirectory = path.join(root, '.runtime', `verify-${Date.now()}`);
const suffix = process.platform === 'win32' ? '.exe' : '';
const processes = new Set();
const logs = [];
const checks = [];

function check(name) { checks.push(name); console.log(`通过：${name}`); }

async function freePort() {
  const server = net.createServer();
  await new Promise((resolve, reject) => { server.once('error', reject); server.listen(0, '127.0.0.1', resolve); });
  const { port } = server.address();
  await new Promise(resolve => server.close(resolve));
  return port;
}

async function build(node) {
  const output = path.join(runDirectory, `${node}${suffix}`);
  const process = spawn('go', ['build', '-o', output, './cmd/server'], { cwd: path.join(root, node), stdio: 'inherit', windowsHide: true });
  await new Promise((resolve, reject) => {
    process.once('error', reject);
    process.once('exit', code => code === 0 ? resolve() : reject(new Error(`${node} 构建失败：${code}`)));
  });
  return output;
}

function start(binary, env, name) {
  const log = createWriteStream(path.join(runDirectory, `${name}.log`), { flags: 'a' });
  logs.push(log);
  const child = spawn(binary, [], { env: { ...process.env, ...env }, cwd: root, stdio: ['ignore', 'pipe', 'pipe'], windowsHide: true });
  processes.add(child);
  child.stdout.pipe(log, { end: false });
  child.stderr.pipe(log, { end: false });
  child.once('exit', () => processes.delete(child));
  return child;
}

async function stop(child) {
  if (!child || child.exitCode !== null) return;
  const exited = new Promise(resolve => child.once('exit', resolve));
  child.kill('SIGTERM');
  await Promise.race([exited, new Promise(resolve => setTimeout(resolve, 3000))]);
  if (child.exitCode === null && child.signalCode === null) { child.kill('SIGKILL'); await exited; }
}

async function eventually(action, description, timeout = 30_000) {
  const deadline = Date.now() + timeout;
  let lastError;
  while (Date.now() < deadline) {
    try { const value = await action(); if (value) return value; } catch (error) { lastError = error; }
    await new Promise(resolve => setTimeout(resolve, 150));
  }
  throw new Error(`${description} 超时${lastError ? `：${lastError.message}` : ''}`);
}

async function main() {
  await mkdir(runDirectory, { recursive: true });
  const posterFont = process.env.TRIAL_POSTER_FONT || path.join(root, '.runtime', 'fonts', 'NotoSansCJKsc-Regular.otf');
  await readFile(posterFont).catch(() => { throw new Error('请先执行 node distributed-trial/scripts/install-poster-font.mjs，或通过 TRIAL_POSTER_FONT 提供中文字体'); });
  const mainBinary = await build('main-node');
  const domesticBinary = await build('domestic-node');
  const mainPort = await freePort();
  const workerPort = await freePort();
  const objectPort = await freePort();
  assert.equal(new Set([mainPort, workerPort, objectPort]).size, 3);
  const base = `http://127.0.0.1:${mainPort}`;
  const workerBase = `http://127.0.0.1:${workerPort}`;
  const objectBase = `http://127.0.0.1:${objectPort}`;
  const adminToken = randomBytes(32).toString('hex');
  const nodeToken = randomBytes(32).toString('hex');
  const masterKey = randomBytes(32).toString('base64');
  const common = { TRIAL_NODE_TOKEN: nodeToken, TRIAL_MASTER_KEY: masterKey };
  const workerEnv = {
    ...common, TRIAL_ADDR: `127.0.0.1:${workerPort}`, TRIAL_DATA_DIR: path.join(runDirectory, 'domestic-data'),
    TRIAL_GENERATION_MODE: 'mock', TRIAL_STORAGE_MODE: 'mock', TRIAL_REVIEW_ENABLED: 'false',
    TRIAL_POOL_DIR: '', HUAWEI_API_KEY: '', COS_SECRET_ID: '', COS_SECRET_KEY: '', TRIAL_REVIEW_API_KEY: '',
    TRIAL_OBJECT_ADDR: `127.0.0.1:${objectPort}`, TRIAL_OBJECT_PUBLIC_URL: objectBase,
    // 故意授权其他来源，使本轮浏览器验证与轻量桶一样无法跨域读取。
    TRIAL_CORS_ORIGIN: 'https://unrelated.invalid',
    TRIAL_POSTER_FONT: posterFont,
  };
  const mainEnv = {
    ...common, TRIAL_ADDR: `127.0.0.1:${mainPort}`, TRIAL_DATA_DIR: path.join(runDirectory, 'main-data'),
    TRIAL_ADMIN_TOKEN: adminToken, TRIAL_WORKER_URL: workerBase,
    TRIAL_WEB_DIR: path.join(root, 'web'), TRIAL_PRECHECK_ENABLED: 'false',
    TRIAL_MODERATION_API_KEY: '',
  };
  let worker = start(domesticBinary, workerEnv, 'domestic');
  await eventually(async () => (await fetch(`${workerBase}/internal/health/ready`, { headers: { Authorization: `Bearer ${nodeToken}` } })).ok, '国内节点就绪');
  let mainNode = start(mainBinary, mainEnv, 'main');
  await eventually(async () => (await fetch(`${base}/api/health/ready`)).ok, '主节点就绪');
  async function api(endpoint, { method = 'GET', body, key, auth = true, expected = 200 } = {}) {
    const headers = { 'Content-Type': 'application/json' };
    if (auth) headers.Authorization = `Bearer ${adminToken}`;
    if (key) headers['Idempotency-Key'] = key;
    const response = await fetch(`${base}${endpoint}`, { method, headers, body: body === undefined ? undefined : JSON.stringify(body), signal: AbortSignal.timeout(5000) });
    const text = await response.text();
    assert.equal(response.status, expected, `${endpoint}：${text.slice(0, 600)}`);
    assert.ok(!text.includes('data:image') && !text.includes('b64_json'), '主节点返回仅元数据');
    return text ? JSON.parse(text) : null;
  }
  await api('/api/admin/status', { auth: false, expected: 401 });
  assert.equal((await fetch(`${workerBase}/internal/health/ready`)).status, 401);
  check('管理接口和节点接口分别鉴权');
  let status = await api('/api/admin/status');
  await api('/api/admin/quota', { method: 'PUT', body: { limit: 1, expectedVersion: status.quota.version } });
  const request = { prompt: '湖边盛开的花与安静的书屋', stylePrompt: '淡彩水彩', source: 'AI' };
  const created = await api('/api/jobs', { method: 'POST', body: request, key: 'repeatable-job', expected: 202 });
  const duplicate = await api('/api/jobs', { method: 'POST', body: request, key: 'repeatable-job', expected: 202 });
  assert.equal(created.id, duplicate.id);
  await api('/api/jobs', { method: 'POST', body: { ...request, prompt: '另一幅作品' }, key: 'repeatable-job', expected: 409 });
  check('同键同请求复用任务，同键不同请求拒绝');
  const first = await eventually(async () => {
    const job = await api(`/api/jobs/${created.id}`);
    if (['ERROR', 'DENIED', 'UNKNOWN'].includes(job.status)) throw new Error(JSON.stringify(job));
    return job.status === 'PUBLISHED' ? job : false;
  }, '首幅作品发布');
  assert.equal(first.source, 'AI');
  status = await api('/api/admin/status');
  assert.equal(status.quota.remaining, 0);
  assert.equal(status.quota.reserved, 0);
  check('图片清单接纳后配额扣减一次');
  const fallback = await api('/api/jobs', { method: 'POST', body: request, key: 'fallback-job', expected: 202 });
  assert.equal(fallback.source, 'FALLBACK');
  assert.match(fallback.notice, /本场活动生图配额已耗尽且自动回退至本地图库/);
  await eventually(async () => (await api(`/api/jobs/${fallback.id}`)).status === 'PUBLISHED', '图库回退发布');
  const gallery = await api('/api/artworks', { auth: false });
  assert.equal(gallery.items.length, 2);
  assert.ok(!JSON.stringify(gallery).includes('remaining'));
  check('耗尽自动图库回退，公开接口不返回数值配额');
  const links = await api(`/api/artworks/${first.id}/links`, { auth: false });
  for (const variant of ['original', 'display', 'thumbnail']) {
    const url = new URL(links.urls[variant]);
    assert.equal(url.origin, objectBase);
    const response = await fetch(url);
    assert.equal(response.status, 200);
    assert.notEqual(response.headers.get('access-control-allow-origin'), base);
    assert.match(response.headers.get('content-type'), /^image\//);
    assert.ok((await response.arrayBuffer()).byteLength > 100);
    url.search = '';
    assert.equal((await fetch(url)).status, 403);
  }
  check('原图及派生图直达独立私有对象端口，无本站CORS授权，裸链接拒绝');
  await api(`/api/artworks/${first.id}/poster`, { method: 'POST', body: {}, auth: false, expected: 202 });
  const readyPoster = await eventually(async () => {
    const poster = await api(`/api/artworks/${first.id}/poster`, { auth: false });
    if (poster.status === 'ERROR') throw new Error(JSON.stringify(poster.error));
    return poster.status === 'READY' ? poster : false;
  }, '国内节点合成海报');
  assert.equal(new URL(readyPoster.url).origin, objectBase);
  const posterResponse = await fetch(readyPoster.url);
  assert.equal(posterResponse.status, 200);
  assert.match(posterResponse.headers.get('content-type'), /image\/png/);
  const posterBytes = Buffer.from(await posterResponse.arrayBuffer());
  assert.equal(posterBytes.subarray(0, 8).toString('hex'), '89504e470d0a1a0a');
  assert.equal(posterBytes.readUInt32BE(16), 1200);
  assert.equal(posterBytes.readUInt32BE(20), 1600);
  await writeFile(path.join(runDirectory, 'poster.png'), posterBytes);
  const repeatedPoster = await api(`/api/artworks/${first.id}/poster`, { method: 'POST', body: {}, auth: false, expected: 202 });
  assert.equal(repeatedPoster.status, 'READY');
  assert.equal((await api('/api/admin/status')).quota.remaining, 0);
  assert.deepEqual((await api(`/api/jobs/${first.id}`)).manifest, first.manifest);
  check('海报1200×1600 PNG直达对象服务，重复请求复用且不改变原图清单或配额');
  await api(`/api/admin/jobs/${first.id}/withdraw`, { method: 'POST', body: { reason: '测试撤展停止签发' } });
  await api(`/api/artworks/${first.id}/links`, { auth: false, expected: 404 });
  await api(`/api/artworks/${first.id}/poster`, { auth: false, expected: 404 });
  await api(`/api/artworks/${first.id}/poster`, { method: 'POST', body: {}, auth: false, expected: 404 });
  assert.equal((await api('/api/artworks', { auth: false })).items.length, 1);
  await api(`/api/admin/jobs/${first.id}/restore`, { method: 'POST', body: {} });
  await api('/api/admin/visibility', { method: 'PUT', body: { visible: false } });
  await api(`/api/artworks/${first.id}/links`, { auth: false, expected: 404 });
  await api(`/api/artworks/${first.id}/poster`, { auth: false, expected: 404 });
  await api('/api/admin/visibility', { method: 'PUT', body: { visible: true } });
  check('撤展和活动隐藏停止签发新链接，误撤可恢复');
  await stop(mainNode);
  mainNode = start(mainBinary, mainEnv, 'main');
  await eventually(async () => (await fetch(`${base}/api/health/ready`)).ok, '主节点恢复');
  await stop(worker);
  worker = start(domesticBinary, workerEnv, 'domestic');
  await eventually(async () => (await fetch(`${workerBase}/internal/health/ready`, { headers: { Authorization: `Bearer ${nodeToken}` } })).ok, '国内节点恢复');
  status = await api('/api/admin/status');
  assert.equal(status.quota.remaining, 0);
  assert.equal(status.jobs.length, 2);
  const refreshed = await api(`/api/artworks/${first.id}/links`, { auth: false });
  assert.equal((await fetch(refreshed.urls.display)).status, 200);
  const restoredPoster = await api(`/api/artworks/${first.id}/poster`, { auth: false });
  assert.equal(restoredPoster.status, 'READY');
  assert.equal(createHash('sha256').update(Buffer.from(await (await fetch(restoredPoster.url)).arrayBuffer())).digest('hex'), createHash('sha256').update(posterBytes).digest('hex'));
  check('两节点分别重启后任务、配额及对象保持可用');
  await api('/api/admin/quota/reset', { method: 'POST', body: { expectedVersion: status.quota.version } });
  assert.equal((await api('/api/admin/status')).quota.remaining, 1);
  check('管理员重置配额补满');
  await stop(worker);
  const disconnected = await api('/api/jobs', { method: 'POST', body: request, key: 'offline-recovery-job', expected: 202 });
  await stop(mainNode);
  mainNode = start(mainBinary, mainEnv, 'main');
  await eventually(async () => (await fetch(`${base}/api/health/ready`)).ok, '在途任务主节点恢复');
  status = await api('/api/admin/status');
  assert.equal(status.quota.reserved, 1);
  assert.equal(status.quota.remaining, 1);
  worker = start(domesticBinary, workerEnv, 'domestic');
  await eventually(async () => (await fetch(`${workerBase}/internal/health/ready`, { headers: { Authorization: `Bearer ${nodeToken}` } })).ok, '失联国内节点恢复');
  await eventually(async () => (await api(`/api/jobs/${disconnected.id}`)).status === 'PUBLISHED', '失联任务自动恢复');
  status = await api('/api/admin/status');
  assert.equal(status.quota.remaining, 0);
  assert.equal(status.quota.reserved, 0);
  const afterRecovery = await api('/api/jobs', { method: 'POST', body: request, key: 'offline-recovery-job', expected: 202 });
  assert.equal(afterRecovery.id, disconnected.id);
  check('国内节点失联且主节点重启后，持久化任务恢复并只消费一次');
  const mainFiles = await readdir(path.join(runDirectory, 'main-data'), { recursive: true });
  assert.ok(mainFiles.every(file => !/\.(png|jpe?g|webp|gif)$/i.test(file)));
  for (const file of mainFiles) {
    if (/\.(db|sqlite)(-wal|-shm)?$/.test(file)) {
      const body = await readFile(path.join(runDirectory, 'main-data', file));
      assert.ok(!body.includes(Buffer.from('data:image/')));
      assert.ok(!body.includes(Buffer.from('b64_json')));
      assert.ok(!body.includes(Buffer.from('q-signature=')));
    }
  }
  check('主节点数据目录无图片文件，业务库未保存图片Base64或签名URL');
  if (process.argv.includes('--browser')) {
    const { chromium } = await import('../../frontend/node_modules/playwright/index.mjs');
    const browser = await chromium.launch({ channel: process.platform === 'win32' ? 'msedge' : undefined, headless: true });
    try {
      const page = await browser.newPage({ viewport: { width: 1440, height: 1000 }, acceptDownloads: true });
      await page.goto(base);
      await page.locator('#admin-token').fill(adminToken);
      await page.locator('#connect-button').click();
      const card = page.locator(`[data-artwork-id="${first.id}"]`);
      await card.waitFor();
      await card.getByTestId('generate-poster').click();
      await eventually(async () => (await card.getByTestId('poster-status').getAttribute('data-status')) === 'READY', '测试台海报准备');
      const posterDownload = page.waitForEvent('download');
      await card.getByTestId('poster-ready-link').click();
      const poster = await posterDownload;
      await poster.saveAs(path.join(runDirectory, 'poster-browser.png'));
      const originalDownload = page.waitForEvent('download');
      await card.getByTestId('download-original').click();
      const original = await originalDownload;
      await original.saveAs(path.join(runDirectory, `original${path.extname(original.suggestedFilename()) || '.png'}`));
      const result = await page.evaluate(async ({ links, objectBase }) => {
        const img = new Image();
        img.src = links.urls.display;
        await img.decode();
        let fetchBlocked = false;
        try { await fetch(links.urls.original, { credentials: 'omit' }); } catch { fetchBlocked = true; }
        return { width: img.naturalWidth, fetchBlocked, origin: new URL(img.src).origin, expectedOrigin: objectBase };
      }, { links: refreshed, objectBase });
      assert.ok(result.width > 0 && result.fetchBlocked);
      assert.equal(result.origin, result.expectedOrigin);
      assert.equal(await card.locator('img').getAttribute('crossorigin'), null);
      await page.screenshot({ path: path.join(runDirectory, 'desktop.png'), fullPage: true });
      await page.setViewportSize({ width: 390, height: 844 });
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), true, '窄屏不存在横向溢出');
      await page.screenshot({ path: path.join(runDirectory, 'mobile.png'), fullPage: true });
      check('真实浏览器无CORS图片显示、国内海报及原图直接下载，窄屏布局正常');
    } finally { await browser.close(); }
  }
  await writeFile(path.join(runDirectory, 'report.json'), JSON.stringify({ mode: 'mock', checks, cloudVerified: false }, null, 2));
  console.log(`验收记录：${runDirectory}`);
}

try { await main(); } catch (error) { console.error(error); process.exitCode = 1; }
finally {
  await Promise.all([...processes].map(stop));
  await Promise.all(logs.map(log => new Promise(resolve => log.end(resolve))));
}
