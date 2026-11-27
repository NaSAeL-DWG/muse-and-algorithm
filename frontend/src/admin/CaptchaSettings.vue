<script setup lang="ts">
import { computed, onUnmounted, reactive, ref, watch } from 'vue'
import { NAlert, NButton, NCard, NFormItem, NInput, NSelect, NSpace, NSwitch, NTag } from 'naive-ui'
import { api } from '../api/client'
import { captchaProviderLabel, captchaResultLabel, type CaptchaRecord, type CaptchaSettings, type CaptchaSettingsInput } from '../api/captcha'
import { requestCaptcha } from '../security/captcha'
import { useFeedback } from './useFeedback'

type SecretName = 'appSecretKey' | 'secretId' | 'secretKey' | 'appKey'
type SecretMode = 'keep' | 'replace' | 'clear'
const saved = ref<CaptchaSettings>()
const form = reactive<CaptchaSettingsInput>({ configVersion: 0, enabled: false, provider: 'TENCENT', tencent: { appId: '' }, aliyun: { appId: '' } })
const secretModes = reactive<Record<SecretName, SecretMode>>({ appSecretKey: 'keep', secretId: 'keep', secretKey: 'keep', appKey: 'keep' })
const secretValues = reactive<Record<SecretName, string>>({ appSecretKey: '', secretId: '', secretKey: '', appKey: '' })
const tencentSecrets: { name: SecretName; label: string }[] = [{ name: 'appSecretKey', label: 'AppSecretKey' }, { name: 'secretId', label: 'SecretId' }, { name: 'secretKey', label: 'SecretKey' }]
const currentSecrets = computed(() => form.provider === 'TENCENT' ? tencentSecrets : [{ name: 'appKey' as SecretName, label: 'AppKey' }])
const tested = ref<CaptchaRecord>()
const latestVerification = computed(() => tested.value ?? saved.value?.lastVerification)
const verifying = ref(false)
let challenge: AbortController | undefined
const { busy, feedback, failed, run } = useFeedback()
// 表单变化后，上一份体验结果仍保存在历史中，当前表单需重新体验。
watch([form, secretModes, secretValues], () => { tested.value = undefined }, { deep: true })

function configured(name: SecretName): boolean {
  if (!saved.value) return false
  if (name === 'appKey') return saved.value.aliyun.appKeyConfigured
  if (name === 'appSecretKey') return saved.value.tencent.appSecretKeyConfigured
  if (name === 'secretId') return saved.value.tencent.secretIdConfigured
  return saved.value.tencent.secretKeyConfigured
}
function hasSecret(name: SecretName): boolean {
  return secretModes[name] === 'replace' ? Boolean(secretValues[name].trim()) : secretModes[name] === 'keep' && configured(name)
}
const complete = computed(() => {
  if (form.provider === 'ALIYUN_PNVS') return Boolean(form.aliyun.appId.trim()) && hasSecret('appKey')
  return Boolean(form.tencent.appId.trim()) && tencentSecrets.every((item) => hasSecret(item.name))
})
function acceptSettings(value: CaptchaSettings) {
  saved.value = value
  form.configVersion = value.configVersion
  form.enabled = value.enabled
  form.provider = value.provider
  form.tencent.appId = value.tencent.appId
  form.aliyun.appId = value.aliyun.appId
  for (const name of Object.keys(secretModes) as SecretName[]) {
    secretModes[name] = 'keep'
    secretValues[name] = ''
  }
  tested.value = undefined
}
function input(): CaptchaSettingsInput {
  const value: CaptchaSettingsInput = { configVersion: form.configVersion, enabled: form.enabled, provider: form.provider, tencent: { appId: form.tencent.appId.trim() }, aliyun: { appId: form.aliyun.appId.trim() } }
  // 两家配置同时提交，密钥只在明确替换或清空时附带对应字段。
  for (const name of Object.keys(secretModes) as SecretName[]) {
    if (secretModes[name] === 'replace' && !secretValues[name].trim()) throw new Error(`请填写 ${name}，或选择保持原值。`)
    if (name === 'appKey') {
      if (secretModes[name] === 'replace') value.aliyun.appKey = secretValues[name].trim()
      if (secretModes[name] === 'clear') value.aliyun.clearAppKey = true
    } else {
      if (secretModes[name] === 'replace') value.tencent[name] = secretValues[name].trim()
      if (secretModes[name] === 'clear') {
        if (name === 'appSecretKey') value.tencent.clearAppSecretKey = true
        if (name === 'secretId') value.tencent.clearSecretId = true
        if (name === 'secretKey') value.tencent.clearSecretKey = true
      }
    }
  }
  return value
}
async function load() {
  acceptSettings(await api<CaptchaSettings>('/admin/captcha/config', { admin: true }))
}
async function save() {
  await run(async () => {
    if (form.enabled && !complete.value) throw new Error('请补全所选供应商配置后启用，或关闭验证后保存当前配置。')
    acceptSettings(await api<CaptchaSettings>('/admin/captcha/config', { method: 'PUT', admin: true, body: input() }))
  }, '人机认证配置已保存并生效。')
}
async function restore() {
  await run(async () => acceptSettings(await api<CaptchaSettings>('/admin/captcha/restore-env', { method: 'POST', admin: true, body: { configVersion: form.configVersion } })), '已从当前进程环境恢复并保存为新版本。')
}
async function test() {
  if (busy.value) return
  await run(async () => {
    if (!complete.value) throw new Error('请先补全所选供应商配置，再发起体验验证。')
    const config = input()
    const controller = new AbortController()
    challenge = controller
    verifying.value = true
    try {
      const captcha = await requestCaptcha({ enabled: true, provider: config.provider, configVersion: config.configVersion, appId: config.provider === 'TENCENT' ? config.tencent.appId : config.aliyun.appId }, controller.signal)
      if (!captcha || controller.signal.aborted) return
      tested.value = await api<CaptchaRecord>('/admin/captcha/test', { method: 'POST', admin: true, body: { config, captcha }, signal: controller.signal })
    } finally {
      verifying.value = false
      if (challenge === controller) challenge = undefined
    }
  })
}
onUnmounted(() => challenge?.abort())
void run(load)
</script>

