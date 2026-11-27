<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, onUnmounted, ref, watch } from 'vue'
import type { Activity, Artwork, MediaLinks, RemotePoster } from '../api/types'
import { ApiError, api, ensureSession, errorMessage } from '../api/client'
import MediaImage from './MediaImage.vue'

const props = defineProps<{ artwork: Artwork; activity: Activity }>()
const emit = defineEmits<{ close: [] }>()
const dialog = ref<HTMLElement | null>(null)
const previousFocus = document.activeElement
const previousOverflow = document.body.style.overflow
onMounted(() => {
  document.body.style.overflow = 'hidden'
  dialog.value?.focus()
  if (remote.value) {
    void refreshOriginal()
    void requestRemotePoster('GET', false)
  }
})
onBeforeUnmount(stopRequests)
onUnmounted(() => {
  document.body.style.overflow = previousOverflow
  if (previousFocus instanceof HTMLElement) previousFocus.focus()
  if (posterUrl.value.startsWith('blob:')) URL.revokeObjectURL(posterUrl.value)
})
function handleKey(event: KeyboardEvent) {
  if (event.key === 'Escape') close()
  if (event.key !== 'Tab') return
  const controls = dialog.value?.querySelectorAll<HTMLElement>(
    'button:not(:disabled), a[href], input, [tabindex="0"]',
  )
  if (!controls?.length) return
  const first = controls[0]!
  const last = controls[controls.length - 1]!
  if (
    event.shiftKey &&
    (document.activeElement === first ||
      document.activeElement === dialog.value)
  ) {
    event.preventDefault()
    last.focus()
  } else if (!event.shiftKey && document.activeElement === last) {
    event.preventDefault()
    first.focus()
  }
}
const busy = ref(false)
const error = ref('')
const posterUrl = ref('')
const posterSave = ref<HTMLAnchorElement | null>(null)
const remote = computed(() => props.artwork.mediaMode === 'remote')
const originalUrl = ref('')
const originalExpires = ref(0)
const originalBusy = ref(false)
const notice = ref('')
const remoteStatus = ref<RemotePoster['status'] | 'IDLE'>('IDLE')
let posterRequested = false
let disposed = false
let version = 0
let posterExpires = 0
let posterRequest: AbortController | undefined
let originalRequest: AbortController | undefined
let posterTimer: ReturnType<typeof setTimeout> | undefined

function stopRequests() {
  disposed = true
  version += 1
  posterRequest?.abort()
  originalRequest?.abort()
  if (posterTimer !== undefined) clearTimeout(posterTimer)
}

function close() {
  stopRequests()
  emit('close')
}

watch(() => [props.artwork.status, props.activity.publicVisible], () => {
  if (props.artwork.status !== 'APPROVED' || !props.activity.publicVisible) close()
})

function authorizedURL(value: string | undefined): string {
  if (!value) throw new Error('下载链接尚未就绪。')
  const parsed = new URL(value, location.href)
  if (!['http:', 'https:'].includes(parsed.protocol) || parsed.username || parsed.password) {
    throw new Error('下载链接格式无效。')
  }
  return parsed.href
}

async function refreshOriginal() {
  if (disposed || originalBusy.value) return
  originalBusy.value = true
  const controller = new AbortController()
  originalRequest = controller
  try {
    const links = await api<MediaLinks>(`/artworks/${encodeURIComponent(props.artwork.id)}/links`, {
      signal: AbortSignal.any([controller.signal, AbortSignal.timeout(15000)]),
    })
    if (disposed || controller.signal.aborted) return
    const expires = Date.parse(links.expiresAt)
    if (!Number.isFinite(expires) || expires - Date.now() < 5000) throw new Error('原图链接已过期，请刷新授权。')
    originalUrl.value = authorizedURL(links.urls.original)
    originalExpires.value = expires
  } catch (cause) {
    if (disposed || controller.signal.aborted) return
    if (cause instanceof ApiError && cause.status === 404) close()
    else error.value = `原图授权暂不可用：${errorMessage(cause)}`
  } finally {
    if (originalRequest === controller) originalBusy.value = false
  }
}

