#!/usr/bin/env node
// 隔离运行正式主服务与国内节点，以可控供应商验证完整业务和无CORS媒体交付。
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { createServer } from 'node:http';
import { createWriteStream } from 'node:fs';
import { mkdir, readFile, readdir, writeFile } from 'node:fs/promises';
import net from 'node:net';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const directory = path.join(root, '.runtime', `formal-distributed-${Date.now()}`);
const suffix = process.platform === 'win32' ? '.exe' : '';
const processes = new Set();
const streams = [];
const checks = [];
const calls = { generation: 0, text: [], image: 0 };
let provider;
let browser;

function passed(text) { checks.push(text); console.log(`通过：${text}`); }
async function freePort() {
  const server = net.createServer();
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const port = server.address().port;
  await new Promise(resolve => server.close(resolve));
  return port;
}
function launch(command, args, options = {}) {
  const child = spawn(command, args, { windowsHide: true, stdio: 'inherit', ...options });
  processes.add(child);
  child.once('exit', () => processes.delete(child));
  return child;
}
function completion(child) {
  return new Promise((resolve, reject) => {
    child.once('error', reject);
    child.once('exit', code => code === 0 ? resolve() : reject(new Error(`子进程退出：${code}`)));
  });
}
async function build(relative, name, pkg = './cmd/server') {
  const binary = path.join(directory, name + suffix);
  await completion(launch('go', ['build', '-o', binary, pkg], { cwd: path.join(root, relative) }));
  return binary;
}
function service(binary, args, env, name) {
  const stream = createWriteStream(path.join(directory, `${name}.log`), { flags: 'a' });
  streams.push(stream);
  const child = launch(binary, args, { cwd: directory, env: { ...process.env, ...env }, stdio: ['ignore', 'pipe', 'pipe'] });
  child.stdout.pipe(stream, { end: false });
  child.stderr.pipe(stream, { end: false });
  return child;
}
async function stop(child) {
  if (!child || child.exitCode !== null || child.signalCode !== null) return;
  const finished = new Promise(resolve => child.once('exit', resolve));
  child.kill('SIGTERM');
  await Promise.race([finished, new Promise(resolve => setTimeout(resolve, 3000))]);
  if (child.exitCode === null && child.signalCode === null) child.kill('SIGKILL');
  await finished;
}
async function eventually(action, label, timeout = 90_000) {
  const until = Date.now() + timeout;
  let last;
  while (Date.now() < until) {
    try { const value = await action(); if (value) return value; } catch (error) { if (error.fatal) throw error; last = error; }
    await new Promise(resolve => setTimeout(resolve, 250));
  }
  throw new Error(`${label}超时${last ? `：${last.message}` : ''}`);
}

