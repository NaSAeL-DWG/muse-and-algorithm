<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { NAlert, NButton, NCard, NDatePicker, NEmpty, NFormItem, NInput, NPagination, NSelect, NSpace, NSwitch, NTag } from 'naive-ui'
import { api } from '../api/client'
import type { Activity } from '../api/types'
import { captchaProviderLabel, captchaResultLabel, type CaptchaRecord, type CaptchaStats } from '../api/captcha'
import { useFeedback } from './useFeedback'

const props = defineProps<{ kind: 'stats' | 'history'; activities: Activity[] }>()
const rangePreset = ref('30')
const range = ref<[number, number]>(dateRange('30'))
const filters = reactive({ provider: '', activityId: '', result: '', purpose: '', requestId: '', jobId: '', includeTests: false, interval: 'day' })
const records = ref<CaptchaRecord[]>([])
const stats = ref<CaptchaStats>()
const statsIncludeTests = ref(false)
const page = ref(1)
const pageSize = ref(20)
const total = ref(0)
const inspection = ref<CaptchaRecord>()
const { busy, feedback, failed, run } = useFeedback()
const activityOptions = computed(() => [{ label: '全部活动', value: '' }, ...props.activities.map((item) => ({ label: item.name, value: item.id }))])

function dateRange(value: string): [number, number] {
  const end = new Date()
  const start = new Date(end)
  start.setHours(0, 0, 0, 0)
  start.setDate(start.getDate() - (Number(value) - 1))
  return [start.getTime(), end.getTime()]
}
function changeRange(value: string) {
  rangePreset.value = value
  if (value !== 'custom') range.value = dateRange(value)
}
function query(): URLSearchParams {
  if (!range.value || range.value[1] <= range.value[0]) throw new Error('请选择有效的起止时间。')
  if (range.value[1] - range.value[0] > 366 * 86400000) throw new Error('查询时间范围最多为 366 天。')
  const params = new URLSearchParams({ start: new Date(range.value[0]).toISOString(), end: new Date(range.value[1]).toISOString() })
  if (filters.provider) params.set('provider', filters.provider)
  if (filters.activityId) params.set('activityId', filters.activityId)
  return params
}
async function load(resetPage = true) {
  const params = query()
  if (props.kind === 'stats') {
    params.set('includeTests', String(filters.includeTests))
    params.set('interval', filters.interval)
    stats.value = await api<CaptchaStats>(`/admin/captcha/stats?${params}`, { admin: true })
    statsIncludeTests.value = filters.includeTests
    return
  }
  if (resetPage) page.value = 1
  params.set('page', String(page.value))
  params.set('pageSize', String(pageSize.value))
  for (const key of ['result', 'purpose', 'requestId', 'jobId'] as const) {
    if (filters[key].trim()) params.set(key, filters[key].trim())
  }
  const result = await api<{ items: CaptchaRecord[]; total: number; page: number; pageSize: number }>(`/admin/captcha/records?${params}`, { admin: true })
  records.value = result.items
  total.value = result.total
  page.value = result.page
  inspection.value = undefined
}
async function goToPage(value: number) {
  page.value = value
  await run(() => load(false))
}
function formatTime(value: string): string {
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString('zh-CN', { hour12: false })
}
const metrics = computed(() => {
  const value = stats.value
  if (!value) return []
  return [
    ['服务端校验总数', String(value.total)], ['通过', String(value.passed)], ['拒绝', String(value.rejected)],
    ['服务异常', String(value.errors)], ['入口拦截', String(value.blocked)],
    ['通过率', value.passed + value.rejected ? `${(value.passRate * 100).toFixed(1)}%` : '—'],
    ['平均耗时', `${value.averageDurationMs.toFixed(1)} ms`], ['P95 耗时', `${value.p95DurationMs.toFixed(1)} ms`],
  ]
})
const trendMax = computed(() => Math.max(1, ...(stats.value?.trend ?? []).map((item) => item.passed + item.rejected + item.errors + item.blocked)))
const trendKeys = ['passed', 'rejected', 'errors', 'blocked'] as const
const trendLabels = { passed: '通过', rejected: '拒绝', errors: '异常', blocked: '拦截' }
const trendColors = { passed: '#487d65', rejected: '#b38c3a', errors: '#be6661', blocked: '#85818e' }
// Naive UI 复用相同类型的页签内容时，按当前子页重新读取对应数据。
watch(() => props.kind, () => { void run(() => load()) }, { immediate: true })
</script>

