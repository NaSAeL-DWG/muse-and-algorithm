<script setup lang="ts">
import { computed, nextTick, onUnmounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import {
  ApiError,
  api,
  ensureSession,
  errorMessage,
  getActivity,
} from '../api/client'
import {
  displayLabel,
  jobFinished,
  jobLabel,
  type Activity,
  type Artwork,
  type CaptchaConfig,
  type CaptchaProof,
  type GenerationAccepted,
  type Job,
  type ListResult,
  type Style,
} from '../api/types'
import ArtworkCard from '../components/ArtworkCard.vue'
import PosterDialog from '../components/PosterDialog.vue'
import MediaImage from '../components/MediaImage.vue'
import SalonDecoration from '../components/SalonDecoration.vue'
import SalonSpecimen from '../components/SalonSpecimen.vue'
import LegalLinks from '../components/LegalLinks.vue'
import { usePageFeedback } from '../composables/usePageFeedback'
import { requestCaptcha } from '../security/captcha'

const route = useRoute()
const requestedId = computed(() =>
  typeof route.params.activityId === 'string'
    ? route.params.activityId
    : undefined,
)
const activity = ref<Activity | null>(null)
const state = ref<'loading' | 'ready' | 'empty' | 'error'>('loading')
const slowLoading = ref(false)
const generationStatus = ref<HTMLElement | null>(null)
// 每轮入口加载独立计时，完成、重试或离开页面时清理旧计时器。
watch(state, (value, _previous, onCleanup) => {
  slowLoading.value = false
  if (value !== 'loading') return
  const timeout = window.setTimeout(() => { slowLoading.value = true }, 10000)
  onCleanup(() => window.clearTimeout(timeout))
}, { immediate: true })
const styles = ref<Style[]>([])
const artworks = ref<Artwork[]>([])
const jobs = ref<Job[]>([])
const nickname = ref(localStorage.getItem('salon-nickname') ?? '')
const prompt = ref('')
const styleId = ref('')
const sending = ref(false)
const verifying = ref(false)
const acceptedGeneration = ref<(GenerationAccepted & { activityId: string }) | null>(null)
const {
  actionError: feedback,
  pollingError,
  message: visibleFeedback,
  poll,
  reset: resetFeedback,
} = usePageFeedback()
const nextCursor = ref<string>()
const jobsCursor = ref<string>()
const loadingMore = ref(false)
const selected = ref<Artwork | null>(null)
const historyOpen = ref(false)
const activeJob = computed(() => jobs.value.find((job) => !jobFinished(job)))
const activityJobs = computed(() =>
  jobs.value.filter((job) => job.activityId === activity.value?.id),
)
const latestJob = computed(() => activityJobs.value[0])
const acceptedNotice = computed(() =>
  acceptedGeneration.value?.activityId === activity.value?.id &&
  !activityJobs.value.some((job) => job.id === acceptedGeneration.value?.jobId)
    ? acceptedGeneration.value?.notice
    : undefined,
)
const canCreate = computed(() => activity.value?.status === 'OPEN')
let pending: AbortController | undefined
let submissionController: AbortController | undefined
let verifiedSubmission: { key: string; proof: CaptchaProof } | undefined
let polling = false

function cancelSubmission() {
  submissionController?.abort()
  submissionController = undefined
  verifiedSubmission = undefined
  sending.value = false
  verifying.value = false
}

async function loadActivity() {
  cancelSubmission()
  pending?.abort()
  const controller = new AbortController()
  pending = controller
  state.value = 'loading'
  selected.value = null
  acceptedGeneration.value = null
  resetFeedback()
  try {
    const current = await getActivity(requestedId.value, controller.signal)
    const [styleList, gallery] = await Promise.all([
      api<ListResult<Style>>(
        `/styles?activityId=${encodeURIComponent(current.id)}`,
        { signal: controller.signal },
      ),
      api<ListResult<Artwork>>(
        `/artworks?activityId=${encodeURIComponent(current.id)}`,
        { signal: controller.signal },
      ),
    ])
    if (controller.signal.aborted) return
    activity.value = current
    styles.value = styleList.items.filter((style) => style.enabled)
    styleId.value = styles.value[0]?.id ?? ''
    artworks.value = gallery.items
    nextCursor.value = gallery.nextCursor
    state.value = 'ready'
    await ensureSession()
    await refreshJobs()
  } catch (error) {
    if (controller.signal.aborted) return
    if (state.value === 'ready') pollingError.value = errorMessage(error)
    else {
      state.value =
        error instanceof ApiError && error.status === 404 ? 'empty' : 'error'
      feedback.value = errorMessage(error)
    }
  }
}

async function refreshJobs() {
  if (polling) return
  polling = true
  try {
    await poll(async () => {
      const activityId = activity.value?.id
      const [global, history] = await Promise.all([
        api<ListResult<Job>>('/generations'),
        api<ListResult<Job>>(
          `/generations?activityId=${encodeURIComponent(activityId ?? '')}`,
        ),
      ])
      if (activity.value?.id !== activityId) return
      const merged = new Map(
        [...global.items, ...history.items].map((job) => [job.id, job]),
      )
      const result = {
        items: [...merged.values()],
        nextCursor: history.nextCursor,
      }
      const previous = jobs.value
      const latestIds = new Set(result.items.map((job) => job.id))
      jobs.value = [
        ...result.items,
        ...previous.filter((job) => !latestIds.has(job.id)),
      ]
      if (previous.filter((job) => job.activityId === activityId).length <= 50)
        jobsCursor.value = result.nextCursor
      // 发布后重新读取公开馆藏，图片是否可见始终由服务器的当前状态决定。
      const newlyPublished = result.items.some(
        (job) =>
          job.artwork?.status === 'APPROVED' &&
          previous.find((old) => old.id === job.id)?.artwork?.status !==
            'APPROVED',
      )
      if (newlyPublished && activity.value) await refreshGallery()
    })
  } finally {
    polling = false
  }
}

async function refreshGallery() {
  if (!activity.value) return
  const id = activity.value.id
  const [current, availableStyles] = await Promise.all([
    getActivity(id, new AbortController().signal),
    api<ListResult<Style>>(`/styles?activityId=${encodeURIComponent(id)}`),
  ])
  if (activity.value?.id !== id) return
  activity.value = current
  styles.value = availableStyles.items.filter((style) => style.enabled)
  if (!styles.value.some((style) => style.id === styleId.value))
    styleId.value = styles.value[0]?.id ?? ''
  const wanted = Math.max(50, artworks.value.length)
  const visible: Artwork[] = []
  let cursor: string | undefined
  do {
    const query = new URLSearchParams({ activityId: id })
    if (cursor) query.set('cursor', cursor)
    const result = await api<ListResult<Artwork>>(`/artworks?${query}`)
    visible.push(...result.items)
    cursor = result.nextCursor
  } while (cursor && visible.length < wanted)
  if (activity.value?.id !== id) return
  artworks.value = visible
  nextCursor.value = cursor
  const selectedId = selected.value?.id
  const selectedArtwork = visible.find((item) => item.id === selectedId)
  if (selectedArtwork) selected.value = selectedArtwork
  else if (selectedId) {
    try {
      const currentArtwork = await api<Artwork>(
        `/artworks/${encodeURIComponent(selectedId)}`,
      )
      if (selected.value?.id === selectedId) selected.value = currentArtwork
    } catch {
      if (selected.value?.id === selectedId) selected.value = null
    }
  }
}

async function loadMoreJobs() {
  if (!jobsCursor.value) return
  try {
    const result = await api<ListResult<Job>>(
      `/generations?activityId=${encodeURIComponent(activity.value?.id ?? '')}&cursor=${encodeURIComponent(jobsCursor.value)}`,
    )
    const seen = new Set(jobs.value.map((job) => job.id))
    jobs.value.push(...result.items.filter((job) => !seen.has(job.id)))
    jobsCursor.value = result.nextCursor
  } catch (error) {
    feedback.value = errorMessage(error)
  }
}

async function loadMore() {
  if (!activity.value || !nextCursor.value) return
  loadingMore.value = true
  try {
    const result = await api<ListResult<Artwork>>(
      `/artworks?activityId=${encodeURIComponent(activity.value.id)}&cursor=${encodeURIComponent(nextCursor.value)}`,
    )
    const seen = new Set(artworks.value.map((item) => item.id))
    artworks.value.push(...result.items.filter((item) => !seen.has(item.id)))
    nextCursor.value = result.nextCursor
  } catch (error) {
    feedback.value = errorMessage(error)
  } finally {
    loadingMore.value = false
  }
}

async function submit() {
  if (!activity.value || !canCreate.value || sending.value || activeJob.value)
    return
  feedback.value = ''
  if (!nickname.value.trim() || Array.from(nickname.value.trim()).length > 8) {
    feedback.value = '请填写 1 至 8 个字的署名。'
    return
  }
  if (!prompt.value.trim() || !styleId.value) {
    feedback.value = '请写下你的想象，并选择一种画风。'
    return
  }
  if (Array.from(prompt.value.trim()).length > 2000) {
    feedback.value = '请把画面描述控制在 2000 个字以内。'
    return
  }
  sending.value = true
  const controller = new AbortController()
  submissionController = controller
  const body = {
    activityId: activity.value.id,
    nickname: nickname.value.trim(),
    prompt: prompt.value.trim(),
    styleId: styleId.value,
  }
  const serialized = JSON.stringify(body)
  // 请求结果不确定时保留相同幂等键，重试同一内容不会重复绘图。
  const stored = sessionStorage.getItem('salon-submission')
  let submission: { content: string; key: string } | undefined
  try {
    submission = stored ? JSON.parse(stored) : undefined
  } catch {
    /* 已失效的本地草稿由本次提交覆盖。 */
  }
  if (submission?.content !== serialized)
    submission = { content: serialized, key: crypto.randomUUID() }
  sessionStorage.setItem('salon-submission', JSON.stringify(submission))
  const businessKey = submission!.key
  if (verifiedSubmission?.key !== businessKey) verifiedSubmission = undefined
  const isCurrent = () => submissionController === controller && !controller.signal.aborted
  let requestSent = false
  try {
    // 等待提交状态渲染后再定位；轮询更新进度时不重复打断用户滚动。
    await nextTick()
    if (!isCurrent()) return
    generationStatus.value?.scrollIntoView({
      behavior: window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 'instant' : 'smooth',
      block: 'start',
    })
    await ensureSession(controller.signal)
    if (!isCurrent()) return
    const captchaConfig = await api<CaptchaConfig>('/captcha/config', { signal: controller.signal })
    if (!isCurrent()) return
    if (typeof captchaConfig.enabled !== 'boolean' || (captchaConfig.enabled && !captchaConfig.appId?.trim())) {
      throw new Error('安全验证暂时无法使用，请稍后再试或联系现场工作人员。')
    }
    let captcha: CaptchaProof | undefined
    if (captchaConfig.enabled) {
      captcha = verifiedSubmission?.proof
      if (!captcha) {
        verifying.value = true
        const proof = await requestCaptcha(captchaConfig, controller.signal)
        if (!isCurrent() || !proof) return
        captcha = proof
        verifiedSubmission = { key: businessKey, proof }
        verifying.value = false
      }
    }
    if (!isCurrent() || !canCreate.value || activeJob.value) return
    requestSent = true
    const accepted = await api<GenerationAccepted>('/generations', {
      method: 'POST',
      body: { ...body, ...(captcha ? { captcha } : {}) },
      idempotencyKey: businessKey,
      signal: controller.signal,
    })
    if (!isCurrent()) return
    // 先显示提交时的回退提示；任务读取恢复后使用同一任务的持久提示。
    acceptedGeneration.value = { ...accepted, activityId: body.activityId }
    sessionStorage.removeItem('salon-submission')
    verifiedSubmission = undefined
    localStorage.setItem('salon-nickname', body.nickname)
    await refreshJobs()
    if (isCurrent()) prompt.value = ''
  } catch (error) {
    if (!isCurrent()) return
    if (error instanceof ApiError && (requestSent || ['CAPTCHA_REQUIRED', 'CAPTCHA_INVALID', 'CAPTCHA_UNAVAILABLE', 'CAPTCHA_CONFIG_CHANGED', 'CAPTCHA_REPLAYED'].includes(error.body.code))) {
      // 服务端明确未受理时使用新挑战；网络结果不确定时保留凭证用于幂等恢复。
      verifiedSubmission = undefined
    }
    feedback.value = errorMessage(error)
    if (error instanceof ApiError && error.body.code === 'CAPTCHA_CONFIG_CHANGED') {
      // 更新配置后由下一次点击发起新挑战，表单和业务幂等键继续保留。
      try { await api<CaptchaConfig>('/captcha/config', { signal: controller.signal }) }
      catch { /* 下次提交继续读取最新配置。 */ }
      feedback.value = '安全验证配置已更新，请再次提交并完成验证。你的创作内容已保留。'
    }
    if (requestSent) await refreshJobs()
  } finally {
    if (submissionController === controller) {
      submissionController = undefined
      sending.value = false
      verifying.value = false
    }
  }
}

async function openArtwork(artwork: Artwork) {
  try {
    selected.value = await api<Artwork>(
      `/artworks/${encodeURIComponent(artwork.id)}`,
    )
  } catch (error) {
    feedback.value = errorMessage(error)
    await refreshGallery()
  }
}

function revise(job: Job) {
  nickname.value = job.nickname
  prompt.value = job.prompt
  if (styles.value.some((style) => style.id === job.styleId))
    styleId.value = job.styleId
  document.getElementById('prompt')?.focus()
}

function quotaNotice(job: Job) {
  return job.notice || (acceptedGeneration.value?.jobId === job.id ? acceptedGeneration.value.notice : undefined)
}

function activateArtwork(element: Element) {
  if (element instanceof HTMLElement) element.inert = false
  element.removeAttribute('aria-hidden')
}

function retireArtwork(element: Element) {
  // 退场中的作品停止交互；撤展时先隐藏图片与题名，再淡出空画框。
  if (element instanceof HTMLElement) element.inert = true
  element.setAttribute('aria-hidden', 'true')
}

watch(requestedId, loadActivity, { immediate: true })
const timer = window.setInterval(() => {
  if (state.value !== 'ready' || document.hidden) return
  void refreshJobs()
}, 4000)
const galleryTimer = window.setInterval(() => {
  if (state.value !== 'ready' || document.hidden) return
  void refreshGallery().catch((error) => {
    if (error instanceof ApiError && error.status === 404) {
      state.value = 'empty'
      artworks.value = []
      selected.value = null
    }
  })
}, 15000)
onUnmounted(() => {
  cancelSubmission()
  pending?.abort()
  window.clearInterval(timer)
  window.clearInterval(galleryTimer)
})
</script>

<template>
  <div class="salon-page">
    <SalonDecoration />
    <header class="masthead">
      <RouterLink to="/">MUSE & ALGORITHM</RouterLink
      ><span>校园数字艺术沙龙</span>
    </header>
    <main>
      <div class="salon-hero">
        <div class="hero-copy">
          <p class="eyebrow">A SALON OF IMAGINATION</p>
          <h1>缪斯<span class="hero-conjunction">与</span>算法</h1>
          <p class="introduction">让灵感落在画布上，<br class="hero-linebreak" />让想象在此相逢。</p>
          <div class="hero-rule" aria-hidden="true"><span>✦</span></div>
          <p class="hero-invitation">一段文字 · 一次共创 · 一场相遇</p>
        </div>
        <div class="hero-art" aria-hidden="true">
          <SalonSpecimen />
          <span class="hero-art-caption">FIG. 01 &nbsp; / &nbsp; 灵感的生长</span>
        </div>
      </div>
      <section
        v-if="state !== 'ready'"
        class="activity-card"
        aria-live="polite"
        :aria-busy="state === 'loading'"
      >
        <h2 class="entry-loading-title">
          {{
            state === 'loading'
              ? '正在寻找灵感的入口…'
              : state === 'empty'
                ? requestedId
                  ? '这场沙龙暂未开放访问'
                  : '下一场相遇，敬请期待'
                : '连接暂时中断'
          }}
          <span v-if="state === 'loading'" class="entry-loading-spinner" aria-hidden="true"></span>
        </h2>
        <p v-if="state === 'loading' && slowLoading" class="slow-loading-hint">
          当前网络连接可能较慢，你可以继续等待或尝试刷新网页
        </p>
        <p v-if="state === 'empty'">
          请留意校园活动通知，与我们共赴下一场艺术之约。
        </p>
        <p v-if="state === 'error'" role="alert">{{ visibleFeedback }}</p>
        <button v-if="state !== 'loading'" type="button" @click="loadActivity">
          重新查看
        </button>
      </section>
      <template v-else-if="activity">
        <section class="activity-heading">
          <span class="status-tag">{{
            canCreate ? '活动开放中' : '历史沙龙 · 只读馆藏'
          }}</span>
          <h2>{{ activity.name }}</h2>
          <p class="whitespace-pre-line">{{ activity.description }}</p>
        </section>
        <div ref="generationStatus" class="generation-status">
        <p v-if="visibleFeedback" class="feedback error" role="alert">
          {{ visibleFeedback }}
        </p>
        <p v-if="acceptedNotice" class="feedback notice" role="status">{{ acceptedNotice }}</p>
        <section v-if="sending && !activeJob" class="progress-card" role="status">
          <p class="eyebrow">YOUR IMAGINATION IS ON ITS WAY</p>
          <h2>{{ verifying ? '请完成安全验证…' : '正在递交灵感…' }}</h2>
          <p>提交完成后，这里会显示你的创作进度。</p>
        </section>
        <section v-if="activeJob" class="progress-card" aria-live="polite">
          <p class="eyebrow">YOUR IMAGINATION IS ON ITS WAY</p>
          <h2>{{ jobLabel(activeJob) }}</h2>
          <p v-if="quotaNotice(activeJob)" class="notice">{{ quotaNotice(activeJob) }}</p>
          <p v-if="activeJob.status === 'QUEUED'">
            {{
              activeJob.queuePosition
                ? `目前排在第 ${activeJob.queuePosition} 位，`
                : ''
            }}请稍候，画笔很快就会来到你面前。
          </p>
          <p v-else-if="activeJob.status === 'UNKNOWN'">
            {{
              activeJob.reason ||
              '绘图服务可能已接收这次创作，请联系现场管理员核实结果。'
            }}
            请保留当前浏览器以查看后续状态。
          </p>
          <p v-else>
            每一次想象都值得认真对待。你可以稍后用此浏览器回来查看进度。
          </p>
          <p
            v-if="Date.now() - Date.parse(activeJob.createdAt) > 120000"
            class="notice"
          >
            本次等待已超过 2 分钟，当前阶段：{{
              jobLabel(activeJob)
            }}。页面会持续更新。
          </p>
          <div class="progress-track">
            <span :class="{ unknown: activeJob.status === 'UNKNOWN' }"></span>
          </div>
        </section>
        <section
          v-if="latestJob && jobFinished(latestJob)"
          class="latest-result"
          aria-live="polite"
        >
          <p class="eyebrow">YOUR LATEST CREATION</p>
          <h2>{{ jobLabel(latestJob) }}</h2>
          <p v-if="quotaNotice(latestJob)" class="notice">{{ quotaNotice(latestJob) }}</p>
          <template v-if="latestJob.artwork?.status === 'APPROVED'">
            <MediaImage
              :src="
                latestJob.artwork.thumbnailUrl || latestJob.artwork.imageUrl
              "
              :alt="latestJob.artwork.title"
            />
            <p>
              {{ latestJob.artwork.title }} · {{ latestJob.artwork.nickname }}
            </p>
            <p v-if="latestJob.artwork.source === 'FALLBACK'" class="notice">灵感盲盒 · 题跋来自你的想象</p>
            <p class="notice">
              {{
                displayLabel(
                  latestJob.displayMode || latestJob.artwork.displayMode,
                )
              }}
            </p>
            <button type="button" @click="openArtwork(latestJob.artwork)">
              收藏我的海报
            </button>
          </template>
          <p v-else>
            {{
              latestJob.artworkStatus === 'WITHDRAWN'
                ? '作品已撤展，公开图片访问已关闭。'
                : latestJob.reason || '你可以调整描述，开启下一次创作。'
            }}
          </p>
          <p
            v-if="latestJob.artworkStatus === 'WITHDRAWN' && latestJob.withdrawalReason"
            class="withdrawal-reason"
          >撤展原因：{{ latestJob.withdrawalReason }}</p>
          <button
            v-if="
              canCreate &&
              !activeJob &&
              (latestJob.status === 'DENIED' || latestJob.status === 'ERROR')
            "
            type="button"
            @click="revise(latestJob)"
          >
            修改描述再创作
          </button>
        </section>
        </div>
        <form
          v-if="canCreate && !activeJob"
          class="creation-form"
          @submit.prevent="submit"
        >
          <div class="section-title">
            <p class="eyebrow">I. BEGIN WITH A THOUGHT</p>
            <h2>把你的想象，交给画布</h2>
            <span class="section-flourish" aria-hidden="true"></span>
          </div>
          <label class="field-label" for="nickname"
            >你的署名 <span>{{ Array.from(nickname).length }}/8</span></label
          ><input
            id="nickname"
            v-model="nickname"
            :disabled="sending"
            maxlength="16"
            required
            autocomplete="nickname"
            placeholder="留下一个名字"
          /><label class="field-label" for="prompt"
            >想象中的画面
            <span>{{ Array.from(prompt).length }}/2000</span></label
          ><textarea
            id="prompt"
            v-model="prompt"
            :disabled="sending"
            rows="4"
            maxlength="4000"
            required
            placeholder="譬如：暮色里的校园，银杏叶在图书馆窗前缓缓落下…"
          ></textarea>
          <fieldset class="style-fieldset" :disabled="sending">
            <legend class="field-label">选择画风</legend>
            <div class="style-grid">
              <label
                v-for="(style, index) in styles"
                :key="style.id"
                class="style-option"
                :class="{ selected: styleId === style.id }"
                ><input
                  v-model="styleId"
                  type="radio"
                  name="style"
                  :value="style.id"
                  required
                /><span class="style-number" aria-hidden="true">{{
                  String(index + 1).padStart(2, '0')
                }}</span><strong>{{ style.name }}</strong
                ><span>{{ style.description }}</span
                ><small>{{ style.aspectRatio }}</small></label
              >
            </div>
            <p v-if="!styles.length" class="notice">
              活动画风正在准备中，请稍后再来。
            </p>
          </fieldset>
          <p class="data-notice">
            提交后，活动配置的绘图及内容检查服务将处理本次文字与生成画面。作品、题跋和署名按活动规则持续留档；符合发布条件的作品进入公开馆藏。
            创作记录关联当前浏览器的匿名会话，请用同一浏览器回来查看。
          </p>
          <button
            class="primary-button"
            type="submit"
            :disabled="sending || !styles.length"
          >
            {{ verifying ? '请完成安全验证…' : sending ? '正在递交灵感…' : '让想象成画' }} <span>↗</span>
          </button>
        </form>
        <section v-if="activityJobs.length" class="my-works">
          <button
            class="text-button"
            type="button"
            :aria-expanded="historyOpen"
            @click="historyOpen = !historyOpen"
          >
            我的创作记录（{{ activityJobs.length }}）
            {{ historyOpen ? '−' : '+' }}
          </button>
          <div v-if="historyOpen" class="job-list">
            <article v-for="job in activityJobs" :key="job.id" class="job-item">
              <div>
                <strong>{{ jobLabel(job) }}</strong>
                <p v-if="quotaNotice(job)" class="notice">{{ quotaNotice(job) }}</p>
                <p>{{ job.prompt }}</p>
                <small>{{
                  new Date(job.createdAt).toLocaleString('zh-CN')
                }}</small>
                <p
                  v-if="job.artworkStatus === 'WITHDRAWN' && job.withdrawalReason"
                  class="withdrawal-reason"
                >撤展原因：{{ job.withdrawalReason }}</p>
                <p v-else-if="job.reason">{{ job.reason }}</p>
                <p v-if="job.artwork?.status === 'APPROVED'">
                  {{ displayLabel(job.displayMode || job.artwork.displayMode) }}
                </p>
                <p v-if="job.artwork?.source === 'FALLBACK'" class="notice">灵感盲盒 · 题跋来自你的想象</p>
              </div>
              <button
                v-if="job.artwork?.status === 'APPROVED'"
                type="button"
                @click="openArtwork(job.artwork)"
              >
                收藏海报
              </button>
            </article>
            <button v-if="jobsCursor" type="button" @click="loadMoreJobs">
              更早的创作记录
            </button>
          </div>
        </section>
        <section class="gallery-section">
          <div class="section-title">
            <p class="eyebrow">II. THE COLLECTION</p>
            <h2>想象在此相逢</h2>
            <p>
              {{
                canCreate
                  ? '此刻，每个人都是艺术家。'
                  : '感谢每一位带着灵感而来的你。馆藏在此留存。'
              }}
            </p>
            <div class="collection-guide" aria-hidden="true">
              <span>每一种想象</span>
              <span class="collection-guide-mark">✦</span>
              <span>都值得被看见</span>
            </div>
          </div>
          <TransitionGroup
            name="gallery-card"
            tag="div"
            class="artwork-grid"
            appear
            @before-enter="activateArtwork"
            @before-leave="retireArtwork"
          >
            <ArtworkCard
              v-for="artwork in artworks"
              :key="artwork.id"
              :artwork="artwork"
              @select="openArtwork"
            />
          </TransitionGroup>
          <div v-if="!artworks.length" class="empty-gallery">
            <span class="empty-gallery-frame" aria-hidden="true"><span>✦</span></span>
            <p>画框已经备好，等待第一束灵感。</p>
            <span class="empty-gallery-caption" aria-hidden="true">THE FIRST FRAME AWAITS</span>
          </div>
          <button
            v-if="nextCursor"
            type="button"
            :disabled="loadingMore"
            @click="loadMore"
          >
            {{ loadingMore ? '正在展开…' : '更多馆藏' }}
          </button>
        </section>
      </template>
      <RouterLink v-if="requestedId" class="return-link" to="/"
        >查看当前沙龙</RouterLink
      >
    </main>
    <footer class="salon-footer">
      <div class="footer-information">
        <p class="footer-copyright">© 2026 HUBU Internet Application Association <span class="copyright-separator"> | </span> Powered by Dynamic Creative Center(Studio)</p>
        <LegalLinks />
      </div>
      <a
        class="association-link"
        href="https://www.hubuiaa.tech"
        target="_blank"
        rel="noopener noreferrer"
        aria-label="湖北大学互联网应用协会官网（新窗口打开）"
      >
        <span>湖北大学互联网应用协会官网<span class="association-domain">www.hubuiaa.tech</span></span>
        <span aria-hidden="true">↗</span>
      </a>
    </footer>
    <Transition name="artwork-dialog" @before-enter="activateArtwork" @before-leave="retireArtwork">
      <PosterDialog
        v-if="selected && activity"
        :key="selected.id"
        :artwork="selected"
        :activity="activity"
        @close="selected = null"
      />
    </Transition>
  </div>
</template>

<style scoped>
.entry-loading-title { display: flex; justify-content: center; align-items: center; gap: 12px; }
.entry-loading-spinner {
  width: 22px;
  height: 22px;
  flex-shrink: 0;
  border: 2px solid #ab8b5533;
  border-top-color: #ab8b55;
  border-radius: 50%;
  animation: entry-loading-spin 0.9s linear infinite;
}
.activity-card .slow-loading-hint { font-size: 13px; line-height: 1.8; }
.generation-status { scroll-margin-top: 24px; }
@keyframes entry-loading-spin { to { transform: rotate(360deg); } }
@media (prefers-reduced-motion: reduce) {
  .entry-loading-spinner { animation: none; }
}
</style>
