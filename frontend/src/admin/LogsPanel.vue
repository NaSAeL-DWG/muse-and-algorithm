<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { NAlert, NButton, NCard, NInput, NSelect, NSpace, NSwitch } from 'naive-ui'
import { api, adminErrorMessage } from '../api/client'
import type { RuntimeLogConfig, RuntimeLogEntry, RuntimeLogPage } from '../api/types'

const entries = ref<RuntimeLogEntry[]>([])
const autoRefresh = ref(true)
const autoScroll = ref(true)
const busy = ref(false)
const error = ref('')
const notice = ref('')
const lastUpdated = ref('')
const level = ref('ALL')
const service = ref('ALL')
const query = ref('')
const viewport = ref<HTMLElement | null>(null)
const capacity = ref(1000)
const fileConfig = ref<RuntimeLogConfig>()
const fileSaving = ref(false)
const fileReadError = ref('')
const fileSaveError = ref('')
const fileError = computed(() => fileSaveError.value || fileReadError.value)
const fileFeedback = ref('')
const levelOptions = [
  { label: '全部级别', value: 'ALL' },
  ...['DEBUG', 'INFO', 'WARN', 'ERROR'].map((value) => ({ label: value, value })),
]
const serviceOptions = computed(() => [
  { label: '全部服务', value: 'ALL' },
  ...[...new Set(entries.value.map((entry) => entry.service))].sort()
    .map((value) => ({ label: value, value })),
])
const visibleEntries = computed(() => {
  const text = query.value.trim().toLocaleLowerCase()
  return entries.value.filter((entry) =>
    (level.value === 'ALL' || level.value === entry.level) &&
    (service.value === 'ALL' || service.value === entry.service) &&
    (!text || `${entry.service} ${entry.operation} ${entry.message} ${entry.details ?? ''} ${JSON.stringify(entry.attributes)}`.toLocaleLowerCase().includes(text)),
  )
})
let cursor = ''
let timer: ReturnType<typeof setTimeout> | undefined
let pending: AbortController | undefined
let fileReadRequest: AbortController | undefined
let fileSaveRequest: AbortController | undefined
let disposed = false

async function loadFileConfig() {
  if (disposed || fileSaving.value || fileReadRequest) return
  const controller = new AbortController()
  fileReadRequest = controller
  try {
    const result = await api<RuntimeLogConfig>('/admin/logs/config', {
      admin: true,
      signal: AbortSignal.any([controller.signal, AbortSignal.timeout(10000)]),
    })
    if (disposed || controller.signal.aborted) return
    fileConfig.value = result
    fileReadError.value = ''
  } catch (cause) {
    if (!disposed && !controller.signal.aborted) fileReadError.value = adminErrorMessage(cause)
  } finally {
    if (fileReadRequest === controller) fileReadRequest = undefined
  }
}

async function saveFileConfig(enabled: boolean) {
  if (disposed || fileSaving.value || !fileConfig.value) return
  // 保存意图与实际写入分别展示；旧读取结果不能覆盖这次保存的返回值。
  fileReadRequest?.abort()
  fileReadRequest = undefined
  const controller = new AbortController()
  fileSaveRequest = controller
  fileSaving.value = true
  fileReadError.value = ''
  fileSaveError.value = ''
  fileFeedback.value = ''
  try {
    const result = await api<RuntimeLogConfig>('/admin/logs/config', {
      method: 'PUT', admin: true, body: { fileEnabled: enabled },
      signal: AbortSignal.any([controller.signal, AbortSignal.timeout(10000)]),
    })
    if (disposed || controller.signal.aborted) return
    fileConfig.value = result
    fileFeedback.value = result.fileEnabled ? '日志文件保存设置已保存：开启。' : '日志文件保存设置已保存：关闭。'
  } catch (cause) {
    if (!disposed && !controller.signal.aborted) fileSaveError.value = `日志文件保存设置未保存。\n${adminErrorMessage(cause)}`
  } finally {
    fileSaving.value = false
    if (fileSaveRequest === controller) fileSaveRequest = undefined
  }
}

function clearTimer() {
  if (timer !== undefined) clearTimeout(timer)
  timer = undefined
}

async function scrollToLatest() {
  await nextTick()
  if (autoScroll.value && viewport.value) viewport.value.scrollTop = viewport.value.scrollHeight
}