<template>
  <NCard title="认证设置">
    <NSpace v-if="saved" class="admin-feedback" align="center">
      <NTag>{{ saved.source === 'DATABASE' ? '后台已保存配置' : '进程环境配置' }}</NTag>
      <span>版本 {{ saved.configVersion }}</span><span>更新时间：{{ saved.updatedAt || '随进程启动读取' }}</span>
      <NTag :type="saved.configured ? 'success' : 'warning'">{{ saved.configured ? '已保存配置完整' : '已保存配置待补全' }}</NTag>
    </NSpace>
    <NAlert type="info" class="admin-feedback">字段完整表示可发起验证；实际服务是否可用以挑战和服务端核验结果为准。保存后立即生效，体验验证可单独发起。</NAlert>
    <form @submit.prevent="save">
      <NFormItem label="启用新创作人机验证"><NSwitch v-model:value="form.enabled" :disabled="busy || !saved" aria-label="启用新创作人机验证" /></NFormItem>
      <NFormItem label="认证供应商"><NSelect v-model:value="form.provider" :disabled="busy || !saved" :options="[{ label: '腾讯云验证码', value: 'TENCENT' }, { label: '阿里云图形认证', value: 'ALIYUN_PNVS' }]" /></NFormItem>
      <NFormItem v-if="form.provider === 'TENCENT'" label="腾讯 AppId"><NInput v-model:value="form.tencent.appId" :disabled="busy || !saved" placeholder="腾讯云验证码 AppId" :input-props="{ 'aria-label': '腾讯 AppId', autocomplete: 'off' }" /></NFormItem>
      <NFormItem v-else label="阿里 AppId"><NInput v-model:value="form.aliyun.appId" :disabled="busy || !saved" placeholder="阿里云图形认证方案 AppId" :input-props="{ 'aria-label': '阿里 AppId', autocomplete: 'off' }" /></NFormItem>
      <div v-for="secret in currentSecrets" :key="secret.name" class="captcha-secret">
        <NFormItem :label="`${secret.label} · ${configured(secret.name) ? '已配置' : '未配置'}`">
          <NSpace vertical style="width: 100%">
            <NSelect v-model:value="secretModes[secret.name]" :disabled="busy || !saved" :aria-label="`${secret.label}处理方式`" :options="[{ label: '保持原值', value: 'keep' }, { label: '替换密钥', value: 'replace' }, { label: '明确清空', value: 'clear' }]" />
            <NInput v-if="secretModes[secret.name] === 'replace'" v-model:value="secretValues[secret.name]" :disabled="busy" type="password" show-password-on="click" :placeholder="`输入新的 ${secret.label}`" :input-props="{ 'aria-label': `新的 ${secret.label}`, autocomplete: 'new-password' }" />
            <NAlert v-if="secretModes[secret.name] === 'clear'" type="warning">保存时将清空 {{ secret.label }}。启用中的必要密钥清空前，请关闭验证或选择另一家完整方案。</NAlert>
          </NSpace>
        </NFormItem>
      </div>
      <p>当前表单：{{ complete ? '所选方案字段完整' : '所选方案字段待补全' }}。切换供应商会保留另一家的配置。</p>
      <NSpace>
        <NButton type="primary" attr-type="submit" :loading="busy && !verifying" :disabled="busy || !saved">保存并生效</NButton>
        <NButton :loading="verifying" :disabled="busy || !saved" @click="test">体验验证</NButton>
        <NButton v-if="verifying" @click="challenge?.abort()">取消体验</NButton>
        <NButton :disabled="busy" @click="run(load)">重新读取配置</NButton>
        <NButton :disabled="busy || !saved" @click="restore">从环境配置恢复</NButton>
      </NSpace>
    </form>
    <p class="captcha-note">环境恢复使用当前进程已读取的值，保存为新版本。修改环境文件后需重启服务，令进程读取新值。</p>
    <NAlert v-if="latestVerification" class="admin-feedback" :type="latestVerification.result === 'PASSED' ? 'success' : 'warning'">
      {{ tested ? '当前表单体验结果' : '最近一次实际验证' }}：{{ captchaProviderLabel(latestVerification.provider) }} · {{ captchaResultLabel(latestVerification.result) }} · {{ latestVerification.durationMs }} ms
      <p>{{ latestVerification.purpose === 'ADMIN_TEST' ? '管理员体验（使用当次表单）' : '正式提交' }} · 版本 {{ latestVerification.configVersion }} · {{ latestVerification.createdAt }} · 请求 {{ latestVerification.requestId }}</p>
      <p v-if="latestVerification.code">{{ latestVerification.code }} {{ latestVerification.details?.message }}</p>
    </NAlert>
    <NAlert v-if="feedback" :type="failed ? 'error' : 'success'" class="admin-feedback">{{ feedback }}</NAlert>
  </NCard>
</template>

<style scoped>
.captcha-note { font-size: 12px; color: #706957; line-height: 1.8; }
.captcha-secret { max-width: 720px; }
</style>
