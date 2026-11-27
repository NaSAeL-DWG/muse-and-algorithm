import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { readFile, writeFile } from 'node:fs/promises';

// 秘密只在进程内读取；输出保留状态与对象摘要，授权头和签名链接保持在内存中。
const [envPath, apiBase, objectBase, outputPath, existingJobID] = process.argv.slice(2);
if (!envPath || !apiBase || !objectBase || !outputPath) {
  throw new Error('Usage: node verify-domestic.mjs ENV API_BASE OBJECT_BASE OUTPUT [JOB_ID]');
}
const settings = Object.fromEntries((await readFile(envPath, 'utf8')).split(/\r?\n/)
  .filter(line => line && !line.startsWith('#'))
  .map(line => [line.slice(0, line.indexOf('=')), line.slice(line.indexOf('=') + 1)]));
const authorization = `Bearer ${settings.TRIAL_NODE_TOKEN}`;
const jobID = existingJobID || `deployment-${new Date().toISOString().replace(/[^0-9]/g, '')}`;
const payload = {
  activityId: 'trial', source: 'AI',
  prompt: '校园数字艺术测试', finalPrompt: '校园数字艺术测试，抽象几何画风',
};
function digest(request) {
  return createHash('sha256').update(JSON.stringify([
    request.activityId, request.source, request.prompt, request.finalPrompt,
  ])).digest('hex');
}
payload.contentHash = digest(payload);

async function api(path, { method = 'GET', body, auth = authorization } = {}) {
  const headers = {};
  if (auth) headers.Authorization = auth;
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  const response = await fetch(`${apiBase}${path}`, {
    method, headers, body: body === undefined ? undefined : JSON.stringify(body),
    signal: AbortSignal.timeout(15000),
  });
  return { status: response.status, body: await response.json() };
}

assert.equal((await api('/internal/health/ready', { auth: '' })).status, 401);
assert.equal((await api('/internal/health/ready', { auth: 'Bearer invalid-test-token' })).status, 401);
const health = await api('/internal/health/ready');
assert.equal(health.status, 200);
assert.deepEqual(health.body, { ok: true, generationMode: 'mock', storageMode: 'mock' });

const path = `/internal/jobs/${jobID}`;
const submitted = await api(path, { method: 'PUT', body: payload });
assert.equal(submitted.status, 202);
let job;
for (let attempt = 0; attempt < 80; attempt += 1) {
  const response = await api(path);
  assert.equal(response.status, 200);
  job = response.body;
  if (job.phase === 'COMPLETED') break;
  assert.ok(!['FAILED', 'UNKNOWN'].includes(job.phase), `Unexpected phase: ${job.phase}`);
  await new Promise(resolve => setTimeout(resolve, 250));
}
assert.equal(job.phase, 'COMPLETED');
assert.equal(job.review.verdict, 'SKIPPED');
assert.equal(job.manifest.objects.length, 3);
const duplicate = await api(path, { method: 'PUT', body: payload });
assert.equal(duplicate.status, 202);
assert.deepEqual(duplicate.body, job);
const conflicting = { ...payload, prompt: '另一幅校园作品' };
conflicting.contentHash = digest(conflicting);
assert.equal((await api(path, { method: 'PUT', body: conflicting })).status, 409);

const links = await api(`${path}/links`, { method: 'POST', body: {} });
assert.equal(links.status, 200);
const objects = [];
for (const object of job.manifest.objects) {
  const signed = new URL(links.body.urls[object.variant]);
  // SSH 隧道只改变访问主机与端口，保留对象路径和服务签发的查询参数。
  const access = new URL(signed.pathname + signed.search, objectBase);
  const response = await fetch(access, {
    headers: { Origin: settings.TRIAL_CORS_ORIGIN }, signal: AbortSignal.timeout(15000),
  });
  assert.equal(response.status, 200);
  assert.equal(response.headers.get('access-control-allow-origin'), settings.TRIAL_CORS_ORIGIN);
  const image = Buffer.from(await response.arrayBuffer());
  assert.equal(image.length, object.bytes);
  assert.equal(createHash('sha256').update(image).digest('hex'), object.sha256);
  const unsigned = new URL(access);
  unsigned.search = '';
  assert.equal((await fetch(unsigned, { signal: AbortSignal.timeout(15000) })).status, 403);
  const tampered = new URL(access);
  tampered.searchParams.set('signature', '0'.repeat(64));
  assert.equal((await fetch(tampered, { signal: AbortSignal.timeout(15000) })).status, 403);
  assert.equal((await fetch(access, {
    headers: { Origin: 'https://unauthorized.invalid' }, signal: AbortSignal.timeout(15000),
  })).status, 403);
  objects.push({ variant: object.variant, bytes: object.bytes, sha256: object.sha256 });
}

const result = {
  checkedAt: new Date().toISOString(), jobID, health: health.body,
  phase: job.phase, resultVersion: job.resultVersion,
  authentication: 'passed', idempotency: 'passed', conflict: 'passed',
  signedObjects: 'passed', privateObjects: 'passed', cors: 'passed', objects,
};
await writeFile(outputPath, `${JSON.stringify(result, null, 2)}\n`, { mode: 0o600 });
console.log(JSON.stringify(result));