async function refresh() {
  if (busy.value || disposed) return
  clearTimer()
  const controller = new AbortController()
  pending = controller
  busy.value = true
  let hasMore = false
  try {
    // 单次追赶有上限，避免日志繁忙时持续占用连接；下一轮立即接续游标。
    for (let page = 0; page < 5; page++) {
      const params = new URLSearchParams({ limit: '200' })
      if (cursor) params.set('after', cursor)
      const result = await api<RuntimeLogPage>(`/admin/logs?${params}`, {
        admin: true,
        signal: AbortSignal.any([controller.signal, AbortSignal.timeout(10000)]),
      })
      if (disposed || controller.signal.aborted) return
      const previousTop = viewport.value?.scrollTop ?? 0
      if (result.reset) {
        entries.value = []
        notice.value = result.resetReason === 'restart'
          ? '服务已重启，正在展示新进程的日志。'
          : '部分较早日志已超过保留范围，已从现有记录继续。'
      }
      capacity.value = result.capacity
      const merged = new Map(entries.value.map((entry) => [entry.id, entry]))
      for (const entry of result.items) merged.set(entry.id, entry)
      entries.value = [...merged.values()].slice(-capacity.value)
      cursor = result.nextCursor
      hasMore = result.hasMore
      lastUpdated.value = new Date().toLocaleTimeString('zh-CN', { hour12: false })
      error.value = ''
      await nextTick()
      if (autoScroll.value) await scrollToLatest()
      else if (viewport.value) viewport.value.scrollTop = previousTop
      if (!hasMore) break
    }
    void loadFileConfig()
  } catch (cause) {
    if (!disposed && !controller.signal.aborted) error.value = adminErrorMessage(cause)
  } finally {
    busy.value = false
    if (pending === controller) pending = undefined
    if (!disposed && autoRefresh.value) timer = setTimeout(() => void refresh(), hasMore && !error.value ? 0 : 2000)
  }
}

function clearView() {
  // 清空只作用于当前视图，后续继续读取同一游标之后的新日志。
  entries.value = []
  notice.value = ''
}

function clockTime(value: string) {
  return new Date(value).toLocaleTimeString('zh-CN', { hour12: false })
}

function eventContext(entry: RuntimeLogEntry) {
  // 将任务与业务状态放在消息后，便于关联同一任务；HTTP访问字段不参与展示。
  const fields = ['jobId', 'activityId', 'artworkId', 'assetId', 'runId', 'stage', 'errorCode', 'provider', 'purpose', 'configKind', 'configVersion', 'verdict', 'source', 'action', 'fileEnabled', 'requestId']
  return fields.filter((key) => entry.attributes[key] !== undefined)
    .map((key) => `${key}=${entry.attributes[key]}`).join(' · ')
}

watch(autoRefresh, (enabled) => {
  clearTimer()
  if (enabled) void refresh()
  else pending?.abort()
})
watch([autoScroll, level, service, query], () => void scrollToLatest())
onMounted(() => {
  void loadFileConfig()
  void refresh()
})
onUnmounted(() => {
  disposed = true
  clearTimer()
  pending?.abort()
  fileReadRequest?.abort()
  fileSaveRequest?.abort()
})
</script>

<template>
  <NCard title="实时日志监控">
    <p class="logs-description">查看 AI、审核、任务、存储等核心服务事件，保留最近 {{ capacity }} 条。ERROR 可展开查看脱敏错误详情。</p>
    <div class="logs-file-settings">
      <label class="logs-toggle">
        <NSwitch :value="fileConfig?.fileEnabled ?? false" :disabled="!fileConfig || fileSaving" :loading="fileSaving" aria-label="保存日志文件" @update:value="saveFileConfig" />
        保存日志文件
      </label>
      <p class="logs-file-status" role="status">
        {{ !fileConfig ? '正在读取文件保存设置…' : !fileConfig.fileEnabled ? '文件保存已关闭' : fileConfig.fileWriting ? '文件保存已开启 · 正在写入' : '文件保存已开启 · 已停止写入' }}
      </p>
      <p class="logs-file-limit">单文件上限 {{ fileConfig?.maxFileSizeMB ?? 20 }} MiB，最多 {{ fileConfig?.maxFiles ?? 5 }} 份。达到总上限后停止写入并保留已有文件；关闭保存也保留已有文件。</p>
      <NAlert v-if="fileConfig?.fileEnabled && !fileConfig.fileWriting" type="warning" class="logs-alert">{{ fileConfig.fileError || '文件写入当前暂停，请检查服务器日志目录。' }}</NAlert>
      <NAlert v-if="fileError" type="error" class="logs-alert">{{ fileError }}<div><NButton size="small" @click="loadFileConfig">重新读取保存设置</NButton></div></NAlert>
      <p v-if="fileFeedback" class="logs-file-feedback" role="status">{{ fileFeedback }}</p>
    </div>
    <NSpace align="center" class="logs-toolbar">
      <label class="logs-toggle"><NSwitch v-model:value="autoRefresh" aria-label="自动刷新" />自动刷新（每 2 秒）</label>
      <label class="logs-toggle"><NSwitch v-model:value="autoScroll" aria-label="自动滚动" />自动滚动</label>
      <NButton :loading="busy" @click="refresh">立即刷新</NButton>
      <NButton :disabled="busy || !entries.length" @click="clearView">清空当前视图</NButton>
    </NSpace>
    <div class="logs-filters">
      <NSelect v-model:value="level" :options="levelOptions" aria-label="日志级别" />
      <NSelect v-model:value="service" :options="serviceOptions" aria-label="日志服务" />
      <NInput v-model:value="query" clearable placeholder="搜索服务、操作、消息或错误详情" :input-props="{ 'aria-label': '搜索日志' }" />
    </div>
    <NAlert v-if="error" type="error" class="logs-alert">{{ error }} 可手动刷新或等待自动重连。</NAlert>
    <NAlert v-if="notice" type="info" class="logs-alert">{{ notice }}</NAlert>
    <div class="logs-status" role="status">
      <span>{{ autoRefresh ? '自动刷新已开启' : '自动刷新已暂停' }} · 显示 {{ visibleEntries.length }} 条</span>
      <span>{{ lastUpdated ? `最近更新 ${lastUpdated}` : '正在读取日志…' }}</span>
    </div>
    <div ref="viewport" class="logs-console" role="log" aria-label="后端运行日志" aria-live="off" tabindex="0">
      <p v-if="!visibleEntries.length" class="logs-empty">{{ entries.length ? '当前筛选没有匹配日志。' : '暂无日志，后续记录会在这里显示。' }}</p>
      <article v-for="entry in visibleEntries" :key="entry.id" class="log-entry" :data-level="entry.level">
        <time :datetime="entry.time" :title="entry.time">{{ clockTime(entry.time) }}</time>
        <div class="log-content">
          <p class="log-message"><strong class="log-level">{{ entry.level }}:</strong> [{{ entry.service }}]({{ entry.operation }}): {{ entry.message }} <span class="log-context">{{ eventContext(entry) }}</span></p>
          <details v-if="entry.level === 'ERROR' && entry.details" class="log-details">
            <summary>展开错误详情（已脱敏）</summary>
            <pre>{{ entry.details }}</pre>
          </details>
        </div>
      </article>
    </div>
  </NCard>
