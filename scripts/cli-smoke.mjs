// 使用独立数据目录检查 CLI 进程生命周期；测试数据保留供排查。
import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { randomBytes } from 'node:crypto'
import { promises as fs } from 'node:fs'
import { createServer } from 'node:net'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const cli = path.join(root, 'salon.mjs')
const dataDir = path.join(root, '.runtime', 'cli-smoke', Date.now().toString())
const env = Object.fromEntries(Object.entries(process.env).filter(([key]) => !/^(VITE_|GALLERY_)/.test(key)))
env.GALLERY_ADMIN_PASSWORD = randomBytes(24).toString('hex')
let owned = false
let foreground
let reservation

function command(args) {
  return new Promise((resolve, reject) => {
    const child = spawn(process.execPath, [cli, ...args], { cwd: root, env, windowsHide: true, stdio: ['ignore', 'pipe', 'pipe'] })
    let output = ''
    child.stdout.on('data', (data) => { output += data })
    child.stderr.on('data', (data) => { output += data })
    child.once('error', reject)
    child.once('exit', (code) => resolve({ code, output }))
  })
}

async function success(args) {
  const result = await command(args)
  assert.equal(result.code, 0, result.output)
  return result.output
}

async function status() { return JSON.parse(await success(['status', '--json'])) }

async function reserve(port = 0) {
  const server = createServer()
  await new Promise((resolve, reject) => {
    server.once('error', reject)
    server.listen(port, '127.0.0.1', resolve)
  })
  return server
}

async function close(server) { await new Promise((resolve) => server.close(resolve)) }

async function freePort() {
  const server = await reserve()
  const port = server.address().port
  await close(server)
  return port
}

async function waitReady() {
  const deadline = Date.now() + 90000
  while (Date.now() < deadline) {
    const current = await status()
    if (current.phase === 'ready') return current
    await new Promise((resolve) => setTimeout(resolve, 200))
  }
  throw new Error('前台服务就绪超时。')
}

try {
  assert.equal((await status()).phase, 'stopped', '请先停止当前 CLI 实例，再运行独立验收。')
  assert.match(await success(['--help']), /--api-port/)
  assert.notEqual((await command(['start', '--port', '0'])).code, 0)
  const port = await freePort()
  let apiPort = await freePort()
  while (apiPort === port) apiPort = await freePort()
  const options = ['--port', String(port), '--api-port', String(apiPort), '--data-dir', dataDir, '--env', path.join(dataDir, 'absent.env')]

  owned = true
  await success(['start', ...options])
  const first = await status()
  assert.equal(first.phase, 'ready')
  assert.equal(first.frontendUrl, `http://127.0.0.1:${port}`)
  assert.equal(first.backendUrl, `http://127.0.0.1:${apiPort}`)
  for (const base of [first.frontendUrl, first.backendUrl]) {
    const response = await fetch(`${base}/api/health/ready`)
    assert.equal(response.status, 200)
    assert.equal((await response.json()).status, 'ok')
  }
  for (const page of ['/', '/admin', '/screen']) {
    assert.equal((await fetch(first.frontendUrl + page)).status, 200)
  }
  const secrets = await fs.readFile(path.join(dataDir, 'secrets.json'))
  await success(['start', ...options])
  assert.equal((await status()).pid, first.pid, '重复启动应复用当前服务。')
  await success(['restart'])
  const restarted = await status()
  assert.equal(restarted.frontendUrl, first.frontendUrl)
  assert.equal(restarted.backendUrl, first.backendUrl)
  assert.equal(restarted.dataDir, first.dataDir)
  assert.notEqual(restarted.pid, first.pid)
  assert.deepEqual(await fs.readFile(path.join(dataDir, 'secrets.json')), secrets)
  assert.match(await success(['logs']), /HTTP服务启动/)
  await success(['stop'])
  assert.equal((await status()).phase, 'stopped')
  assert.ok((await fs.stat(path.join(dataDir, 'gallery.db'))).size > 0)
  for (const value of [port, apiPort]) await close(await reserve(value))
  await success(['stop'])
  console.log('通过：初始化、页面与代理、重复启动、重启保留配置与凭据、停止释放端口。')

  reservation = await reserve(port)
  const conflict = await command(['start', ...options])
  assert.notEqual(conflict.code, 0)
  assert.match(conflict.output, /已被占用/)
  assert.equal(reservation.listening, true)
  assert.equal((await status()).phase, 'stopped')
  await close(reservation)
  reservation = undefined
  console.log('通过：端口冲突拒绝启动，外部服务继续运行。')

  foreground = spawn(process.execPath, [cli, 'start', '--foreground', ...options], { cwd: root, env, windowsHide: true, stdio: 'ignore' })
  const foregroundDone = new Promise((resolve, reject) => {
    foreground.once('error', reject)
    foreground.once('exit', resolve)
  })
  await waitReady()
  await success(['stop'])
  assert.equal(await foregroundDone, 0)
  assert.equal((await status()).phase, 'stopped')
  for (const value of [port, apiPort]) await close(await reserve(value))
  console.log('通过：前台模式由 stop 退出，配套服务同时关闭。')
  console.log(`CLI 验收通过。测试数据：${dataDir}`)
} finally {
  if (reservation) await close(reservation)
  if (owned) await command(['stop'])
}