async function openOriginal(event: MouseEvent) {
  if (!remote.value) return
  if (disposed) { event.preventDefault(); return }
  if (originalBusy.value) { event.preventDefault(); return }
  if (!originalUrl.value || originalExpires.value - Date.now() < 5000) {
    event.preventDefault()
    await refreshOriginal()
    if (!disposed && originalExpires.value - Date.now() >= 5000) notice.value = '原图链接已刷新，请再次点击打开原图。'
    return
  }
  notice.value = '已打开原图链接，请在存储页面保存。'
}

function posterFailure(code?: string): string {
  if (code === 'POSTER_FONT_UNAVAILABLE') return '国内海报字体尚未就绪，请联系现场管理员。'
  return '国内海报暂时未能完成，可重试同一次海报制作。'
}

async function requestRemotePoster(method: 'GET' | 'POST', continuePolling = true) {
  if (disposed || busy.value) return
  if (posterTimer !== undefined) clearTimeout(posterTimer)
  const sequence = ++version
  const controller = new AbortController()
  posterRequest = controller
  busy.value = true
  error.value = ''
  try {
    if (method === 'POST') {
      posterRequested = true
      await ensureSession(controller.signal)
    }
    if (disposed || controller.signal.aborted) return
    const result = await api<RemotePoster>(`/artworks/${encodeURIComponent(props.artwork.id)}/poster`, {
      method,
      body: method === 'POST' ? {} : undefined,
      signal: AbortSignal.any([controller.signal, AbortSignal.timeout(15000)]),
    })
    if (disposed || sequence !== version) return
    remoteStatus.value = result.status
    if (result.status === 'READY') {
      const expires = Date.parse(result.expiresAt ?? '')
      if (!Number.isFinite(expires) || expires - Date.now() < 5000) throw new Error('海报授权已过期，请刷新海报链接。')
      posterUrl.value = authorizedURL(result.url)
      posterExpires = expires
      notice.value = '国内海报已装裱完成，点击保存海报打开下载链接。'
      const ttl = expires - Date.now()
      posterTimer = setTimeout(() => void requestRemotePoster('GET'), Math.max(1000, ttl - Math.min(30000, ttl / 5)))
    } else if (result.status === 'PENDING') {
      if (posterRequested && continuePolling) {
        notice.value = '国内节点正在装裱海报，请稍候…'
        posterTimer = setTimeout(() => void requestRemotePoster('GET'), 1500)
      }
    } else if (result.status === 'ERROR') {
      posterUrl.value = ''
      error.value = posterFailure(result.errorCode)
      notice.value = ''
    } else throw new Error('海报服务返回了无效状态。')
  } catch (cause) {
    if (disposed || controller.signal.aborted || sequence !== version) return
    if (cause instanceof ApiError && cause.status === 404) { close(); return }
    remoteStatus.value = 'ERROR'
    posterUrl.value = ''
    error.value = `海报查询已暂停：${errorMessage(cause)} 请点击重试本次海报。`
    notice.value = ''
  } finally {
    if (!disposed && sequence === version) busy.value = false
  }
}

async function createPoster() {
  if (busy.value || disposed) return
  if (remote.value) await requestRemotePoster('POST')
  else await createLocalPoster()
}

async function openPoster(event: MouseEvent) {
  if (!remote.value) return
  if (disposed) { event.preventDefault(); return }
  if (posterExpires - Date.now() < 5000) {
    event.preventDefault()
    await requestRemotePoster('GET')
    if (!disposed && posterUrl.value) notice.value = '海报链接已刷新，请再次点击保存海报。'
  } else notice.value = '已打开海报链接，请在存储页面保存。'
}

async function loadImage(url: string): Promise<HTMLImageElement> {
  const img = new Image()
  img.referrerPolicy = 'no-referrer'
  img.src = url
  await img.decode()
  return img
}

function wrapLines(
  ctx: CanvasRenderingContext2D,
  value: string,
  maxWidth: number,
): string[] {
  const lines: string[] = []
  let line = ''
  for (const character of Array.from(value)) {
    if (
      character === '\n' ||
      (line && ctx.measureText(line + character).width > maxWidth)
    ) {
      lines.push(line)
      line = character === '\n' ? '' : character
    } else {
      line += character
    }
  }
  if (line || !lines.length) lines.push(line)
  return lines
}