</template>

<style scoped>
.logs-description { margin: 0 0 20px; color: #7d756d; }
.logs-file-settings { margin-bottom: 20px; padding: 14px; border: 1px solid #ddd5c7; border-radius: 4px; }
.logs-file-status { margin: 8px 0; }
.logs-file-limit { margin: 8px 0; color: #7d756d; font-size: 12px; }
.logs-file-feedback { margin: 8px 0 0; color: #527044; }
.logs-toolbar { margin-bottom: 18px; }
.logs-toggle { display: inline-flex; align-items: center; gap: 8px; }
.logs-filters { display: grid; grid-template-columns: 150px 180px minmax(0, 1fr); gap: 12px; margin-bottom: 16px; }
.logs-alert { margin-bottom: 12px; white-space: pre-wrap; }
.logs-status { display: flex; flex-wrap: wrap; justify-content: space-between; gap: 8px; margin-bottom: 10px; color: #7d756d; font-size: 12px; }
.logs-console { height: min(60vh, 640px); min-height: 300px; overflow: auto; overscroll-behavior: contain; overflow-anchor: none; border: 1px solid #36463d; border-radius: 4px; background: #18221f; color: #e6e9e1; padding: 8px 16px; font: 12px/1.8 Consolas, 'SFMono-Regular', monospace; }
.logs-console:focus-visible { outline: 2px solid #c5a059; outline-offset: 3px; }
.logs-empty { padding: 28px 0; text-align: center; color: #a8b9ae; }
.log-entry { display: grid; grid-template-columns: 64px minmax(0, 1fr); gap: 12px; padding: 12px 0; border-bottom: 1px solid #314139; }
.log-entry time { color: #a8b9ae; }
.log-level { color: #9ad5ae; font-weight: 700; }
.log-entry[data-level='WARN'] .log-level { color: #f4cf84; }
.log-entry[data-level='ERROR'] .log-level { color: #ffa69c; }
.log-entry[data-level='DEBUG'] .log-level { color: #a7b9cb; }
.log-content { min-width: 0; overflow-wrap: anywhere; white-space: pre-wrap; }
.log-message { margin: 0; }
.log-context { color: #a8b9ae; }
.log-details { margin-top: 6px; color: #c5cfbf; }
.log-details summary { cursor: pointer; }
.log-details pre { margin: 8px 0 0; padding: 10px; border: 1px solid #4a5c50; border-radius: 4px; font: inherit; white-space: pre-wrap; overflow-wrap: anywhere; }
@media (max-width: 600px) {
  .logs-filters { grid-template-columns: 1fr; }
  .logs-console { padding: 8px 12px; }
  .log-entry { grid-template-columns: 64px minmax(0, 1fr); gap: 4px 10px; }
}
</style>
