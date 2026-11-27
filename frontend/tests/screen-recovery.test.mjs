import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createRenderer } from 'vue'
import { useScreen } from '../src/realtime/useScreen.ts'

async function flush() {
  for (let index = 0; index < 50; index++) await Promise.resolve()
}

function createClock() {
  let now = 0
  let sequence = 0
  const jobs = new Map()
  const schedule = (callback, delay, repeat) => {
    const id = ++sequence
    jobs.set(id, { at: now + delay, callback, repeat })
    return id
  }
  return {
    now: () => now,
    setTimeout: (callback, delay = 0) => schedule(callback, delay, 0),
    setInterval: (callback, delay) => schedule(callback, delay, delay),
    clearTimeout: (id) => jobs.delete(id),
    clearInterval: (id) => jobs.delete(id),
    async advance(milliseconds) {
      const target = now + milliseconds
      while (true) {
        const due = [...jobs].filter(([, job]) => job.at <= target).sort((left, right) => left[1].at - right[1].at || left[0] - right[0])[0]
        if (!due) break
        const [id, job] = due
        now = job.at
        if (job.repeat) job.at += job.repeat
        else jobs.delete(id)
        job.callback()
        await flush()
      }
      now = target
      await flush()
    },
  }
}

async function scenario(action) {
  const clock = createClock()
  const originals = Object.fromEntries(['window', 'localStorage', 'location', 'WebSocket', 'fetch'].map((key) => [key, globalThis[key]]))
  const originalNow = Date.now
  let online = true
  const activity = { id: 'act', name: '恢复测试', status: 'OPEN', qrUrl: '', stateVersion: 1 }
  const artwork = { id: 'art', activityId: 'act', title: '校园', nickname: '同学', prompt: '校园', status: 'APPROVED', imageUrl: '/image', thumbnailUrl: '/image', stateVersion: 2, displayMode: 'WALL' }
  class Socket {
    static instances = []
    static CONNECTING = 0
    static OPEN = 1
    static CLOSING = 2
    static CLOSED = 3
    readyState = Socket.CONNECTING
    networkBroken = false
    constructor() {
      Socket.instances.push(this)
      Promise.resolve().then(() => {
        if (online) { this.readyState = Socket.OPEN; this.onopen?.() }
        else { this.readyState = Socket.CLOSED; this.onclose?.() }
      })
    }
    close() { this.readyState = Socket.CLOSED; this.onclose?.() }
    send() {}
  }
  globalThis.window = { ...clock, matchMedia: () => ({ matches: false }) }
  globalThis.localStorage = { getItem: (key) => key === 'salon-screen-offline-seconds' ? '5' : null, setItem() {} }
  globalThis.location = { href: 'http://localhost/screen', protocol: 'http:' }
  globalThis.WebSocket = Socket
  Date.now = clock.now
  globalThis.fetch = async (path, options = {}) => {
    if (!online) {
      return new Promise((resolve, reject) => {
        if (options.signal?.aborted) reject(new DOMException('取消', 'AbortError'))
        options.signal?.addEventListener('abort', () => reject(new DOMException('取消', 'AbortError')), { once: true })
      })
    }
    let body
    if (path.startsWith('/api/activities/')) body = activity
    else if (path === '/api/session') body = { csrfToken: 'test-csrf' }
    else if (path.startsWith('/api/screen/fallback')) body = { items: [] }
    else if (path.startsWith('/api/screen/sync')) body = { items: [artwork], events: [], cursor: '1' }
    else if (path.startsWith('/api/artworks/')) body = artwork
    else throw new Error(`未处理的测试请求 ${path}`)
    return new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
  }
  const renderer = createRenderer({
    patchProp() {}, insert() {}, remove() {}, createElement: () => ({}), createText: () => ({}), createComment: () => ({}),
    setText() {}, setElementText() {}, parentNode: () => null, nextSibling: () => null,
  })
  let screen
  const app = renderer.createApp({ setup() { screen = useScreen('act'); return () => null } })
  app.mount({})
  try {
    await flush()
    assert.equal(screen.gallery.items.length, 1)
    await action({
      screen, clock,
      setOnline: (value) => { online = value; if (!value) Socket.instances.forEach((socket) => { socket.networkBroken = true }) },
      publish: (event) => {
        const socket = Socket.instances.at(-1)
        if (online && socket?.readyState === Socket.OPEN && !socket.networkBroken) socket.onmessage?.({ data: JSON.stringify(event) })
      },
    })
  } finally {
    app.unmount()
    await flush()
    Date.now = originalNow
    Object.assign(globalThis, originals)
  }
}

test('5秒离线保护下健康服务持续展示实时作品', async () => {
  await scenario(async ({ screen, clock }) => {
    await clock.advance(6000)
    assert.equal(screen.offlineFallback.value, false)
    await clock.advance(24000)
    assert.equal(screen.offlineFallback.value, false)
    assert.equal(screen.gallery.items.length, 1)
  })
})

test('同步请求挂起时服务恢复后自动重连并持续展示，无需刷新', async () => {
  await scenario(async ({ screen, clock, setOnline, publish }) => {
    setOnline(false)
    void screen.synchronize()
    await flush()
    await clock.advance(16000)
    assert.equal(screen.offlineFallback.value, true)
    assert.equal(screen.gallery.items.length, 0)
    setOnline(true)
    await clock.advance(30000)
    assert.equal(screen.offlineFallback.value, false)
    assert.equal(screen.gallery.items.length, 1)
    publish({ eventId: '2', type: 'artwork:published', activityId: 'act', artworkId: 'new-art', stateVersion: 1, payload: { id: 'new-art', status: 'APPROVED', stateVersion: 1, displayMode: 'WALL' } })
    await flush()
    assert.equal(screen.gallery.items.some((item) => item.id === 'new-art'), true)
    assert.equal(screen.gallery.items.length, 2)
    await clock.advance(30000)
    assert.equal(screen.offlineFallback.value, false)
  })
})

test('手动同步可以替换中断期间挂起的旧请求', async () => {
  await scenario(async ({ screen, clock, setOnline }) => {
    setOnline(false)
    void screen.synchronize()
    await flush()
    await clock.advance(6000)
    setOnline(true)
    await screen.synchronize(true)
    await flush()
    assert.equal(screen.offlineFallback.value, false)
    assert.equal(screen.gallery.items.length, 1)
  })
})
