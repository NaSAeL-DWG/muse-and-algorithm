import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdir, readFile, writeFile, access } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { acquireLaunchLock } from '../lib/launcher-lock.mjs';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../.runtime', `lock-test-${Date.now()}`);

test('并发回收陈旧锁只允许一个启动器取得所有权', async () => {
  const runtime = path.join(root, 'race');
  await mkdir(runtime, { recursive: true });
  await writeFile(path.join(runtime, 'mock.lock.json'), JSON.stringify({ pid: 2147483647 }));
  const results = await Promise.allSettled(Array.from({ length: 8 }, () => acquireLaunchLock(runtime, path.join(root, 'archive'), 'mock')));
  const winners = results.filter(result => result.status === 'fulfilled');
  assert.equal(winners.length, 1);
  const lock = JSON.parse(await readFile(path.join(runtime, 'mock.lock.json'), 'utf8'));
  assert.equal(lock.pid, process.pid);
  await winners[0].value();
  await assert.rejects(access(path.join(runtime, 'mock.lock.json')));
});

test('释放操作不归档其他所有者的锁', async () => {
  const runtime = path.join(root, 'owner');
  const release = await acquireLaunchLock(runtime, path.join(root, 'archive'), 'main');
  const foreign = { pid: process.pid, owner: 'different-owner' };
  await writeFile(path.join(runtime, 'main.lock.json'), JSON.stringify(foreign));
  await release();
  assert.deepEqual(JSON.parse(await readFile(path.join(runtime, 'main.lock.json'), 'utf8')), foreign);
});