async function main() {
  await mkdir(directory, { recursive: true });
  const image = await readFile(path.join(root, 'fixtures/fallback/salon-1.png'));
  const font = process.env.TRIAL_POSTER_FONT || path.join(root, 'distributed-trial/.runtime/fonts/NotoSansCJKsc-Regular.otf');
  await readFile(font);
  provider = createServer(async (request, response) => {
    let raw = '';
    for await (const chunk of request) raw += chunk;
    const body = raw ? JSON.parse(raw) : {};
    response.setHeader('Content-Type', 'application/json');
    if (request.url === '/v1/models') {
      response.end(JSON.stringify({ data: [{ id: 'integration-image' }, { id: 'integration-review' }] }));
    } else if (request.url === '/v1/images/generations') {
      calls.generation++;
      response.end(JSON.stringify({ data: [{ b64_json: image.toString('base64') }] }));
    } else if (request.url === '/v1/chat/completions') {
      const user = body.messages?.find(item => item.role === 'user')?.content;
      if (Array.isArray(user)) calls.image++; else calls.text.push(user);
      response.end(JSON.stringify({ id: 'test-review', choices: [{ finish_reason: 'stop', message: { content: JSON.stringify({ verdict: 'PASS', categories: [], reason: '测试审核通过' }) } }] }));
    } else { response.statusCode = 404; response.end('{}'); }
  });
  await new Promise(resolve => provider.listen(0, '127.0.0.1', resolve));
  const providerURL = `http://127.0.0.1:${provider.address().port}/v1`;
  const mainPort = await freePort();
  const nodePort = await freePort();
  const objectPort = await freePort();
  const webPort = await freePort();
  const base = `http://127.0.0.1:${mainPort}`;
  const webBase = `http://127.0.0.1:${webPort}`;
  const nodeBase = `http://127.0.0.1:${nodePort}`;
  const objectBase = `http://127.0.0.1:${objectPort}`;
  const token = randomBytes(32).toString('hex');
  const password = randomBytes(24).toString('hex');
  const mainBinary = await build('backend', 'main');
  const migrate = await build('backend', 'migrate', './cmd/migrate');
  const bootstrap = await build('backend', 'bootstrap', './cmd/bootstrap');
  const nodeBinary = await build('distributed-trial/domestic-node', 'domestic');
  const db = path.join(directory, 'main-data/gallery.db');
  const secrets = path.join(directory, 'main-data/secrets.json');
  await completion(launch(bootstrap, ['-secrets', secrets], { env: { ...process.env, GALLERY_ADMIN_PASSWORD: password } }));
  await completion(launch(migrate, ['-db', db]));
  const nodeEnv = {
    TRIAL_ADDR: `127.0.0.1:${nodePort}`, TRIAL_DATA_DIR: path.join(directory, 'domestic-data'),
    TRIAL_NODE_TOKEN: token, TRIAL_MASTER_KEY: randomBytes(32).toString('base64'),
    TRIAL_STORAGE_MODE: 'mock', TRIAL_GENERATION_MODE: 'mock', TRIAL_REVIEW_ENABLED: 'false',
    TRIAL_OBJECT_ADDR: `127.0.0.1:${objectPort}`, TRIAL_OBJECT_PUBLIC_URL: objectBase,
    TRIAL_CORS_ORIGIN: 'https://unrelated.invalid', TRIAL_POSTER_FONT: font,
    COS_SECRET_ID: '', COS_SECRET_KEY: '', HUAWEI_API_KEY: '', TRIAL_REVIEW_API_KEY: '',
  };
  const mainEnv = {
    GALLERY_NODE_URL: nodeBase, GALLERY_NODE_TOKEN: token, GALLERY_ALLOW_HTTP: 'true',
    GALLERY_ALLOWED_ORIGINS: `${base},${webBase}`, GALLERY_COOKIE_SECURE: 'false', GALLERY_CAPTCHA_ENABLED: 'false',
    GALLERY_ADMIN_PASSWORD: '', GALLERY_MASTER_KEY: '',
  };
  const args = ['-addr', `127.0.0.1:${mainPort}`, '-db', db, '-media', path.join(directory, 'main-media'), '-secrets', secrets, '-env', path.join(directory, 'absent.env')];
  let node = service(nodeBinary, [], nodeEnv, 'domestic');
  let mainProcess = service(mainBinary, args, mainEnv, 'main');
  await eventually(async () => (await fetch(`${base}/api/health/ready`)).ok, '主节点启动');
  const cookies = new Map();
  let csrf = '', adminCSRF = '';
  async function api(endpoint, { method = 'GET', body, expected = 200, key } = {}) {
    const headers = { Origin: base, Cookie: [...cookies].map(([name, value]) => `${name}=${value}`).join('; ') };
    if (method !== 'GET') headers['X-CSRF-Token'] = endpoint.startsWith('/api/admin/') ? adminCSRF : csrf;
    if (key) headers['Idempotency-Key'] = key;
    if (body !== undefined && !(body instanceof FormData)) headers['Content-Type'] = 'application/json';
    const response = await fetch(base + endpoint, { method, headers, body: body instanceof FormData ? body : body === undefined ? undefined : JSON.stringify(body), redirect: 'manual' });
    for (const cookie of response.headers.getSetCookie()) {
      const first = cookie.split(';')[0]; const split = first.indexOf('=');
      cookies.set(first.slice(0, split), first.slice(split + 1));
    }
    const result = response.status === 204 ? null : await response.json();
    assert.ok([expected].flat().includes(response.status), `${method} ${endpoint}: HTTP ${response.status} ${result?.code || ''} ${result?.message || ''}`);
    return result;
  }
  csrf = (await api('/api/session', { method: 'POST', expected: [200, 201] })).csrfToken;
  adminCSRF = (await api('/api/admin/login', { method: 'POST', body: { password } })).csrfToken;
  async function config(kind, changes) {
    const endpoint = `/api/admin/${kind}/config`;
    const before = await api(endpoint);
    await api(endpoint, { method: 'PUT', body: { ...changes, expectedVersion: (before.draft || before.active).configVersion }, expected: [200, 201] });
    const view = await api(endpoint);
    await api(`${endpoint}/activate`, { method: 'POST', body: { draftVersion: view.draft.configVersion, expectedActiveVersion: view.active.configVersion } });
  }
  await config('generation', { source: 'AI', provider: 'OPENAI', baseUrl: providerURL, apiKey: 'integration-generation-key', model: 'integration-image', timeoutMs: 30000 });
  await config('moderation', { precheck: { keywordEnabled: true, aiEnabled: true }, postcheck: { aiEnabled: true }, baseUrl: providerURL, apiKey: 'integration-review-key', model: 'integration-review' });
  let activity = await api('/api/admin/activities', { method: 'POST', body: { name: '双节点完整业务验收', description: '隔离数据及可控供应商', apiImageQuota: 1 }, expected: [200, 201] });
  activity = await api(`/api/admin/activities/${activity.id}`, { method: 'PATCH', body: { status: 'OPEN', publicVisible: true, expectedVersion: activity.stateVersion } });
  const style = await api('/api/admin/styles', { method: 'POST', body: { activityId: activity.id, name: '水彩校园', promptTemplate: 'STYLE_SENTINEL：{{prompt}}', aspectRatio: '1:1', enabled: true }, expected: [200, 201] });
  const form = new FormData(); form.set('checked', 'true'); form.set('reason', '原创测试素材已检查'); form.set('image', new Blob([image], { type: 'image/png' }), 'sample.png');
  await api('/api/admin/pool', { method: 'POST', body: form, expected: [200, 201] });
  const input = { activityId: activity.id, styleId: style.id, nickname: '小林', prompt: '校园湖畔的银杏与花朵' };
  const created = await api('/api/generations', { method: 'POST', body: input, key: 'first-creation', expected: 202 });
  const repeated = await api('/api/generations', { method: 'POST', body: input, key: 'first-creation', expected: 202 });
  assert.equal(repeated.jobId, created.jobId);
  async function published(id) {
    return eventually(async () => {
      const job = await api(`/api/generations/${id}`);
      if (['ERROR', 'DENIED', 'UNKNOWN'].includes(job.status)) {
        const error = new Error(`任务 ${job.status}：${job.errorCode} ${job.reason}`);
        error.fatal = true;
        throw error;
      }
      return job.artwork?.status === 'APPROVED' ? job : null;
    }, '自动发布');
  }
  const first = await published(created.jobId);
  assert.equal(first.artwork.mediaMode, 'remote');
  assert.equal(calls.generation, 1);
  assert.ok(calls.image > 0 && calls.text.length > 0);
  assert.ok(calls.text.every(text => !text.includes('STYLE_SENTINEL')));
  passed('正式匿名会话、配置、前审仅用户提示词、国内生图后审、幂等发布');
  const quota = await api(`/api/admin/activities/${activity.id}/quota`);
  assert.equal(quota.remaining, 0);
  assert.equal(quota.reserved, 0);
  const fallback = await api('/api/generations', { method: 'POST', body: input, key: 'quota-fallback', expected: 202 });
  const fallbackJob = await published(fallback.jobId);
  assert.equal(fallbackJob.artwork.source, 'FALLBACK');
  assert.match(fallbackJob.notice, /配额已耗尽/);
  assert.equal(calls.generation, 1);
  passed('真实正式配额消费一次，耗尽后抽取国内已检查图库');
  const art = first.artwork;
  const imageResponse = await fetch(base + art.imageUrl, { redirect: 'manual' });
  assert.equal(imageResponse.status, 302);
  assert.equal(new URL(imageResponse.headers.get('location')).origin, objectBase);
  const links = await api(`/api/artworks/${art.id}/links`);
  assert.equal(new URL(links.urls.original).origin, objectBase);
  await api(`/api/artworks/${art.id}/poster`, { method: 'POST', body: {}, expected: [200, 202] });
  const poster = await eventually(async () => { const result = await api(`/api/artworks/${art.id}/poster`); return result.status === 'READY' ? result : null; }, '国内中文海报');
  const bytes = Buffer.from(await (await fetch(poster.url)).arrayBuffer());
  assert.equal(bytes.subarray(0, 8).toString('hex'), '89504e470d0a1a0a');
  await writeFile(path.join(directory, 'poster.png'), bytes);
  assert.equal(calls.generation, 1);
  passed('图片鉴权302与原图直链、国内海报复用，主节点不处理生成图片字节');
  if (process.argv.includes('--browser')) {
    const vite = path.join(root, 'frontend/node_modules/vite/bin/vite.js');
    service(process.execPath, [vite, path.join(root, 'frontend'), '--host', '127.0.0.1', '--port', String(webPort), '--strictPort'], { GALLERY_DEV_API_TARGET: base }, 'vite');
    await eventually(async () => (await fetch(webBase)).ok, '正式前端启动');
    const { chromium } = await import('../frontend/node_modules/playwright/index.mjs');
    browser = await chromium.launch({ headless: true, channel: process.platform === 'win32' ? 'msedge' : undefined });
    const context = await browser.newContext({ acceptDownloads: true, viewport: { width: 1440, height: 1000 } });
    await context.addCookies([...cookies].map(([name, value]) => ({ name, value, url: webBase })));
    const page = await context.newPage();
    await page.goto(webBase);
    await page.locator('.artwork-card').first().click();
    const dialog = page.locator('.poster-dialog');
    await dialog.getByTestId('generate-poster').click();
    await eventually(async () => (await dialog.getByTestId('poster-status').getAttribute('data-status')) === 'READY', 'Vue国内海报');
    const posterEvent = page.waitForEvent('download');
    await dialog.getByTestId('poster-ready-link').click();
    await (await posterEvent).saveAs(path.join(directory, 'poster-browser.png'));
    const originalEvent = page.waitForEvent('download');
    await dialog.getByTestId('download-original').click();
    await (await originalEvent).saveAs(path.join(directory, 'original-browser.png'));
    assert.equal(await dialog.locator('img[crossorigin]').count(), 0);
    await page.screenshot({ path: path.join(directory, 'home-desktop.png'), fullPage: true });
    await page.setViewportSize({ width: 390, height: 844 });
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
    await page.screenshot({ path: path.join(directory, 'home-mobile.png'), fullPage: true });
    await page.setViewportSize({ width: 1440, height: 1000 });
    await page.goto(`${webBase}/screen`);
    const screenImage = page.locator('.screen-wall figure img:visible, .reveal-stage img:visible').first();
    await screenImage.waitFor();
    await eventually(async () => screenImage.evaluate(image => image.complete && image.naturalWidth > 0), '大屏图片解码');
    await page.screenshot({ path: path.join(directory, 'screen.png'), fullPage: true });
    await page.goto(`${webBase}/admin`);
    await page.getByText('存储与节点', { exact: true }).click();
    await page.getByTestId('refresh-media-status').waitFor();
    await page.screenshot({ path: path.join(directory, 'admin-node.png'), fullPage: true });
    passed('完整Vue用户端海报/原图直链下载、大屏展示和管理员节点诊断');
  }
  const withdrawn = await api(`/api/admin/artworks/${art.id}/withdraw`, { method: 'POST', body: { reason: '验证撤展立即停止新授权', expectedVersion: art.stateVersion } });
  await api(`/api/artworks/${art.id}/links`, { expected: 404 });
  await api(`/api/artworks/${art.id}/poster`, { expected: 404 });
  await api(`/api/admin/artworks/${art.id}/restore`, { method: 'POST', body: { reason: '验证误撤恢复', expectedVersion: withdrawn.stateVersion } });
  await stop(mainProcess); await stop(node);
  node = service(nodeBinary, [], nodeEnv, 'domestic');
  mainProcess = service(mainBinary, args, mainEnv, 'main');
  await eventually(async () => (await fetch(`${base}/api/health/ready`)).ok, '双节点重启');
  const renewed = await api(`/api/artworks/${art.id}/poster`);
  assert.equal(renewed.status, 'READY');
  assert.equal(calls.generation, 1);
  const files = await readdir(path.join(directory, 'main-media'), { recursive: true }).catch(error => {
    if (error.code === 'ENOENT') return [];
    throw error;
  });
  assert.ok(files.every(file => !/\.(png|jpe?g|webp)$/i.test(file)));
  passed('撤展/恢复与双节点重启保持作品、海报及生成次数，主节点媒体目录为空');
  await writeFile(path.join(directory, 'report.json'), JSON.stringify({ checks, providerCalls: { generation: calls.generation, text: calls.text.length, image: calls.image }, cloudVerified: false }, null, 2));
  console.log(`正式双节点验收记录：${directory}`);
}
try { await main(); }
catch (error) { console.error(error); console.error(`验收目录：${directory}`); process.exitCode = 1; }
finally {
  if (browser) await browser.close();
  await Promise.all([...processes].map(stop));
  if (provider) await new Promise(resolve => provider.close(resolve));
  await Promise.all(streams.map(stream => new Promise(resolve => stream.end(resolve))));
}
