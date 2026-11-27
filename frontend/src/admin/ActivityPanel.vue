<script setup lang="ts">
import { onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import {
  NAlert,
  NButton,
  NCard,
  NCheckbox,
  NFormItem,
  NInput,
  NInputNumber,
  NPopconfirm,
  NSpace,
  NTag,
} from 'naive-ui'
import { api, adminErrorMessage } from '../api/client'
import type { Activity, ActivityQuota, PoolImage } from '../api/types'
import MediaImage from '../components/MediaImage.vue'
const props = defineProps<{ activity: Activity | null }>()
const emit = defineEmits<{ changed: [selectedActivityId?: string] }>()
const editing = ref(false)
const formQuotaReady = ref(true)
const form = reactive({ name: '', description: '', qrUrl: '', qrAssetId: '', apiImageQuota: null as number | null })
const qrFile = ref<File>()
const qrChecked = ref(false)
const qrPreview = ref('')
const busy = ref(false)
const resetting = ref(false)
const feedback = ref('')
const failed = ref(false)
const quota = ref<ActivityQuota | null>(null)
const quotaLoading = ref(false)
const quotaError = ref('')
const quotaUpdated = ref('')
let editQuota: { value: number | null; version: number } | undefined
let timer: ReturnType<typeof setTimeout> | undefined
let quotaPending: AbortController | undefined
let mutationPending: AbortController | undefined
let disposed = false
let sessionEnded = false

function clearTimer() {
  if (timer !== undefined) clearTimeout(timer)
  timer = undefined
}

function stopQuotaRead() {
  clearTimer()
  quotaPending?.abort()
  quotaPending = undefined
  quotaLoading.value = false
}

function stopRequests() {
  stopQuotaRead()
  mutationPending?.abort()
  mutationPending = undefined
  busy.value = false
  resetting.value = false
}

function canReadQuota() {
  return !disposed && !sessionEnded && !document.hidden && !!props.activity && !mutationPending
}

function scheduleQuotaRead() {
  clearTimer()
  if (canReadQuota()) timer = setTimeout(() => void refreshQuota(), 5000)
}

async function refreshQuota() {
  if (!canReadQuota() || quotaPending) return
  clearTimer()
  const activityId = props.activity!.id
  const controller = new AbortController()
  quotaPending = controller
  quotaLoading.value = true
  try {
    const result = await api<ActivityQuota>(`/admin/activities/${encodeURIComponent(activityId)}/quota`, {
      admin: true,
      signal: AbortSignal.any([controller.signal, AbortSignal.timeout(10000)]),
    })
    if (quotaPending !== controller || controller.signal.aborted) return
    quota.value = result
    if (editing.value && !formQuotaReady.value) {
      form.apiImageQuota = result.apiImageQuota
      editQuota = { value: result.apiImageQuota, version: result.quotaVersion }
      formQuotaReady.value = true
    }
    quotaUpdated.value = new Date().toLocaleTimeString('zh-CN', { hour12: false })
    quotaError.value = ''
  } catch (error) {
    if (quotaPending === controller && !controller.signal.aborted) quotaError.value = adminErrorMessage(error)
  } finally {
    if (quotaPending === controller) {
      quotaPending = undefined
      quotaLoading.value = false
      scheduleQuotaRead()
    }
  }
}

function create() {
  Object.assign(form, { name: '', description: '', qrUrl: '', qrAssetId: '', apiImageQuota: null })
  qrFile.value = undefined
  qrChecked.value = false
  qrPreview.value = ''
  editing.value = false
  formQuotaReady.value = true
  editQuota = undefined
}

function edit() {
  if (!props.activity) return
  Object.assign(form, {
    name: props.activity.name,
    description: props.activity.description ?? '',
    qrUrl: props.activity.qrUrl ?? '',
    qrAssetId: props.activity.qrAssetId ?? '',
    apiImageQuota: quota.value?.apiImageQuota ?? null,
  })
  // 实时读数和编辑基线分开保存，轮询或重置不会覆盖尚未提交的输入。
  editQuota = quota.value ? { value: quota.value.apiImageQuota, version: quota.value.quotaVersion } : undefined
  formQuotaReady.value = !!quota.value
  editing.value = true
}

function selectQR(event: Event) {
  qrFile.value = (event.target as HTMLInputElement).files?.[0]
  qrChecked.value = false
}

async function uploadQR() {
  const file = qrFile.value
  if (!file || !qrChecked.value) return
  await mutate(async (signal) => {
    const body = new FormData()
    body.set('image', file)
    body.set('checked', 'true')
    body.set('reason', '管理员已检查活动招新二维码的内容和扫码目标，确认适合公开展示')
    const result = await api<PoolImage>('/admin/pool', { method: 'POST', admin: true, body, signal })
    if (signal.aborted) return
    form.qrAssetId = result.id
    form.qrUrl = ''
    qrPreview.value = result.imageUrl ?? ''
    qrFile.value = undefined
    qrChecked.value = false
  }, '二维码素材已上传，请保存活动资料使其生效。')
}

async function mutate(action: (signal: AbortSignal) => Promise<void>, success: string, reset = false) {
  if (busy.value || resetting.value || disposed || sessionEnded) return
  stopQuotaRead()
  const controller = new AbortController()
  mutationPending = controller
  if (reset) resetting.value = true
  else busy.value = true
  feedback.value = ''
  failed.value = false
  try {
    await action(controller.signal)
    if (mutationPending === controller && !controller.signal.aborted) feedback.value = success
  } catch (error) {
    if (mutationPending === controller && !controller.signal.aborted) {
      failed.value = true
      feedback.value = adminErrorMessage(error)
    }
  } finally {
    if (mutationPending === controller) {
      mutationPending = undefined
      busy.value = false
      resetting.value = false
      void refreshQuota()
    }
  }
}

async function save() {
  const current = props.activity
  const isEditing = editing.value && !!current
  await mutate(async (signal) => {
    if (!form.name.trim()) throw new Error('请填写活动名称。')
    if (form.apiImageQuota !== null && (!Number.isSafeInteger(form.apiImageQuota) || form.apiImageQuota < 0 || form.apiImageQuota > 1000000000)) {
      throw new Error('API 生图配额请填写 0 至 1000000000 的整数，留空表示不限制。')
    }
    const body: Record<string, unknown> = {
      name: form.name,
      description: form.description,
      qrUrl: form.qrUrl,
      qrAssetId: form.qrAssetId,
    }
    if (isEditing) {
      // 普通资料保存保留余额；只有配置值变化时才请求补给并检查配额版本。
      if (editQuota && form.apiImageQuota !== editQuota.value) {
        body.apiImageQuota = form.apiImageQuota
        body.expectedQuotaVersion = editQuota.version
      }
      await api(`/admin/activities/${encodeURIComponent(current!.id)}`, {
        method: 'PATCH', admin: true, signal,
        body: { ...body, expectedVersion: current!.stateVersion },
      })
      if (signal.aborted) return
      emit('changed')
    } else {
      const created = await api<Activity>('/admin/activities', {
        method: 'POST', admin: true, signal,
        body: { ...body, apiImageQuota: form.apiImageQuota },
      })
      if (signal.aborted) return
      emit('changed', created.id)
    }
    create()
  }, '活动资料已保存。')
}
async function change(body: Record<string, unknown>) {
  const current = props.activity
  if (!current) return
  await mutate(async (signal) => {
    await api(`/admin/activities/${encodeURIComponent(current.id)}`, {
      method: 'PATCH', admin: true, signal,
      body: { ...body, expectedVersion: current.stateVersion },
    })
    if (!signal.aborted) emit('changed')
  }, '活动状态已更新。')
}

async function resetQuota() {
  const current = quota.value
  if (!current || current.apiImageQuota === null) return
  await mutate(async (signal) => {
    const result = await api<ActivityQuota>(`/admin/activities/${encodeURIComponent(current.activityId)}/quota/reset`, {
      method: 'POST', admin: true, signal,
      body: { expectedVersion: current.quotaVersion },
    })
    if (signal.aborted) return
    quota.value = result
    // 本页重置可推进已确认的编辑版本，保留管理员正在填写的新额度。
    if (editQuota?.version === current.quotaVersion) editQuota.version = result.quotaVersion
    quotaUpdated.value = new Date().toLocaleTimeString('zh-CN', { hour12: false })
    quotaError.value = ''
  }, '剩余生图配额已重置。', true)
}

function visibilityChanged() {
  if (document.hidden) stopQuotaRead()
  else void refreshQuota()
}

function sessionExpired() {
  sessionEnded = true
  stopRequests()
}

watch(() => props.activity?.id, () => {
  stopRequests()
  create()
  quota.value = null
  quotaError.value = ''
  quotaUpdated.value = ''
  feedback.value = ''
  void refreshQuota()
}, { immediate: true })
onMounted(() => {
  document.addEventListener('visibilitychange', visibilityChanged)
  window.addEventListener('salon:admin-expired', sessionExpired)
})
onUnmounted(() => {
  disposed = true
  stopRequests()
  document.removeEventListener('visibilitychange', visibilityChanged)
  window.removeEventListener('salon:admin-expired', sessionExpired)
})
</script>
<template>
  <div class="admin-columns">
    <NCard title="当前活动" v-if="activity"
      ><NSpace vertical
        ><NTag>{{ activity.status }} · v{{ activity.stateVersion }}</NTag>
        <h3>{{ activity.name }}</h3>
        <p>{{ activity.description }}</p>
        <NSpace
          ><NButton :disabled="busy || resetting" @click="edit">编辑资料</NButton
          ><NButton
            v-if="activity.status === 'DRAFT'"
            type="primary"
            :loading="busy"
            :disabled="resetting"
            @click="change({ status: 'OPEN', publicVisible: true })"
            >开放活动</NButton
          ><NPopconfirm
            v-if="activity.status === 'OPEN'"
            @positive-click="change({ status: 'ENDED' })"
            ><template #trigger
              ><NButton type="warning" :disabled="busy || resetting">结束活动</NButton></template
            >结束后关闭新创作，已受理任务继续完成，馆藏保留只读访问。确定结束？</NPopconfirm
          ><NButton
            :loading="busy"
            :disabled="resetting"
            @click="change({ publicVisible: !activity.publicVisible })"
            >{{
              activity.publicVisible ? '关闭公开访问' : '开放公开访问'
            }}</NButton
          ></NSpace
        ><a :href="`/activities/${activity.id}`" target="_blank" rel="noopener"
          >查看活动页面 ↗</a
        ><a
          :href="`/screen?activityId=${activity.id}`"
          target="_blank"
          rel="noopener"
          >打开现场大屏 ↗</a
        >
        <MediaImage v-if="activity.qrUrl && !activity.qrAssetId" :src="activity.qrUrl" alt="当前活动招新二维码" class="qr-asset-preview" />
        <section class="activity-quota" aria-label="API 生图配额状态">
          <h3>API 生图配额</h3>
          <div v-if="quota" class="quota-readings" role="status" aria-live="polite">
            <p>配置总额 <strong>{{ quota.apiImageQuota === null ? '不限制' : `${quota.apiImageQuota} 次` }}</strong></p>
            <p>剩余配额 <strong>{{ quota.remaining === null ? '不限制' : `${quota.remaining} 次` }}</strong></p>
            <p>处理中预占 <strong>{{ quota.reserved }} 次</strong></p>
            <p>当前可用 <strong>{{ quota.available === null ? '不限制' : `${quota.available} 次` }}</strong></p>
          </div>
          <p v-else class="admin-hint">{{ quotaLoading ? '正在读取生图配额…' : '尚未取得配额状态。' }}</p>
          <NAlert v-if="quota?.notice" type="warning" class="quota-notice">{{ quota.notice }}</NAlert>
          <NAlert v-else-if="quota && quota.available === 0 && quota.reserved > 0" type="info" class="quota-notice">当前配额已被处理中任务占用，新创作将使用本地图库。</NAlert>
          <NAlert v-if="quotaError" type="error" class="quota-notice">{{ quotaError }} 可手动刷新或等待自动恢复。</NAlert>
          <NSpace>
            <NButton :loading="quotaLoading" :disabled="busy || resetting" @click="refreshQuota">刷新配额</NButton>
            <NPopconfirm @positive-click="resetQuota">
              <template #trigger><NButton :loading="resetting" :disabled="busy || !quota || quota.apiImageQuota === null">重置生图配额</NButton></template>
              将剩余配额补给为已保存的配置总额 {{ quota?.apiImageQuota }} 次，处理中任务继续保留预占。确定重置？
            </NPopconfirm>
          </NSpace>
          <p class="admin-hint quota-updated">每 5 秒刷新 · {{ quotaUpdated ? `最近更新 ${quotaUpdated}` : '等待更新' }}。配额数值仅管理员可见。</p>
        </section></NSpace
      ></NCard
    ><NCard :title="editing ? '编辑活动资料' : '建立新活动'"
      ><NFormItem label="活动名称"
        ><NInput v-model:value="form.name" maxlength="100" :input-props="{ 'aria-label': '活动名称' }" /></NFormItem
      ><NFormItem label="活动介绍"
        ><NInput v-model:value="form.description" type="textarea" :input-props="{ 'aria-label': '活动介绍' }" /></NFormItem
      ><NFormItem label="招新二维码图片地址（已有链接）"
        ><NInput
          v-model:value="form.qrUrl"
          @update:value="form.qrAssetId = ''; qrPreview = ''"
          :input-props="{ 'aria-label': '招新二维码图片地址' }"
          placeholder="https://…（图片地址）" /></NFormItem
      >
      <p class="admin-hint">现有 CDN 二维码图片地址可直接用于海报；也可选择上传二维码素材。</p>
      <NFormItem label="上传招新二维码">
        <input type="file" accept="image/jpeg,image/png,image/webp" aria-label="上传招新二维码" @change="selectQR" />
      </NFormItem>
      <NCheckbox v-if="qrFile" v-model:checked="qrChecked">我已检查二维码内容及扫码目标，确认适合校园公共活动。</NCheckbox>
      <NSpace class="admin-feedback">
        <NButton :disabled="!qrFile || !qrChecked || resetting" :loading="busy" @click="uploadQR">上传二维码素材</NButton>
        <NButton v-if="form.qrAssetId" :disabled="busy || resetting" @click="form.qrAssetId = ''; form.qrUrl = ''; qrPreview = ''">清除二维码素材</NButton>
      </NSpace>
      <MediaImage v-if="qrPreview || (form.qrUrl && !form.qrAssetId)" :src="qrPreview || form.qrUrl" alt="招新二维码预览" class="qr-asset-preview" />
      <p v-if="form.qrAssetId" class="admin-hint">已选二维码素材 {{ form.qrAssetId }}，保存活动资料后用于海报。</p>
      <NFormItem label="API 生图配额">
        <NInputNumber v-model:value="form.apiImageQuota" :disabled="editing && !formQuotaReady" :min="0" :max="1000000000" :precision="0" clearable placeholder="留空表示不限制" :input-props="{ 'aria-label': 'API 生图配额' }" class="quota-input" />
      </NFormItem>
      <p v-if="editing && !formQuotaReady" class="admin-hint">配额状态尚未读取，活动资料仍可保存。读取成功后可调整配额。</p>
      <p class="admin-hint">成功的 API 生图扣除 1 次，本地图库不扣。留空为不限制，0 表示直接使用本地图库。调整配额后按新总额补给；仅保存活动资料保留剩余配额。</p>
      <NSpace
        ><NButton type="primary" :loading="busy" :disabled="resetting" @click="save">{{
          editing ? '保存资料' : '创建活动草稿'
        }}</NButton
        ><NButton v-if="editing" :disabled="busy || resetting" @click="create">改为新建活动</NButton></NSpace
      >
      <p class="admin-hint">
        新活动从草稿开始，开放后成为主入口。同一时间开放一场活动。
      </p></NCard
    >
  </div>
  <NAlert
    v-if="feedback"
    :type="failed ? 'error' : 'success'"
    class="admin-feedback"
    >{{ feedback }}</NAlert
  >
</template>

<style scoped>
.activity-quota { margin-top: 16px; padding-top: 8px; border-top: 1px solid #e4ddd0; }
.quota-readings { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 8px 16px; margin-bottom: 16px; }
.quota-readings p { display: flex; flex-direction: column; gap: 4px; margin: 0; color: #7d756d; }
.quota-readings strong { color: #262320; font-size: 20px; }
.quota-notice { margin-bottom: 12px; }
.quota-updated { margin-bottom: 0; }
.quota-input { width: 100%; }
.qr-asset-preview { display: block; width: 144px; height: 144px; object-fit: contain; margin-bottom: 12px; }
</style>
