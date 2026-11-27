#!/usr/bin/env node
// 测试版启动器：每个后端独立构建，并仅管理本次启动的子进程。
import { spawn } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { existsSync } from 'node:fs';
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { acquireLaunchLock } from './lib/launcher-lock.mjs';

const root = path.dirname(fileURLToPath(import.meta.url));
const runtime = path.join(root, '.runtime');
const executableSuffix = process.platform === 'win32' ? '.exe' : '';
const children = new Set();
let stopping = false;
let releaseLock;

function parseEnv(text) {
  const values = {};
  for (const raw of text.split(/\r?\n/)) {
    const line = raw.trim();
    if (!line || line.startsWith('#')) continue;
    const match = /^(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*)$/.exec(line);
    if (!match) throw new Error('环境文件包含无法识别的行，请使用 KEY=value 格式');
    let value = match[2].trim();
    if ((value.startsWith('"') && value.endsWith('"')) || (value.startsWith("'") && value.endsWith("'"))) {
      value = value.slice(1, -1);
    }
    values[match[1]] = value;
  }
  return values;
}

async function localEnvironment() {
  const envPath = path.join(runtime, 'local.env');
  if (!existsSync(envPath)) {
    const values = {
      TRIAL_NODE_TOKEN: randomBytes(32).toString('hex'),
      TRIAL_ADMIN_TOKEN: randomBytes(32).toString('hex'),
      TRIAL_MASTER_KEY: randomBytes(32).toString('base64'),
    };
    await writeFile(envPath, Object.entries(values).map(([key, value]) => `${key}=${value}`).join('\n') + '\n', { mode: 0o600, flag: 'wx' });
  }
  return parseEnv(await readFile(envPath, 'utf8'));
}

function launch(command, args, options = {}) {
  const child = spawn(command, args, { stdio: 'inherit', windowsHide: true, ...options });
  children.add(child);
  child.once('exit', () => children.delete(child));
  child.once('error', () => children.delete(child));
  return child;
}

function completion(child) {
  return new Promise((resolve, reject) => {
    child.once('error', reject);
    child.once('exit', (code, signal) => code === 0 ? resolve() : reject(new Error(`子进程退出：${code ?? signal}`)));
  });
}

async function terminate(child) {
  if (!child.pid || child.exitCode !== null) return;
  if (process.platform === 'win32') {
    await new Promise(resolve => {
      const killer = spawn('taskkill.exe', ['/PID', String(child.pid), '/T', '/F'], { stdio: 'ignore', windowsHide: true });
      killer.once('error', resolve);
      killer.once('exit', resolve);
    });
  } else {
    child.kill('SIGTERM');
    await Promise.race([new Promise(resolve => child.once('exit', resolve)), new Promise(resolve => setTimeout(resolve, 5000))]);
    if (child.exitCode === null && child.signalCode === null) child.kill('SIGKILL');
  }
}

async function stop(exitCode = 0) {
  if (stopping) return;
  stopping = true;
  await Promise.all([...children].map(terminate));
  if (releaseLock) await releaseLock().catch(() => {});
  process.exitCode = exitCode;
}

async function build(node) {
  const binary = path.join(runtime, 'bin', `${node}${executableSuffix}`);
  await completion(launch('go', ['build', '-o', binary, './cmd/server'], { cwd: path.join(root, node) }));
  return binary;
}

async function waitReady(url, token) {
  const deadline = Date.now() + 30_000;
  while (!stopping && Date.now() < deadline) {
    try {
      const response = await fetch(url, { headers: token ? { Authorization: `Bearer ${token}` } : {}, signal: AbortSignal.timeout(2000) });
      if (response.ok) return;
    } catch { /* 启动阶段连接失败，下一轮再检查。 */ }
    await new Promise(resolve => setTimeout(resolve, 300));
  }
  if (!stopping) throw new Error(`服务未就绪：${new URL(url).origin}，请查看对应节点的启动错误`);
}

async function startNode(node, values) {
  const binary = await build(node);
  if (stopping) return;
  const child = launch(binary, [], { cwd: path.join(root, node), env: { ...process.env, ...values } });
  child.once('error', error => { console.error(`启动失败：${error.message}`); void stop(1); });
  child.once('exit', code => {
    if (!stopping) { console.error(`${node} 已退出（${code}），关闭本次启动的服务`); void stop(code || 1); }
  });
}