<template>
  <NCard :title="kind === 'stats' ? '服务端认证统计' : '认证历史'">
    <NAlert type="info" class="admin-feedback">
      <template v-if="kind === 'stats'">统计以到达服务端的校验记录为准。浏览器取消、关闭页面和 SDK 加载失败可能没有服务端记录；通过率按明确通过和拒绝次数计算，服务异常与入口拦截单列。</template>
      <template v-else>验证结果与任务受理分别记录。验证通过后，任务仍可能因队列、活动状态等原因未被受理。历史独立保存，查询默认最近 30 天。</template>
    </NAlert>
    <div class="captcha-filters">
      <NFormItem label="时间范围"><NSelect :value="rangePreset" :options="[{ label: '今天', value: '1' }, { label: '最近 7 天', value: '7' }, { label: '最近 30 天', value: '30' }, { label: '自定义', value: 'custom' }]" @update:value="changeRange" /></NFormItem>
      <NFormItem label="起止时间" class="captcha-range"><NDatePicker v-model:value="range" type="datetimerange" :disabled="rangePreset !== 'custom'" style="width: 100%" /></NFormItem>
      <NFormItem label="供应商"><NSelect v-model:value="filters.provider" :options="[{ label: '全部供应商', value: '' }, { label: '腾讯云验证码', value: 'TENCENT' }, { label: '阿里云图形认证', value: 'ALIYUN_PNVS' }]" /></NFormItem>
      <NFormItem label="活动"><NSelect v-model:value="filters.activityId" :options="activityOptions" /></NFormItem>
      <template v-if="kind === 'history'">
        <NFormItem label="认证结果"><NSelect v-model:value="filters.result" :options="[{ label: '全部结果', value: '' }, { label: '通过', value: 'PASSED' }, { label: '拒绝', value: 'REJECTED' }, { label: '服务异常', value: 'ERROR' }, { label: '入口拦截', value: 'BLOCKED' }]" /></NFormItem>
        <NFormItem label="用途"><NSelect v-model:value="filters.purpose" :options="[{ label: '全部用途', value: '' }, { label: '正式提交', value: 'SUBMIT' }, { label: '管理员体验', value: 'ADMIN_TEST' }]" /></NFormItem>
        <NFormItem label="请求编号"><NInput v-model:value="filters.requestId" :input-props="{ 'aria-label': '请求编号' }" placeholder="精确定位请求编号" /></NFormItem>
        <NFormItem label="任务编号"><NInput v-model:value="filters.jobId" :input-props="{ 'aria-label': '任务编号' }" placeholder="精确定位任务编号" /></NFormItem>
      </template>
      <template v-else>
        <NFormItem label="趋势间隔"><NSelect v-model:value="filters.interval" :options="[{ label: '按小时', value: 'hour' }, { label: '按天', value: 'day' }]" /></NFormItem>
        <NFormItem label="包含管理员体验"><NSwitch v-model:value="filters.includeTests" aria-label="包含管理员体验" /></NFormItem>
      </template>
    </div>
    <NButton type="primary" :loading="busy" @click="run(() => load())">筛选 / 刷新</NButton>
    <NAlert v-if="feedback" :type="failed ? 'error' : 'success'" class="admin-feedback">{{ feedback }}</NAlert>

    <template v-if="kind === 'stats' && stats">
      <div class="captcha-metrics"><div v-for="metric in metrics" :key="metric[0]" class="captcha-metric"><span>{{ metric[0] }}</span><strong>{{ metric[1] }}</strong></div></div>
      <p class="captcha-note">校验总数统计实际调用供应商的次数；入口拦截包括缺少凭证、版本变化和本地重放拦截。当前结果{{ statsIncludeTests ? '包含' : '排除' }}管理员体验。同一已受理任务的幂等重试复用原记录。</p>
      <p class="captcha-note">统计范围：{{ formatTime(stats.start) }} 至 {{ formatTime(stats.end) }}</p>
      <h3>认证趋势</h3>
      <NSpace><span v-for="key in trendKeys" :key="key" class="captcha-legend"><i :style="{ background: trendColors[key] }" />{{ trendLabels[key] }}</span></NSpace>
      <NEmpty v-if="!stats.trend.length" description="该范围内暂无认证数据" />
      <div v-else class="captcha-chart-wrap">
        <div class="captcha-chart" role="img" aria-label="按时间展示通过、拒绝、异常和入口拦截次数的堆叠柱状图">
          <div v-for="item in stats.trend" :key="item.bucket" class="captcha-column" :title="`${formatTime(item.bucket)}：通过 ${item.passed}，拒绝 ${item.rejected}，异常 ${item.errors}，拦截 ${item.blocked}`">
            <div class="captcha-bars"><div v-for="key in trendKeys" :key="key" :style="{ height: `${item[key] / trendMax * 160}px`, background: trendColors[key] }" /></div>
            <span>{{ formatTime(item.bucket) }}</span>
          </div>
        </div>
      </div>
      <details v-if="stats.trend.length"><summary>查看趋势明细</summary><div class="admin-table-wrap"><table class="admin-table"><thead><tr><th>时间</th><th>通过</th><th>拒绝</th><th>异常</th><th>入口拦截</th></tr></thead><tbody><tr v-for="item in stats.trend" :key="item.bucket"><td>{{ formatTime(item.bucket) }}</td><td>{{ item.passed }}</td><td>{{ item.rejected }}</td><td>{{ item.errors }}</td><td>{{ item.blocked }}</td></tr></tbody></table></div></details>
    </template>
    <template v-if="kind === 'history'">
      <NEmpty v-if="!records.length && !busy" description="暂无匹配的认证记录" class="admin-feedback" />
      <div v-else class="admin-table-wrap admin-feedback"><table class="admin-table"><thead><tr><th>时间 / 供应商</th><th>用途 / 配置</th><th>结果 / 耗时</th><th>活动</th><th>请求 / 任务</th><th>操作</th></tr></thead><tbody>
        <tr v-for="record in records" :key="record.id">
          <td>{{ formatTime(record.createdAt) }}<small>{{ captchaProviderLabel(record.provider) }}</small></td>
          <td>{{ record.purpose === 'ADMIN_TEST' ? '管理员体验' : '正式提交' }}<small>版本 {{ record.configVersion }}</small></td>
          <td><NTag :type="record.result === 'PASSED' ? 'success' : record.result === 'ERROR' ? 'error' : 'warning'">{{ captchaResultLabel(record.result) }}</NTag><small>{{ record.durationMs }} ms · {{ record.code }}</small></td>
          <td>{{ activities.find((item) => item.id === record.activityId)?.name || record.activityId || '—' }}</td>
          <td>{{ record.requestId }}<small>{{ record.jobId || (record.purpose === 'ADMIN_TEST' ? '体验验证，无生成任务' : '未受理任务') }}</small><small v-if="record.purpose !== 'ADMIN_TEST'">{{ record.accepted ? '任务已受理' : '任务未受理' }}</small></td>
          <td><NButton size="small" @click="inspection = record">详情</NButton></td>
        </tr>
      </tbody></table></div>
      <NPagination :page="page" :page-size="pageSize" :item-count="total" :disabled="busy" @update:page="goToPage" />
      <NCard v-if="inspection" title="认证详情" class="admin-feedback">
        <p>记录 {{ inspection.id }} · 请求 {{ inspection.requestId }} · 配置版本 {{ inspection.configVersion }}</p>
        <p>{{ captchaResultLabel(inspection.result) }} · {{ inspection.durationMs }} ms · {{ inspection.code }} · {{ inspection.upstreamCalled ? '已调用供应商' : '入口拦截' }}</p>
        <template v-if="inspection.details"><p v-if="inspection.details.upstreamCode">供应商错误码：{{ inspection.details.upstreamCode }}</p><p v-if="inspection.details.message">脱敏原因：{{ inspection.details.message }}</p><p v-if="inspection.details.description">详细信息：{{ inspection.details.description }}</p><p v-if="inspection.details.httpStatus">上游状态：HTTP {{ inspection.details.httpStatus }}</p><p v-if="inspection.details.requestId">上游请求编号：{{ inspection.details.requestId }}</p></template>
        <NButton size="small" @click="inspection = undefined">关闭详情</NButton>
      </NCard>
    </template>
  </NCard>
