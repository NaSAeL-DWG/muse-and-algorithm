import { onUnmounted, reactive, ref } from 'vue'
import {
  ApiError,
  api,
  ensureSession,
  errorMessage,
  getActivity,
} from '../api/client.ts'
import type {
  Activity,
  Artwork,
  ListResult,
  PoolImage,
  PublicationEvent,
  ScreenSync,
} from '../api/types'
import { publishedPayload } from '../api/types.ts'
import {
  applyEvent,
  applySnapshot,
  createGallery,
  putOnWall,
  REVEAL_DURATION_MS,
} from './gallery.ts'

export function useScreen(activityId?: string) {
  const activity = ref<Activity | null>(null)
  const gallery = reactive(createGallery())
  const connected = ref(false)
  const offlineFallback = ref(false)
  const fallback = ref<PoolImage[]>([])
  const message = ref('正在连接沙龙…')
  const motion = ref(
    localStorage.getItem('salon-screen-motion')
      ? localStorage.getItem('salon-screen-motion') !== 'off'
      : !window.matchMedia('(prefers-reduced-motion: reduce)').matches,
  )
  const offlineSeconds = ref(
    Number(localStorage.getItem('salon-screen-offline-seconds')) || 30,
  )
  const sound = ref(false)
  let audio: AudioContext | undefined
  let socket: WebSocket | undefined
  let disposed = false
  let syncing = false
  let buffered: PublicationEvent[] = []
  let cursor = ''
  let lastContact = Date.now()
  let reconnectDelay = 1000
  let reconnectTimer: number | undefined
  let revealTimer: number | undefined
  let processing = false
  let starting = false
  let lastSyncAttempt = -Infinity
  let syncSequence = 0
  let syncController: AbortController | undefined
  let connectionTimer: number | undefined
  const requests = new Set<AbortController>()
  const fixedObjectUrls: string[] = []

  async function withDeadline<T>(action: (signal: AbortSignal) => Promise<T>, controller = new AbortController()): Promise<T> {
    requests.add(controller)
    const timeout = Math.min(8000, Math.max(2000, offlineSeconds.value * 600))
    const timer = window.setTimeout(() => controller.abort(), timeout)
    try { return await action(controller.signal) }
    finally { window.clearTimeout(timer); requests.delete(controller) }
  }

  function retireSocket() {
    window.clearTimeout(connectionTimer)
    if (!socket) return
    const old = socket
    socket = undefined
    old.onopen = null; old.onclose = null; old.onerror = null; old.onmessage = null
    old.close()
    connected.value = false
  }

  function scheduleReconnect(delay = reconnectDelay) {
    window.clearTimeout(reconnectTimer)
    reconnectTimer = window.setTimeout(() => { reconnectTimer = undefined; connect() }, delay)
    reconnectDelay = Math.min(reconnectDelay * 2, 10000)
  }

  async function report(artwork: Artwork, mode: 'WALL' | 'REVEAL') {
    try {
      await withDeadline((signal) => api(`/artworks/${encodeURIComponent(artwork.id)}/display`, {
        method: 'POST',
        signal,
        body: { mode, expectedVersion: artwork.stateVersion },
      }))
    } catch {
      /* 版本变化由下一次同步校准；展示前仍会重新查询公开状态。 */
    }
  }

  async function nextReveal() {
    if (disposed || processing || gallery.current || offlineFallback.value)
      return
    const queued = gallery.queue.shift()
    if (!queued) return
    processing = true
    try {
      const current = await withDeadline((signal) => api<Artwork>(`/artworks/${encodeURIComponent(queued.id)}`, { signal }))
      if (disposed || offlineFallback.value || current.status !== 'APPROVED')
        return
      if ((gallery.versions.get(current.id) ?? 0) > current.stateVersion) return
      gallery.current = current
      void report(current, 'REVEAL')
      if (sound.value && audio) {
        const note = audio.createOscillator()
        const gain = audio.createGain()
        note.frequency.value = 523.25
        gain.gain.setValueAtTime(0.025, audio.currentTime)
        gain.gain.exponentialRampToValueAtTime(0.001, audio.currentTime + 0.7)
        note.connect(gain).connect(audio.destination)
        note.start()
        note.stop(audio.currentTime + 0.7)
      }
      revealTimer = window.setTimeout(() => {
        if (gallery.current?.id === current.id) {
          putOnWall(gallery, current)
          gallery.current = null
        }
        void nextReveal()
      }, REVEAL_DURATION_MS)
    } catch {
      /* 已撤展或关闭公开访问的作品直接跳过。 */
    } finally {
      processing = false
      if (!gallery.current) void nextReveal()
    }
  }

  function consume(event: PublicationEvent) {
    if (event.activityId !== activity.value?.id) return
    // HTTP 游标覆盖的事件已经包含在快照中，缓冲的旧发布帧不得重新带回已撤展作品。
    if (
      /^\d+$/.test(cursor) &&
      /^\d+$/.test(event.eventId) &&
      BigInt(event.eventId) <= BigInt(cursor)
    )
      return
    if (event.type === 'activity:hidden') {
      gallery.items = []
      gallery.queue = []
      gallery.current = null
      offlineFallback.value = true
      window.clearTimeout(revealTimer)
      message.value = '这场活动已关闭公开访问'
      return
    }
    const previous = gallery.current?.id
    const outcome = applyEvent(gallery, event)
    if (previous && !gallery.current) window.clearTimeout(revealTimer)
    const artwork = publishedPayload(event)
    if (outcome === 'WALL' && artwork) void report(artwork, 'WALL')
    void nextReveal()
  }

  async function synchronize(forceSnapshot = false) {
    if (!activity.value || disposed) return
    if (syncing && !forceSnapshot) return
    // 强制同步替换旧请求；序号隔离旧响应，避免中断期间的请求永久占据同步状态。
    if (syncing) syncController?.abort()
    const sequence = ++syncSequence
    const controller = new AbortController()
    syncController = controller
    syncing = true
    lastSyncAttempt = Date.now()
    try {
      const query = new URLSearchParams({ activityId: activity.value.id })
      if (cursor && !forceSnapshot && !offlineFallback.value)
        query.set('cursor', cursor)
      const result = await withDeadline((signal) => api<ScreenSync>(`/screen/sync?${query}`, { signal }), controller)
      if (disposed || sequence !== syncSequence) return
      if (result.items) {
        const directToWall = applySnapshot(gallery, result.items)
        for (const artwork of directToWall) void report(artwork, 'WALL')
      }
      for (const event of result.events ?? []) consume(event)
      cursor = result.cursor
      lastContact = Date.now()
      offlineFallback.value = false
      connected.value = socket?.readyState === WebSocket.OPEN
      message.value = connected.value
        ? '与现场同步'
        : '实时连接恢复中，馆藏已同步'
      if (!socket && reconnectTimer === undefined) connect()
      const events = buffered
      buffered = []
      for (const event of events) consume(event)
      void nextReveal()
    } catch (error) {
      if (disposed || sequence !== syncSequence) return
      connected.value = false
      message.value = controller.signal.aborted ? '馆藏同步超时，正在重试' : errorMessage(error)
      if (error instanceof ApiError && error.body.code === 'CURSOR_EXPIRED') {
        cursor = ''
        window.setTimeout(() => {
          void synchronize(true)
        }, 0)
      }
      if (error instanceof ApiError && error.status === 404) {
        gallery.items = []
        gallery.queue = []
        gallery.current = null
        window.clearTimeout(revealTimer)
        offlineFallback.value = true
      }
    } finally {
      if (sequence === syncSequence) { syncing = false; syncController = undefined }
    }
  }

  function connect() {
    if (!activity.value || disposed) return
    if (socket && (socket.readyState === WebSocket.CONNECTING || socket.readyState === WebSocket.OPEN)) return
    const url = new URL('/ws', location.href)
    url.protocol = location.protocol === 'https:' ? 'wss:' : 'ws:'
    url.searchParams.set('activityId', activity.value.id)
    const candidate = new WebSocket(url)
    socket = candidate
    connectionTimer = window.setTimeout(() => {
      if (socket !== candidate || candidate.readyState !== WebSocket.CONNECTING) return
      retireSocket()
      scheduleReconnect()
    }, 5000)
    candidate.onopen = () => {
      if (disposed || socket !== candidate) return
      window.clearTimeout(connectionTimer)
      connected.value = true
      reconnectDelay = 1000
      void synchronize(offlineFallback.value)
    }
    candidate.onmessage = (messageEvent) => {
      if (disposed || socket !== candidate) return
      try {
        const event = JSON.parse(messageEvent.data) as PublicationEvent
        if (!event.eventId) return
        lastContact = Date.now()
        if (syncing) buffered.push(event)
        else consume(event)
      } catch {
        /* 心跳和非业务帧无需进入馆藏事件流。 */
      }
    }
    candidate.onclose = () => {
      if (socket !== candidate) return
      socket = undefined
      window.clearTimeout(connectionTimer)
      connected.value = false
      if (disposed) return
      message.value = '实时连接中断，正在重连'
      scheduleReconnect()
    }
    candidate.onerror = () => candidate.close()
  }

  async function start() {
    if (starting || disposed) return
    starting = true
    try {
      activity.value = await withDeadline((signal) => getActivity(activityId, signal))
      await withDeadline((signal) => ensureSession(signal))
      fallback.value = (
        await withDeadline((signal) => api<ListResult<PoolImage>>(`/screen/fallback?activityId=${encodeURIComponent(activity.value!.id)}`, { signal })).catch(() => ({ items: [] }))
      ).items
      // 本地素材可保存为内存 Blob；远程素材由预先挂载的普通图片元素保留解码结果。
      void Promise.all(
        fallback.value.slice(0, 24).map(async (item) => {
          if (!item.imageUrl || item.mediaMode === 'remote' || activity.value?.mediaMode === 'remote') return
          try {
            const response = await fetch(item.imageUrl, {
              credentials: 'same-origin',
            })
            if (!response.ok || disposed) return
            const blob = await response.blob()
            if (disposed) return
            const url = URL.createObjectURL(blob)
            fixedObjectUrls.push(url)
            item.imageUrl = url
            item.thumbnailUrl = url
          } catch {
            /* 未就绪的固定图保留原地址，其他已加载素材照常展示。 */
          }
        }),
      )
      connect()
      await synchronize(true)
    } catch (error) {
      message.value = errorMessage(error)
    } finally {
      starting = false
    }
  }

  function toggleMotion() {
    motion.value = !motion.value
    localStorage.setItem('salon-screen-motion', motion.value ? 'on' : 'off')
  }
  function setOfflineTimeout() {
    offlineSeconds.value = Math.max(
      5,
      Math.min(300, Number(offlineSeconds.value) || 30),
    )
    localStorage.setItem(
      'salon-screen-offline-seconds',
      String(offlineSeconds.value),
    )
  }
  async function toggleSound() {
    sound.value = !sound.value
    if (sound.value) {
      audio ??= new AudioContext()
      await audio.resume()
    }
  }
  const calibrationTimer = window.setInterval(() => {
    const pollInterval = Math.max(1000, Math.min(5000, offlineSeconds.value * 1000 / 3))
    if (Date.now() - lastSyncAttempt < pollInterval) return
    if (!activity.value) void start()
    else void synchronize()
  }, 1000)
  const offlineTimer = window.setInterval(() => {
    if (
      Date.now() - lastContact < offlineSeconds.value * 1000 ||
      offlineFallback.value
    )
      return
    // 持续失联后清空已加载的实时作品，固定内容只来自事先检查的本地图库。
    offlineFallback.value = true
    gallery.items = []
    gallery.queue = []
    gallery.current = null
    window.clearTimeout(revealTimer)
    message.value = '离线展示 · 实时作品已暂停'
    // 浏览器不会向页面暴露协议级 ping/pong；失联保护触发时主动回收可能半开的连接。
    retireSocket()
    scheduleReconnect(0)
  }, 1000)
  onUnmounted(() => {
    disposed = true
    retireSocket()
    for (const controller of requests) controller.abort()
    window.clearTimeout(reconnectTimer)
    window.clearTimeout(revealTimer)
    window.clearInterval(calibrationTimer)
    window.clearInterval(offlineTimer)
    void audio?.close()
    for (const url of fixedObjectUrls) URL.revokeObjectURL(url)
  })
  void start()
  return {
    activity,
    gallery,
    connected,
    offlineFallback,
    fallback,
    message,
    motion,
    sound,
    toggleMotion,
    offlineSeconds,
    setOfflineTimeout,
    toggleSound,
    synchronize,
  }
}