async function main() {
  const args = process.argv.slice(2);
  const mode = args[0] || 'mock';
  if (['help', '--help', '-h'].includes(mode)) {
    console.log(`双节点测试版（前台运行，Ctrl+C 停止）
  node run.mjs mock                         一键启动本地模拟链路
  node run.mjs main --env main-node/.env     独立运行主节点
  node run.mjs domestic --env domestic-node/.env  独立运行国内节点

mock 的数据和随机测试凭据保存在 distributed-trial/.runtime/。
海报字体：先执行 node distributed-trial/scripts/install-poster-font.mjs，或设置 TRIAL_POSTER_FONT。
真实模式使用各节点 .env.example；相对 --env 路径基于 distributed-trial/。
所有模式均独立编译；主项目根 .env 不会被读取。`);
    return;
  }
  if (!['mock', 'main', 'domestic'].includes(mode)) throw new Error('未知命令，使用 --help 查看用法');
  if (args.slice(1).some((arg, index) => !(index === 0 && arg === '--env') && index !== 1) || args.length > 3) {
    throw new Error('用法：mock 或 main|domestic --env <节点环境文件>');
  }
  await mkdir(path.join(runtime, 'bin'), { recursive: true });
  releaseLock = await acquireLaunchLock(runtime, path.join(root, '.deletedfiles', 'launcher'), mode);
  process.once('SIGINT', () => void stop());
  process.once('SIGTERM', () => void stop());
  if (mode === 'mock') {
    if (args.length > 1) throw new Error('mock 模式固定使用独立测试凭据；真实服务请使用 main/domestic 命令');
    const secrets = await localEnvironment();
    await startNode('domestic-node', {
      ...secrets, TRIAL_ADDR: '127.0.0.1:8092', TRIAL_DATA_DIR: path.join(runtime, 'domestic-data'),
      TRIAL_GENERATION_MODE: 'mock', TRIAL_STORAGE_MODE: 'mock', TRIAL_REVIEW_ENABLED: 'false',
      TRIAL_POOL_DIR: '', HUAWEI_API_KEY: '', COS_SECRET_ID: '', COS_SECRET_KEY: '', TRIAL_REVIEW_API_KEY: '',
      TRIAL_OBJECT_ADDR: '127.0.0.1:8093', TRIAL_OBJECT_PUBLIC_URL: 'http://127.0.0.1:8093',
      TRIAL_CORS_ORIGIN: 'http://127.0.0.1:8091',
      TRIAL_POSTER_FONT: process.env.TRIAL_POSTER_FONT || path.join(runtime, 'fonts', 'NotoSansCJKsc-Regular.otf'),
    });
    await waitReady('http://127.0.0.1:8092/internal/health/ready', secrets.TRIAL_NODE_TOKEN);
    if (stopping) return;
    await startNode('main-node', {
      ...secrets, TRIAL_ADDR: '127.0.0.1:8091', TRIAL_DATA_DIR: path.join(runtime, 'main-data'),
      TRIAL_WEB_DIR: path.join(root, 'web'), TRIAL_WORKER_URL: 'http://127.0.0.1:8092', TRIAL_PRECHECK_ENABLED: 'false',
      TRIAL_MODERATION_API_KEY: '',
    });
    await waitReady('http://127.0.0.1:8091/api/health/ready');
    if (!stopping) console.log(`\n测试台：http://127.0.0.1:8091\n管理员测试 Token：${secrets.TRIAL_ADMIN_TOKEN}\n仅使用本地模拟生成和私有对象服务；Ctrl+C 停止，数据保留。`);
  } else {
    if (args[1] !== '--env' || !args[2]) throw new Error('独立运行需要 --env <节点环境文件>');
    const values = parseEnv(await readFile(path.resolve(root, args[2]), 'utf8'));
    const node = mode === 'main' ? 'main-node' : 'domestic-node';
    await startNode(node, values);
    if (!stopping) console.log(`${node} 已启动；就绪状态见节点日志，Ctrl+C 停止。`);
  }
}

main().catch(async error => { console.error(`启动失败：${error.message}`); await stop(1); });