</template>

<style scoped>
.captcha-filters { display: grid; grid-template-columns: repeat(auto-fit, minmax(180px, 1fr)); gap: 0 16px; }
.captcha-range { grid-column: span 2; }
.captcha-metrics { display: grid; grid-template-columns: repeat(auto-fit, minmax(145px, 1fr)); gap: 12px; margin: 24px 0 12px; }
.captcha-metric { padding: 18px; border: 1px solid #e5dfd2; display: flex; flex-direction: column; gap: 10px; }
.captcha-metric span, .captcha-note { color: #706957; font-size: 12px; line-height: 1.8; }
.captcha-metric strong { font-size: 23px; font-weight: 500; }
.captcha-legend { display: inline-flex; gap: 6px; align-items: center; font-size: 12px; }
.captcha-legend i { width: 10px; height: 10px; display: inline-block; }
.captcha-chart-wrap { overflow-x: auto; margin: 20px 0; }
.captcha-chart { display: flex; align-items: flex-end; gap: 14px; min-height: 220px; padding: 8px 0; }
.captcha-column { flex: 1 0 60px; max-width: 110px; min-width: 60px; }
.captcha-bars { height: 160px; display: flex; flex-direction: column-reverse; justify-content: flex-start; border-bottom: 1px solid #d4c8b2; }
.captcha-column > span { display: block; font-size: 10px; line-height: 1.5; margin-top: 8px; overflow-wrap: anywhere; }
details summary { cursor: pointer; margin: 12px 0; }
.n-card p { overflow-wrap: anywhere; }
@media (max-width: 620px) { .captcha-range { grid-column: auto; } .captcha-filters { display: block; } }
</style>