async function createLocalPoster() {
  busy.value = true
  error.value = ''
  try {
    // 字体与图像全部就绪后再绘制，避免保存出空白图片或字体替代的海报。
    await document.fonts.ready
    await document.fonts.load(
      '28px "Noto Serif SC"',
      `${props.artwork.title}${props.artwork.prompt}${props.artwork.nickname}${props.activity.name}馆藏灵感盲盒题跋来自你的想象扫码了解我们`,
    )
    await document.fonts.load('28px "Bodoni Moda"', 'MUSE & ALGORITHM')
    if (!props.artwork.imageUrl) throw new Error('当前作品暂不可访问。')
    const image = await loadImage(props.artwork.imageUrl)
    const qr = props.activity.qrUrl
      ? await loadImage(
          `/api/activities/${encodeURIComponent(props.activity.id)}/qr`,
        )
      : null
    const canvas = document.createElement('canvas')
    canvas.width = 1080
    const ctx = canvas.getContext('2d')!
    const imageWidth = Math.min(
      936,
      (1800 * image.naturalWidth) / image.naturalHeight,
    )
    const imageHeight = Math.round(
      (imageWidth * image.naturalHeight) / image.naturalWidth,
    )
    ctx.font = '46px "Noto Serif SC"'
    const titleLines = wrapLines(ctx, props.artwork.title, 936)
    // 短尾行适当均衡字数，保留完整题名，避免最后一两个字孤立成行。
    if (titleLines.length > 1 && Array.from(titleLines.at(-1)!).length <= 4) {
      const previous = Array.from(titleLines.at(-2)!)
      const last = Array.from(titleLines.at(-1)!)
      const split = Math.ceil((previous.length + last.length) / 2)
      titleLines.splice(
        -2,
        2,
        previous.slice(0, split).join(''),
        [...previous.slice(split), ...last].join(''),
      )
    }
    ctx.font = '20px system-ui, sans-serif'
    const collectionLines = wrapLines(ctx, `馆藏编号 ${props.artwork.id}`, 936)
    ctx.font = '28px "Noto Serif SC"'
    const promptLines = wrapLines(ctx, props.artwork.prompt, 936)
    ctx.font = '24px "Noto Serif SC"'
    const activityLines = wrapLines(ctx, props.activity.name, qr ? 700 : 936)
    const titleY = 180
    const imageY = titleY + titleLines.length * 64 + 22
    const collectionY = imageY + imageHeight + 56
    const nicknameY = collectionY + collectionLines.length * 32 + 20
    const promptY = nicknameY + 68
    const footerY = promptY + promptLines.length * 48 + 30
    const footerTextHeight =
      activityLines.length * 40 + (props.artwork.source === 'FALLBACK' ? 50 : 0)
    canvas.height = Math.ceil(
      footerY + Math.max(footerTextHeight, qr ? 244 : 0) + 72,
    )
    function drawBlock(
      lines: string[],
      x: number,
      y: number,
      lineHeight: number,
    ) {
      lines.forEach((line, index) =>
        ctx.fillText(line, x, y + index * lineHeight),
      )
    }
    ctx.fillStyle = '#FCFBF9'
    ctx.fillRect(0, 0, canvas.width, canvas.height)
    ctx.strokeStyle = '#C5A059'
    ctx.strokeRect(30, 30, canvas.width - 60, canvas.height - 60)
    ctx.fillStyle = '#856832'
    ctx.font = '28px "Bodoni Moda"'
    ctx.fillText('MUSE & ALGORITHM', 72, 105)
    ctx.fillStyle = '#262320'
    ctx.font = '46px "Noto Serif SC"'
    drawBlock(titleLines, 72, titleY, 64)
    ctx.drawImage(
      image,
      (1080 - imageWidth) / 2,
      imageY,
      imageWidth,
      imageHeight,
    )
    ctx.font = '20px system-ui, sans-serif'
    drawBlock(collectionLines, 72, collectionY, 32)
    ctx.font = '30px "Noto Serif SC"'
    ctx.fillText(`署名 · ${props.artwork.nickname}`, 72, nicknameY)
    ctx.fillStyle = '#7D756D'
    ctx.font = '28px "Noto Serif SC"'
    drawBlock(promptLines, 72, promptY, 48)
    ctx.font = '24px "Noto Serif SC"'
    drawBlock(activityLines, 72, footerY, 40)
    if (props.artwork.source === 'FALLBACK')
      ctx.fillText(
        '灵感盲盒 · 题跋来自你的想象',
        72,
        footerY + activityLines.length * 40 + 10,
      )
    if (qr) {
      ctx.fillStyle = '#fff'
      ctx.fillRect(792, footerY - 24, 216, 216)
      ctx.drawImage(qr, 812, footerY - 4, 176, 176)
      ctx.fillStyle = '#7D756D'
      ctx.font = '18px "Noto Serif SC"'
      ctx.fillText('扫码了解我们', 838, footerY + 220)
    }
    const blob = await new Promise<Blob>((resolve, reject) =>
      canvas.toBlob(
        (value) =>
          value
            ? resolve(value)
            : reject(new Error('海报编码暂未完成，请重试。')),
        'image/png',
      ),
    )
    if (disposed) return
    posterUrl.value = URL.createObjectURL(blob)
    await nextTick()
    // 生成按钮替换为下载链接后，承接丢失的焦点，继续支持键盘操作。
    if (document.activeElement === document.body) posterSave.value?.focus()
  } catch (cause) {
    error.value = `海报暂未生成：${errorMessage(cause)} 请确认作品和招新二维码图片可以正常访问。`
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="dialog-backdrop" @click.self="close">
    <section
      class="poster-dialog"
      ref="dialog"
      tabindex="-1"
      @keydown="handleKey"
      role="dialog"
      aria-modal="true"
      aria-labelledby="poster-title"
    >
      <button
        class="dialog-close"
        type="button"
        aria-label="关闭作品"
        @click="close"
      >
        ×
      </button>
      <p class="eyebrow">YOUR PIECE OF IMAGINATION</p>
      <h2 id="poster-title">{{ artwork.title }}</h2>
      <MediaImage
        class="poster-preview"
        :src="posterUrl || artwork.imageUrl"
        :alt="`${artwork.title}，${artwork.nickname}的作品`"
      />
      <p>{{ artwork.prompt }}</p>
      <p v-if="artwork.source === 'FALLBACK'" class="notice">
        灵感盲盒：画面来自预先检查的图库，你的文字成为本次创作的题跋。
      </p>
      <p v-if="error" class="feedback error" role="alert" data-testid="poster-error" :data-status="remoteStatus">{{ error }}</p>
      <p v-if="notice" class="notice" role="status" data-testid="poster-status" :data-status="remoteStatus">{{ notice }}</p>
      <div class="poster-actions">
        <a
          class="poster-action"
          :href="remote ? originalUrl || artwork.originalUrl : artwork.originalUrl || artwork.imageUrl"
          :download="remote ? undefined : `缪斯与算法-作品-${artwork.id}`"
          :target="remote ? '_blank' : undefined"
          rel="noopener noreferrer"
          referrerpolicy="no-referrer"
          data-testid="download-original"
          :aria-disabled="originalBusy"
          @click="openOriginal"
          >保存作品图</a
        >
        <button
          v-if="!posterUrl"
          class="poster-action"
          type="button"
          :disabled="busy || (remote && remoteStatus === 'PENDING' && posterRequested)"
          data-testid="generate-poster"
          @click="createPoster"
        >
          {{ busy ? '正在装裱海报…' : remoteStatus === 'ERROR' ? '重试本次海报' : '制作收藏海报' }}
        </button>
        <a
          v-else
          ref="posterSave"
          class="poster-action"
          :href="posterUrl"
          :download="remote ? undefined : `缪斯与算法-${artwork.id}.png`"
          :target="remote ? '_blank' : undefined"
          rel="noopener noreferrer"
          referrerpolicy="no-referrer"
          data-testid="poster-ready-link"
          @click="openPoster"
          >保存海报</a
        >
      </div>
      <p v-if="posterUrl" class="notice">手机浏览器也可长按上方海报保存。</p>
    </section>
  </div>
</template>
