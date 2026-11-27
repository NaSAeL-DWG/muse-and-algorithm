<script setup lang="ts">
import { computed, onUnmounted, reactive, ref, watch } from 'vue'
import {
  NAlert,
  NButton,
  NCard,
  NFormItem,
  NInput,
  NInputNumber,
  NSelect,
  NSpace,
  NSwitch,
  NTag,
} from 'naive-ui'
import { api, adminErrorMessage } from '../api/client'
import { useFeedback } from './useFeedback'
const props = defineProps<{ kind: 'generation' | 'moderation' }>()
interface Config {
  configVersion: number
  source: string
  provider: 'OPENAI' | 'HUAWEI_MAAS'
  baseUrl: string
  model: string
  keyConfigured?: boolean
  keyCount?: number
  imageSizes?: Record<string, string>
  timeoutMs: number
  maxRetries: number
  authCooldownSeconds: number
  concurrency: number
  queueLimit: number
  allowedImageHosts: string[]
  precheck: { keywordEnabled: boolean; aiEnabled: boolean }
  postcheck: { aiEnabled: boolean }
  responseFormat: string
  retryDelaysMs: number[]
  stageTimeoutMs: number
  keywordVersion: number
  policyVersion: string
  policy: string
}
interface Envelope {
  active: Config
  draft: Config | null
  tested: { text: boolean; image: boolean; generation: boolean }
  emergency: boolean
}
const envelope = ref<Envelope>()
const form = reactive<Config>({
  configVersion: 0,
  source: 'AI',
  provider: 'OPENAI',
  baseUrl: '',
  model: '',
  timeoutMs: 10000,
  maxRetries: 3,
  authCooldownSeconds: 300,
  concurrency: 2,
  queueLimit: 50,
  allowedImageHosts: [],
  precheck: { keywordEnabled: true, aiEnabled: false },
  postcheck: { aiEnabled: false },
  responseFormat: 'JSON_SCHEMA',
  retryDelaysMs: [1000, 2000, 4000],
  stageTimeoutMs: 50000,
  keywordVersion: 1,
  policyVersion: 'salon-v1',
  policy: '',
})
const apiKey = ref('')
const apiKeys = ref('')
const imageSizes = ref('{"1:1":"1024x1024"}')
const clearApiKey = ref(false)
const hosts = ref('')
const retryDelays = ref('1000,2000,4000')
const savedFingerprint = ref('')
const fingerprint = computed(() =>
  JSON.stringify({
    form,
    hosts: hosts.value,
    retryDelays: retryDelays.value,
    imageSizes: imageSizes.value,
    apiKey: apiKey.value,
    apiKeys: apiKeys.value,
    clearApiKey: clearApiKey.value,
  }),
)
const dirty = computed(() => fingerprint.value !== savedFingerprint.value)
const draftVersion = computed(() => envelope.value?.draft?.configVersion)
const { busy, feedback, failed, run } = useFeedback()
const endpoint = computed(() => `/admin/${props.kind}/config`)
const modelOptions = ref<{ label: string; value: string }[]>([])
const modelsBusy = ref(false)
const modelsFeedback = ref('')
const modelsFailed = ref(false)
let modelsRequest: AbortController | undefined
let modelsSequence = 0

function clearModelList() {
  modelsSequence++
  modelsRequest?.abort()
  modelsRequest = undefined
  modelsBusy.value = false
  modelOptions.value = []
  modelsFeedback.value = ''
  modelsFailed.value = false
}

watch(
  () => [props.kind, form.provider, form.baseUrl, form.configVersion, apiKey.value, apiKeys.value, clearApiKey.value],
  clearModelList,
)
onUnmounted(clearModelList)

function applyHuaweiDefaults() {
  form.baseUrl = 'https://api.modelarts-maas.com/v1'
  form.model = 'qwen-image'
  form.timeoutMs = 60000
  imageSizes.value = JSON.stringify({
    '1:1': '1024x1024', '3:2': '1536x1024', '2:3': '1024x1536',
    '16:9': '1536x864', '9:16': '864x1536',
  }, null, 2)
}

