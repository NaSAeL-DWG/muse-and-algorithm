#!/usr/bin/env node
// 本地开发服务入口：只管理本次工作区创建的子进程，不按端口或进程名批量结束进程。
import { spawn } from 'node:child_process'
import { createHash, randomBytes, timingSafeEqual } from 'node:crypto'
import { createServer as createHTTPServer } from 'node:http'
import { createServer as createTCPServer } from 'node:net'
import { promises as fs, openSync, closeSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const root = path.dirname(fileURLToPath(import.meta.url))
const runtime = path.join(root, '.runtime', 'cli')
const statePath = path.join(runtime, 'state.json')
const logsDir = path.join(runtime, 'logs')
const windows = process.platform === 'win32'
const delay = (ms) => new Promise((resolve) => setTimeout(resolve, ms))
const executable = (name) => path.join(runtime, 'bin', name + (windows ? '.exe' : ''))
const preparingChildren = new Set()
let preparationCancelled = false

function parseArguments(argv) {
  const command = argv[0] && !argv[0].startsWith('-') ? argv.shift() : 'start'
  const options = {}
  for (let index = 0; index < argv.length; index++) {
    const flag = argv[index]
    if (flag === '--help' || flag === '-h') return { command: 'help', options }
    if (flag === '--json') { options.json = true; continue }
    if (flag === '--foreground') { options.foreground = true; continue }
    const names = { '--port': 'port', '--api-port': 'apiPort', '--data-dir': 'dataDir', '--env': 'envPath' }
    if (!names[flag] || !argv[index + 1] || argv[index + 1].startsWith('--')) {
      throw new Error(`无效参数：${flag}。使用 node salon.mjs --help 查看用法。`)
    }
    options[names[flag]] = argv[++index]
  }
  if (!['start', 'stop', 'restart', 'status', 'logs', 'help', '__serve'].includes(command)) {
    throw new Error(`未知命令：${command}`)
  }
  return { command, options }
}

function configuration(options = {}) {
  const config = {
    port: Number(options.port ?? 5173), apiPort: Number(options.apiPort ?? 8080),
    dataDir: path.resolve(root, options.dataDir ?? 'backend/data'),
    envPath: path.resolve(root, options.envPath ?? '.env'),
  }
  for (const port of [config.port, config.apiPort]) {
    if (!Number.isInteger(port) || port < 1024 || port > 65535) throw new Error('端口应为 1024–65535 的整数。')
  }
  if (config.port === config.apiPort) throw new Error('前后端需要使用不同端口。')
  return config
}

async function exists(filename) {
  try { await fs.access(filename); return true } catch (error) {
    if (error.code === 'ENOENT') return false
    throw error
  }
}

async function readState() {
  try { return JSON.parse(await fs.readFile(statePath, 'utf8')) } catch (error) {
    if (error.code === 'ENOENT') return null
    throw new Error('CLI 状态文件不可读取，请检查 .runtime/cli/state.json。')
  }
}

function alive(pid) {
  if (!Number.isInteger(pid) || pid <= 0) return false
  try { process.kill(pid, 0); return true } catch (error) { return error.code === 'EPERM' }
}

async function archiveState(id) {
  const state = await readState()
  if (!state || state.id !== id) return
  // 状态归档到固定的工作区目录，保留停止记录并避免删除文件。
  const archive = path.join(root, '.deletedfiles', 'cli')
  await fs.mkdir(archive, { recursive: true, mode: 0o700 })
  const relative = path.relative(await fs.realpath(root), await fs.realpath(archive))
  if (relative.startsWith('..') || path.isAbsolute(relative)) throw new Error('状态归档目录必须位于当前工作区内。')
  await fs.rename(statePath, path.join(archive, `state.${Date.now()}.${id}.json`))
}

async function writeState(state) {
  const temporary = path.join(runtime, `state.${state.id}.tmp`)
  await fs.writeFile(temporary, JSON.stringify(state, null, 2) + '\n', { mode: 0o600 })
  await fs.rename(temporary, statePath)
}

async function control(state, action) {
  if (!state.controlPort || !state.token) throw new Error('服务仍在准备中，请稍后重试。')
  const response = await fetch(`http://127.0.0.1:${state.controlPort}/${action}`, {
    method: action === 'stop' ? 'POST' : 'GET',
    headers: { Authorization: `Bearer ${state.token}` }, signal: AbortSignal.timeout(3000),
  })
  if (!response.ok) throw new Error('CLI 控制接口不可用。')
  return response.json()
}

async function checkPort(port) {
  await new Promise((resolve, reject) => {
    const server = createTCPServer()
    server.once('error', () => reject(new Error(`端口 ${port} 已被占用，请停止占用服务或指定其他端口。`)))
    server.listen(port, '127.0.0.1', () => server.close(resolve))
  })
}

function run(command, args, cwd, env = process.env) {
  return new Promise((resolve, reject) => {
    if (preparationCancelled) { reject(new Error('启动已取消。')); return }
    const child = spawn(command, args, { cwd, env, stdio: 'inherit', windowsHide: true })
    preparingChildren.add(child)
    child.once('error', (error) => { preparingChildren.delete(child); reject(new Error(`${command} 无法启动：${error.message}`)) })
    child.once('exit', (code) => {
      preparingChildren.delete(child)
      if (code === 0 && !preparationCancelled) resolve()
      else reject(new Error(preparationCancelled ? '启动已取消。' : `${command} 执行失败（${code}）。`))
    })
  })
}

function frontendEnvironment(config) {
  // 前端只接收开发代理地址，剔除当前进程中可能存在的供应商秘密。
  const env = Object.fromEntries(Object.entries(process.env).filter(([key]) => !/^(VITE_|GALLERY_)/.test(key)))
  env.GALLERY_DEV_API_TARGET = `http://127.0.0.1:${config.apiPort}`
  return env
}

async function backendEnvironment(filename) {
  const env = { ...process.env }
  if (!(await exists(filename))) return env
  for (const raw of (await fs.readFile(filename, 'utf8')).replace(/^\uFEFF/, '').split(/\r?\n/)) {
    const line = raw.trim().replace(/^export\s+/, '')
    if (!line || line.startsWith('#')) continue
    const separator = line.indexOf('=')
    if (separator < 1) continue
    const key = line.slice(0, separator).trim()
    let value = line.slice(separator + 1).trim()
    if ((value.startsWith('"') && value.endsWith('"')) || (value.startsWith("'") && value.endsWith("'"))) value = value.slice(1, -1)
    if (env[key] === undefined) env[key] = value
  }
  return env
}

async function prepare(config) {
  const version = process.versions.node.split('.').map(Number)
  if (version[0] < 22 || (version[0] === 22 && version[1] < 12)) throw new Error('需要 Node.js 22.12 或更新版本。')
  await checkPort(config.port)
  await checkPort(config.apiPort)
  await fs.mkdir(path.join(runtime, 'bin'), { recursive: true })
  const backend = path.join(root, 'backend')
  const frontend = path.join(root, 'frontend')
  const env = await backendEnvironment(config.envPath)
  const lock = await fs.readFile(path.join(frontend, 'package-lock.json'))
  const hash = createHash('sha256').update(lock).digest('hex')
  const marker = path.join(runtime, 'frontend-lock.sha256')
  const installed = await exists(path.join(frontend, 'node_modules', 'vite', 'bin', 'vite.js'))
  const previous = await exists(marker) ? (await fs.readFile(marker, 'utf8')).trim() : ''
  if (!installed || hash !== previous) {
    console.log('安装锁定的前端依赖…')
    // npm 自己的入口避免 Windows .cmd 的 shell 转义及工作区空格问题。
    const npmName = windows ? 'npm.cmd' : 'npm'
    const location = (process.env.PATH ?? '').split(path.delimiter)
      .map((directory) => path.join(directory, npmName))
    let npmPath
    for (const filename of location) if (await exists(filename)) { npmPath = filename; break }
    if (!npmPath) throw new Error('找不到 npm，请安装包含 npm 的 Node.js。')
    if (windows) {
      const npmCLI = path.join(path.dirname(npmPath), 'node_modules', 'npm', 'bin', 'npm-cli.js')
      if (!(await exists(npmCLI))) throw new Error('找不到 npm-cli.js，请检查 Node.js/npm 安装。')
      await run(process.execPath, [npmCLI, 'ci', '--no-fund', '--no-audit'], frontend, frontendEnvironment(config))
    } else await run(npmPath, ['ci', '--no-fund', '--no-audit'], frontend, frontendEnvironment(config))
    await fs.writeFile(marker, hash + '\n')
  }
  console.log('构建后端并检查数据库…')
  for (const name of ['server', 'migrate', 'bootstrap']) await run('go', ['build', '-o', executable(name), `./cmd/${name}`], backend)
  const secrets = path.join(config.dataDir, 'secrets.json')
  if (!(await exists(secrets)) && !(env.GALLERY_MASTER_KEY && env.GALLERY_ADMIN_PASSWORD)) {
    await run(executable('bootstrap'), ['-secrets', secrets], backend, env)
  }
  await run(executable('migrate'), ['-db', path.join(config.dataDir, 'gallery.db')], backend, env)
}

async function launch(options) {
  let previous = await readState()
  if (previous && alive(previous.pid)) {
    if (previous.phase === 'ready') { await showStatus(options); return }
    throw new Error('已有 CLI 正在启动或停止，请稍后查看 status。')
  }
  if (previous) await archiveState(previous.id)
  await fs.mkdir(logsDir, { recursive: true, mode: 0o700 })
  const state = { id: randomBytes(12).toString('hex'), pid: process.pid, phase: 'preparing', config: configuration(options) }
  // 排他创建状态文件，阻止两个启动命令同时初始化同一实例。
  await fs.writeFile(statePath, JSON.stringify(state), { flag: 'wx', mode: 0o600 })
  let handedOff = false
  let cancelling
  const cancelPreparation = () => {
    preparationCancelled = true
    cancelling ??= Promise.all([...preparingChildren].map(terminate))
  }
  process.once('SIGINT', cancelPreparation)
  process.once('SIGTERM', cancelPreparation)
  try {
    await prepare(state.config)
    if (preparationCancelled) throw new Error('启动已取消。')
    process.removeListener('SIGINT', cancelPreparation)
    process.removeListener('SIGTERM', cancelPreparation)
    if (options.foreground) {
      console.log('前台运行，按 Ctrl+C 停止前后端。')
      await supervise(state)
      return
    }
    const descriptor = openSync(path.join(logsDir, 'supervisor.log'), 'a', 0o600)
    const supervisor = spawn(process.execPath, [fileURLToPath(import.meta.url), '__serve'], {
      cwd: root, detached: true, stdio: ['ignore', descriptor, descriptor], windowsHide: true,
    })
    closeSync(descriptor)
    await new Promise((resolve, reject) => {
      supervisor.once('spawn', resolve)
      supervisor.once('error', reject)
    })
    supervisor.unref()
    handedOff = true
    const deadline = Date.now() + 45000
    while (Date.now() < deadline) {
      const current = await readState()
      if (!current || current.id !== state.id) throw new Error('服务启动失败，请运行 node salon.mjs logs 查看日志。')
      if (current.phase === 'ready') { await showStatus(options); return }
      await delay(200)
    }
    throw new Error('服务就绪超时，请用 status / logs 检查，也可用 stop 结束本次启动。')
  } finally {
    process.removeListener('SIGINT', cancelPreparation)
    process.removeListener('SIGTERM', cancelPreparation)
    if (cancelling) await cancelling
    if (!handedOff) await archiveState(state.id)
  }
}

async function terminate(child) {
  if (!child.pid || child.exitCode !== null || child.signalCode !== null) return
  if (windows) {
    // Windows 无通用 SIGTERM，按已持有的子进程 PID 结束整棵开发进程树。
    await new Promise((resolve) => {
      const killer = spawn('taskkill.exe', ['/PID', String(child.pid), '/T', '/F'], { windowsHide: true, stdio: 'ignore' })
      killer.once('error', resolve)
      killer.once('exit', resolve)
    })
  } else {
    child.kill('SIGTERM')
    const deadline = Date.now() + 10000
    while (child.exitCode === null && child.signalCode === null && Date.now() < deadline) await delay(100)
    if (child.exitCode === null && child.signalCode === null) child.kill('SIGKILL')
  }
}

async function supervise(state) {
  state.pid = process.pid
  state.phase = 'starting'
  state.token = randomBytes(32).toString('hex')
  const children = []
  const descriptors = []
  let stopping
  let stopped = false
  let stateWrite = Promise.resolve()
  const persist = () => {
    stateWrite = stateWrite.then(() => stopped ? undefined : writeState(state))
    return stateWrite
  }
  let resolveDone
  const done = new Promise((resolve) => { resolveDone = resolve })
  const server = createHTTPServer((request, response) => {
    const provided = Buffer.from(request.headers.authorization ?? '')
    const expected = Buffer.from(`Bearer ${state.token}`)
    if (provided.length !== expected.length || !timingSafeEqual(provided, expected)) { response.writeHead(403).end(); return }
    response.setHeader('Content-Type', 'application/json')
    if (request.method === 'GET' && request.url === '/status') response.end(JSON.stringify(summary(state)))
    else if (request.method === 'POST' && request.url === '/stop') { response.end('{"ok":true}'); void shutdown() }
    else response.writeHead(404).end('{}')
  })
  async function shutdown() {
    if (stopping) return stopping
    stopped = true
    stopping = (async () => {
      await Promise.all(children.map(terminate))
      await new Promise((resolve) => server.close(resolve))
      for (const descriptor of descriptors) closeSync(descriptor)
      await stateWrite.catch(() => {})
      await archiveState(state.id)
      resolveDone()
    })()
    return stopping
  }
  const onSignal = () => void shutdown()
  process.once('SIGINT', onSignal)
  process.once('SIGTERM', onSignal)
  try {
    await new Promise((resolve, reject) => { server.once('error', reject); server.listen(0, '127.0.0.1', resolve) })
    state.controlPort = server.address().port
    await persist()
    const config = state.config
    const commands = [
      ['backend', executable('server'), ['-addr', `127.0.0.1:${config.apiPort}`, '-db', path.join(config.dataDir, 'gallery.db'), '-media', path.join(config.dataDir, 'media'), '-secrets', path.join(config.dataDir, 'secrets.json'), '-env', config.envPath], await backendEnvironment(config.envPath)],
      ['frontend', process.execPath, [path.join(root, 'frontend/node_modules/vite/bin/vite.js'), '--host', '127.0.0.1', '--port', String(config.port), '--strictPort'], frontendEnvironment(config)],
    ]
    if (stopped) return await done
    for (const [name, command, args, env] of commands) {
      const descriptor = openSync(path.join(logsDir, name + '.log'), 'a', 0o600)
      descriptors.push(descriptor)
      const child = spawn(command, args, { cwd: path.join(root, name), env, stdio: ['ignore', descriptor, descriptor], windowsHide: true })
      children.push(child)
      child.once('error', (error) => { console.error(`${name} 启动失败：${error.message}`); void shutdown() })
      child.once('exit', (code) => { if (!stopped) { console.error(`${name} 已退出（${code}），停止配套服务。`); void shutdown() } })
    }
    const deadline = Date.now() + 30000
    while (!stopped && Date.now() < deadline) {
      try {
        const responses = await Promise.all([
          fetch(`http://127.0.0.1:${config.apiPort}/api/health/ready`, { signal: AbortSignal.timeout(1000) }),
          fetch(`http://127.0.0.1:${config.port}/api/health/ready`, { signal: AbortSignal.timeout(1000) }),
        ])
        const bodies = await Promise.all(responses.map((response) => response.json()))
        if (responses.every((response) => response.ok) && bodies.every((body) => body.status === 'ok')) {
          if (stopped) break
          state.phase = 'ready'
          await persist()
          if (stopped) break
          console.log(`服务就绪：http://127.0.0.1:${config.port}`)
          return await done
        }
      } catch { /* Vite 与 Go 启动顺序不同，等待两端及代理均可用。 */ }
      await delay(200)
    }
    if (!stopped) console.error('服务启动超时。')
  } finally {
    await shutdown()
    process.removeListener('SIGINT', onSignal)
    process.removeListener('SIGTERM', onSignal)
  }
}

function summary(state) {
  return { phase: state.phase, pid: state.pid, frontendUrl: `http://127.0.0.1:${state.config.port}`, backendUrl: `http://127.0.0.1:${state.config.apiPort}`, dataDir: state.config.dataDir, logsDir }
}

async function showStatus(options = {}) {
  const state = await readState()
  let value = { phase: 'stopped' }
  if (state && alive(state.pid)) value = state.controlPort ? await control(state, 'status') : { phase: state.phase }
  if (options.json) console.log(JSON.stringify(value))
  else if (value.phase === 'stopped') console.log('服务未运行。')
  else if (value.phase !== 'ready') console.log(`服务状态：${value.phase}`)
  else console.log(`服务已启动\n参与者：${value.frontendUrl}\n管理后台：${value.frontendUrl}/admin\n大屏：${value.frontendUrl}/screen\n后端：${value.backendUrl}\n日志：${value.logsDir}`)
}

async function stop() {
  const state = await readState()
  if (!state) { console.log('服务未运行。'); return null }
  if (!alive(state.pid)) { await archiveState(state.id); console.log('已归档失效的运行状态。'); return state.config }
  await control(state, 'stop')
  const deadline = Date.now() + 15000
  while (Date.now() < deadline) {
    const current = await readState()
    if (!current || current.id !== state.id) { console.log('前后端已停止，数据与日志已保留。'); return state.config }
    await delay(100)
  }
  throw new Error('停止尚未完成，请用 status / logs 检查；未结束其他进程。')
}

async function main() {
  const { command, options } = parseArguments(process.argv.slice(2))
  if (command === 'help') {
    console.log(`缪斯与算法 · 本地开发 CLI\n\nnode salon.mjs start       初始化并后台启动前后端\nnode salon.mjs stop        停止本 CLI 启动的服务\nnode salon.mjs restart     保留配置重启\nnode salon.mjs status      查看状态（支持 --json）\nnode salon.mjs logs        查看最近日志\n\n启动选项：\n  --foreground            前台运行，Ctrl+C 停止\n  --port 5173             前端端口\n  --api-port 8080         后端端口\n  --data-dir backend/data 数据目录，相对项目根目录\n  --env .env              仅后端读取的环境文件\n\n依赖：Node.js >=22.12、npm、Go（自动使用 go.mod 指定工具链）。`)
  } else if (command === 'start') await launch(options)
  else if (command === 'restart') await launch({ ...(await stop() ?? {}), ...options })
  else if (command === 'stop') await stop()
  else if (command === 'status') await showStatus(options)
  else if (command === 'logs') {
    for (const name of ['supervisor', 'backend', 'frontend']) {
      const filename = path.join(logsDir, name + '.log')
      console.log(`\n[${name}] ${filename}`)
      console.log(await exists(filename) ? (await fs.readFile(filename, 'utf8')).trimEnd().split(/\r?\n/).slice(-40).join('\n') : '暂无日志。')
    }
  } else {
    const state = await readState()
    if (!state || state.phase !== 'preparing') throw new Error('内部启动命令需要由 start 调用。')
    await supervise(state)
  }
}

main().catch((error) => { console.error(`启动工具：${error.message}`); process.exitCode = 1 })