async function fetchModels() {
  if (modelsBusy.value || busy.value || !envelope.value) return
  const sequence = ++modelsSequence
  const controller = new AbortController()
  modelsRequest = controller
  modelsBusy.value = true
  modelsFailed.value = false
  modelsFeedback.value = ''
  modelOptions.value = []
  const body: Record<string, unknown> = {
    baseUrl: form.baseUrl.trim(),
    expectedVersion: form.configVersion,
  }
  const keys = apiKeys.value.split('\n').map((key) => key.trim()).filter(Boolean)
  if (clearApiKey.value) body.clearApiKey = true
  else if (keys.length) body.apiKeys = keys
  else if (apiKey.value.trim()) body.apiKey = apiKey.value.trim()
  try {
    const result = await api<{ items: { id: string }[] }>(`${endpoint.value}/models`, {
      method: 'POST',
      admin: true,
      body,
      signal: AbortSignal.any([controller.signal, AbortSignal.timeout(20000)]),
    })
    // 地址或凭据已改变时，旧请求的结果不再用于当前表单。
    if (sequence !== modelsSequence || controller.signal.aborted) return
    modelOptions.value = result.items.map((item) => ({ label: item.id, value: item.id }))
    modelsFeedback.value = result.items.length
      ? `已获取 ${result.items.length} 个模型，可从下方搜索选择，也可手动填写。`
      : '该服务返回了空模型列表，可手动填写模型名。'
  } catch (cause) {
    if (sequence !== modelsSequence || controller.signal.aborted) return
    modelsFailed.value = true
    modelsFeedback.value = `${adminErrorMessage(cause)}\n也可手动填写模型名。`
  } finally {
    if (sequence === modelsSequence) {
      modelsBusy.value = false
      modelsRequest = undefined
    }
  }
}
async function load() {
  const result = await api<Envelope>(endpoint.value, { admin: true })
  envelope.value = result
  const config = result.draft ?? result.active
  Object.assign(form, structuredClone(config))
  form.provider = config.provider ?? 'OPENAI'
  form.authCooldownSeconds = config.authCooldownSeconds ?? 300
  form.precheck ??= { keywordEnabled: true, aiEnabled: false }
  form.postcheck ??= { aiEnabled: false }
  hosts.value = (config.allowedImageHosts ?? []).join('\n')
  retryDelays.value = (config.retryDelaysMs ?? [1000, 2000, 4000]).join(',')
  apiKey.value = ''
  apiKeys.value = ''
  imageSizes.value = JSON.stringify(
    config.imageSizes ?? { '1:1': '1024x1024' },
    null,
    2,
  )
  clearApiKey.value = false
  savedFingerprint.value = fingerprint.value
}
watch(
  () => props.kind,
  () => {
    void run(load)
  },
  { immediate: true },
)
async function save(activateNow = false) {
  await run(async () => {
    if (!Number.isInteger(form.authCooldownSeconds) || form.authCooldownSeconds < 0 || form.authCooldownSeconds > 86400)
      throw new Error('凭据冷却时间请填写 0–86400 之间的整数秒，0 表示不冷却。')
    const expectedActiveVersion = envelope.value?.active.configVersion
    const body: Record<string, unknown> = {
      baseUrl: form.baseUrl,
      model: form.model,
      timeoutMs: form.timeoutMs,
      maxRetries: form.maxRetries,
      authCooldownSeconds: form.authCooldownSeconds,
      expectedVersion:
        envelope.value?.draft?.configVersion ??
        envelope.value?.active.configVersion,
    }
    if (props.kind === 'generation') {
      let sizes: unknown
      try {
        sizes = JSON.parse(imageSizes.value)
      } catch {
        throw new Error('图片尺寸映射请填写有效的 JSON 对象。')
      }
      if (
        !sizes ||
        typeof sizes !== 'object' ||
        Array.isArray(sizes) ||
        Object.values(sizes).some(
          (size) => typeof size !== 'string' || !/^\d+x\d+$/.test(size),
        )
      )
        throw new Error('尺寸映射格式示例：{"1:1":"1024x1024"}。')
      Object.assign(body, {
        source: form.source,
        provider: form.provider,
        concurrency: form.concurrency,
        queueLimit: form.queueLimit,
        allowedImageHosts: hosts.value.split(/\s+/).filter(Boolean),
        imageSizes: sizes,
      })
    } else {
      const delays = retryDelays.value
        .split(',')
        .map((value) => Number(value.trim()))
      if (delays.some((value) => !Number.isFinite(value) || value < 0))
        throw new Error('请填写有效的重试等待毫秒数。')
      Object.assign(body, {
        precheck: { ...form.precheck },
        postcheck: { ...form.postcheck },
        responseFormat: form.responseFormat,
        retryDelaysMs: delays,
        stageTimeoutMs: form.stageTimeoutMs,
        keywordVersion: form.keywordVersion,
        policyVersion: form.policyVersion,
        policy: form.policy,
      })
    }
    const keys = apiKeys.value
      .split('\n')
      .map((key) => key.trim())
      .filter(Boolean)
    if (clearApiKey.value) body.clearApiKey = true
    else {
      if (apiKey.value) body.apiKey = apiKey.value
      if (keys.length) body.apiKeys = keys
    }
    const saved = await api<{ draftVersion: number }>(endpoint.value, { method: 'PUT', admin: true, body })
    if (activateNow) {
      try {
        await api(`${endpoint.value}/activate`, {
          method: 'POST', admin: true,
          body: { draftVersion: saved.draftVersion, expectedActiveVersion },
        })
      } catch (cause) {
        // 两次写入之间发生版本冲突时，保留已保存的草稿并展示真实生效状态。
        await load().catch(() => undefined)
        throw new Error(`配置草稿已保存，但尚未生效。\n${adminErrorMessage(cause)}`)
      }
    }
    await load()
  }, activateNow ? '配置已保存并生效，新任务将使用此配置。' : '配置草稿已保存，可直接激活；能力测试为可选操作。')
}
async function test() {
  await run(async () => {
    await api(`${endpoint.value}/test`, {
      method: 'POST',
      admin: true,
      body: { draftVersion: draftVersion.value },
    })
    await load()
  }, '能力测试通过。')
}
async function activate() {
  await run(async () => {
    await api(`${endpoint.value}/activate`, {
      method: 'POST',
      admin: true,
      body: {
        draftVersion: draftVersion.value,
        expectedActiveVersion: envelope.value?.active.configVersion,
      },
    })
    await load()
  }, '配置已激活，对新任务生效。')
}
</script>
<template>
  <NCard :title="kind === 'generation' ? '绘图来源与容量' : '自动审核设置'"
    ><NSpace class="admin-feedback"
      ><NTag>生效版本 {{ envelope?.active.configVersion ?? '—' }}</NTag
      ><NTag v-if="draftVersion" type="warning"
        >草稿版本 {{ draftVersion }}</NTag
      ><NTag v-if="envelope?.emergency" type="warning">应急预设生效中</NTag
      ><NTag>{{
        form.keyConfigured
          ? `已配置 ${form.keyCount ?? 1} 个服务密钥`
          : '服务密钥未配置'
      }}</NTag></NSpace
    ><NAlert type="info"
      >保存并生效后，新任务使用新配置，进行中的任务沿用提交时快照。能力测试为可选诊断，保存时只校验配置参数。</NAlert
    >
    <p v-if="kind === 'moderation'" class="admin-hint">AI 文字前审只发送用户填写的提示词。画风模板用于绘图，AI 图片后审检查生成的画面。</p>
    <div class="admin-form-grid">
      <template v-if="kind === 'generation'"
        ><NFormItem label="绘图来源"
          ><NSelect
            v-model:value="form.source"
            :options="[
              { label: 'AI 绘图服务', value: 'AI' },
              { label: '预先检查的图片池（灵感盲盒）', value: 'FALLBACK' },
            ]" /></NFormItem
        ><NFormItem label="生图接口适配"
          ><NSelect
            v-model:value="form.provider"
            :options="[
              { label: 'OpenAI 兼容', value: 'OPENAI' },
              { label: '华为云 MaaS', value: 'HUAWEI_MAAS' },
            ]" /></NFormItem
        ><NFormItem label="生成并发"
          ><NInputNumber
            v-model:value="form.concurrency"
            :min="1"
            :max="32" /></NFormItem
        ><NFormItem label="等待队列上限"
          ><NInputNumber
            v-model:value="form.queueLimit"
            :min="1"
            :max="1000" /></NFormItem
        ><NFormItem label="允许下载图片的主机名（每行一个）"
          ><NInput
            v-model:value="hosts"
            type="textarea"
            placeholder="images.example.com"
        /></NFormItem>
        <NFormItem label="画风比例与模型图片尺寸（JSON）"
          ><NInput
            v-model:value="imageSizes"
            type="textarea"
            :autosize="{ minRows: 4 }"
            placeholder='{"1:1":"1024x1024"}' /></NFormItem></template
      ><template v-else
        ><NFormItem label="关键词前审"
          ><NSwitch v-model:value="form.precheck.keywordEnabled" /></NFormItem
        ><NFormItem label="AI文字前审"
          ><NSwitch v-model:value="form.precheck.aiEnabled" /></NFormItem
        ><NFormItem label="AI图片后审"
          ><NSwitch v-model:value="form.postcheck.aiEnabled" /></NFormItem
        ><NFormItem label="结构化响应格式"
          ><NSelect
            v-model:value="form.responseFormat"
            :options="[
              { label: 'JSON Schema', value: 'JSON_SCHEMA' },
              { label: 'JSON Object', value: 'JSON_OBJECT' },
            ]" /></NFormItem
        ><NFormItem label="规则版本"
          ><NInput v-model:value="form.policyVersion" /></NFormItem
        ><NFormItem label="内容规则"
          ><NInput
            v-model:value="form.policy"
            type="textarea"
            :autosize="{ minRows: 4 }" /></NFormItem
        ><NFormItem label="重试等待毫秒（逗号分隔）"
          ><NInput v-model:value="retryDelays" /></NFormItem
        ><NFormItem label="阶段总时限（毫秒）"
          ><NInputNumber
            v-model:value="form.stageTimeoutMs"
            :min="1000" /></NFormItem></template
      ><NFormItem label="服务 API 根地址"
        ><NInput
          v-model:value="form.baseUrl"
          :input-props="{ 'aria-label': '服务 API 根地址' }"
          placeholder="https://api.example.com/v1" /></NFormItem
      ><NFormItem label="模型名"
        ><div class="model-picker">
          <div class="model-picker-row">
            <NInput v-model:value="form.model" :input-props="{ 'aria-label': '模型名' }" />
            <NButton :loading="modelsBusy" :disabled="busy || !form.baseUrl.trim() || !envelope" @click="fetchModels">获取模型列表</NButton>
          </div>
          <NSelect
            v-if="modelOptions.length"
            v-model:value="form.model"
            :options="modelOptions"
            filterable
            placeholder="搜索并选择模型"
          />
          <p v-if="modelsFeedback" class="model-list-feedback" :class="{ failed: modelsFailed }" role="status">{{ modelsFeedback }}</p>
          <p v-if="modelOptions.length" class="admin-hint">选择后可直接保存并生效，也可先保存草稿并按需测试能力。</p>
        </div></NFormItem
      ><NFormItem label="更新服务密钥（留空保留原值）"
        ><NInput
          v-model:value="apiKey"
          :input-props="{ 'aria-label': '更新服务密钥' }"
          type="password"
          show-password-on="click"
          autocomplete="new-password" /></NFormItem
      ><NFormItem label="批量更新密钥池（每行一个，优先于单密钥）"
        ><NInput
          v-model:value="apiKeys"
          type="textarea"
          :autosize="{ minRows: 3 }"
          placeholder="留空保留已有密钥；保存后仅展示数量"
      /></NFormItem>
      <NFormItem label="明确清除已有密钥池"
        ><NSwitch v-model:value="clearApiKey" /></NFormItem
      ><NFormItem label="单次调用超时（毫秒）"
        ><NInputNumber v-model:value="form.timeoutMs" :min="1000" /></NFormItem
      ><NFormItem label="最多重试次数"
        ><NInputNumber v-model:value="form.maxRetries" :min="0" :max="3"
      /></NFormItem>
      <NFormItem label="401/403 凭据冷却时间（秒）">
        <div class="credential-cooldown">
          <NInputNumber
            v-model:value="form.authCooldownSeconds"
            :min="0"
            :max="86400"
            :precision="0"
            :input-props="{ 'aria-label': '401/403 凭据冷却时间（秒）' }"
          />
          <p class="admin-hint">上游返回 401/403 后，暂停使用该密钥的时间。0 表示不冷却；默认 300 秒，最长 86400 秒。</p>
        </div>
      </NFormItem>
    </div>
    <NAlert v-if="kind === 'generation' && form.provider === 'HUAWEI_MAAS'" type="info" class="admin-feedback">
      华为云文生图可使用 qwen-image，支持填写自定义接入点的模型参数。请配置已开通服务的 MaaS API Key。
      最终提示词（含画风模板）限 800 字符，图片使用 Base64 返回。模型列表是否可用取决于服务，亦可手动填写。
      <div class="huawei-preset-action"><NButton @click="applyHuaweiDefaults">填入华为云默认参数</NButton></div>
      <p class="admin-hint">默认参数包含 API 根地址、模型名、五种比例尺寸和 60 秒超时；填写密钥后可直接保存并生效。</p>
    </NAlert>
    <NSpace
      ><NButton type="primary" :disabled="!envelope" :loading="busy" @click="save(true)">保存并生效</NButton
      ><NButton :disabled="!envelope" :loading="busy" @click="save()">保存草稿</NButton
      ><NButton :disabled="!draftVersion || dirty" :loading="busy" @click="test"
        >测试草稿能力（可选）</NButton
      ><NButton
        type="success"
        :disabled="!draftVersion || dirty"
        :loading="busy"
        @click="activate"
        >激活草稿</NButton
      ><NButton :loading="busy" @click="run(load)">重新读取</NButton></NSpace
    >
    <p v-if="envelope" class="admin-hint">
      验证结果：文字 {{ envelope.tested?.text ? '已验证' : '待验证' }} · 图片
      {{ envelope.tested?.image ? '已验证' : '待验证' }} · 绘图
      {{ envelope.tested?.generation ? '已验证' : '待验证' }}
    </p></NCard
  ><NAlert
    v-if="feedback"
    :type="failed ? 'error' : 'success'"
    class="admin-feedback"
    >{{ feedback }}</NAlert
  >
</template>

<style scoped>
.model-picker { display: grid; gap: 10px; width: 100%; min-width: 0; }
.huawei-preset-action { margin-top: 10px; }
.model-picker-row { display: grid; grid-template-columns: minmax(0, 1fr) auto; gap: 8px; }
.model-picker p { margin: 0; }
.credential-cooldown { width: 100%; }
.credential-cooldown p { margin: 8px 0 0; }
.model-list-feedback { color: #527044; font-size: 12px; line-height: 1.7; overflow-wrap: anywhere; white-space: pre-wrap; }
.model-list-feedback.failed { color: #a04235; }
@media (max-width: 600px) {
  .model-picker-row { grid-template-columns: 1fr; }
  .model-picker-row .n-button { justify-self: start; }
}
</style>
