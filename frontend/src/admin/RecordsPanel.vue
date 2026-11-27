<script setup lang="ts">
import MediaImage from '../components/MediaImage.vue'
import { reactive, ref, watch } from 'vue'
import {
  NAlert,
  NButton,
  NCard,
  NInput,
  NSelect,
  NSpace,
  NTag,
  NEmpty,
} from 'naive-ui'
import { api } from '../api/client'
import type { Activity, Job, ListResult, ModerationRecord } from '../api/types'
import { useFeedback } from './useFeedback'
type Run = ModerationRecord
const props = defineProps<{ activity: Activity | null }>()
const filters = reactive({ checkKind: '', verdict: '' })
const records = ref<Run[]>([])
const cursor = ref<string>()
const reason = ref('按当前有效配置重新执行自动检查')
const inspection = ref<Run | null>(null)
const inspectionText = ref('')
function matchesText(record: Run): string {
  return Array.isArray(record.matches)
    ? record.matches.map(String).join('、')
    : ''
}
const { busy, feedback, failed, run } = useFeedback()
async function load(more = false) {
  const params = new URLSearchParams()
  if (props.activity) params.set('activityId', props.activity.id)
  if (filters.checkKind) params.set('checkKind', filters.checkKind)
  if (filters.verdict) params.set('verdict', filters.verdict)
  if (more && cursor.value) params.set('cursor', cursor.value)
  const result = await api<ListResult<Run>>(
    `/admin/moderation/records?${params}`,
    { admin: true },
  )
  records.value = more ? [...records.value, ...result.items] : result.items
  cursor.value = result.nextCursor
}
watch(
  () => props.activity?.id,
  () => {
    void run(() => load())
  },
  { immediate: true },
)
async function recheck(record: Run) {
  await run(async () => {
    const stage =
      record.artworkId && record.checkKind === 'IMAGE_AI' ? 'OUTPUT' : 'INPUT'
    const targetId = stage === 'OUTPUT' ? record.artworkId : record.jobId
    const target = await api<{ stateVersion: number }>(
      `/admin/${stage === 'OUTPUT' ? 'artworks' : 'generations'}/${targetId}`,
      { admin: true },
    )
    const result = await api<{ runId: string }>('/admin/moderation/runs', {
      method: 'POST',
      admin: true,
      idempotencyKey: crypto.randomUUID(),
      body: {
        stage,
        targetId,
        expectedVersion: target.stateVersion,
        reason: reason.value,
      },
    })
    await loadInspection(result.runId)
    await load()
  }, '自动复审已受理。判定由系统执行，稍后刷新查看结果。')
}
async function inspect(record: Run) {
  await run(() => loadInspection(record.id))
}
async function loadInspection(id: string) {
  inspection.value = await api<Run>(`/admin/moderation/runs/${id}`, {
    admin: true,
  })
  inspectionText.value = ''
  if (!inspection.value.textSnapshot) {
    const job = await api<Job>(`/admin/generations/${inspection.value.jobId}`, {
      admin: true,
    })
    inspectionText.value = `${job.nickname}：${job.prompt}`
  }
}
</script>
<template>
  <NCard title="自动审核记录"
    ><NSpace class="admin-feedback"
      ><NSelect
        v-model:value="filters.checkKind"
        style="width: 170px"
        :options="[
          { label: '全部检查', value: '' },
          { label: '关键词', value: 'KEYWORD' },
          { label: 'AI文字', value: 'PROMPT_AI' },
          { label: 'AI图片', value: 'IMAGE_AI' },
        ]"
      /><NSelect
        v-model:value="filters.verdict"
        style="width: 170px"
        :options="[
          { label: '全部结果', value: '' },
          { label: '通过', value: 'PASS' },
          { label: '拒绝', value: 'DENIED' },
          { label: '跳过', value: 'SKIPPED' },
          { label: '执行错误', value: 'ERROR' },
        ]"
      /><NButton :loading="busy" @click="run(() => load())"
        >筛选 / 刷新</NButton
      ></NSpace
    ><NInput
      v-model:value="reason"
      placeholder="本次自动复审的原因"
      class="admin-feedback"
    /><NEmpty v-if="!records.length" description="暂无匹配的审核记录" />
    <div class="admin-table-wrap" v-else>
      <table class="admin-table">
        <thead>
          <tr>
            <th>目标 / 时间</th>
            <th>检查</th>
            <th>判定与理由</th>
            <th>版本</th>
            <th>操作</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="record in records" :key="record.id">
            <td>
              {{ record.artworkId || record.jobId
              }}<small>{{ record.startedAt }}</small>
            </td>
            <td>
              {{ record.checkKind }}<small>{{ record.executionStatus }}</small>
            </td>
            <td>
              <NTag
                :type="
                  record.verdict === 'DENIED'
                    ? 'warning'
                    : record.executionStatus === 'ERROR'
                      ? 'error'
                      : 'default'
                "
                >{{ record.verdict || record.executionStatus }}</NTag
              >
              <p>{{ record.reason }}</p>
              <small v-if="matchesText(record)"
                >命中：{{ matchesText(record) }}</small
              >
            </td>
            <td>
              配置 {{ record.configVersion
              }}<small>内容 {{ record.contentVersion }}</small>
            </td>
            <td>
              <NSpace
                ><NButton size="small" @click="inspect(record)">详情</NButton
                ><NButton
                  v-if="
                    record.verdict === 'DENIED' ||
                    record.executionStatus === 'ERROR'
                  "
                  size="small"
                  :disabled="!reason.trim()"
                  :loading="busy"
                  @click="recheck(record)"
                  >自动复审</NButton
                ></NSpace
              >
            </td>
          </tr>
        </tbody>
      </table>
    </div>
    <NButton v-if="cursor" :loading="busy" @click="run(() => load(true))"
      >更多记录</NButton
    ></NCard
  ><NCard v-if="inspection" title="审核调用详情" class="admin-feedback"
    ><p class="admin-hint">
      配置 v{{ inspection.configVersion }} · 词库 v{{
        inspection.keywordVersion
      }}
      · 规则 {{ inspection.policyVersion }} · {{ inspection.provider }} ·
      {{ inspection.model || '未使用 AI 模型' }}
    </p>
    <dl v-if="inspection.textSnapshot" class="audit-snapshot">
      <dt>署名快照</dt>
      <dd>{{ inspection.textSnapshot.nickname }}</dd>
      <dt>用户描述快照</dt>
      <dd>{{ inspection.textSnapshot.prompt }}</dd>
      <dt>最终绘图提示词快照</dt>
      <dd>{{ inspection.textSnapshot.finalPrompt }}</dd>
    </dl>
    <p v-else>{{ inspectionText }}</p>
    <p>{{ inspection.reason }}</p>
    <p v-if="inspection.artworkId">
      <MediaImage
        class="admin-preview"
        :src="
          inspection.imageUrl ||
          `/api/admin/artworks/${inspection.artworkId}/image?variant=thumbnail`
        "
        alt="私有审核预览"
      />
    </p>
    <article
      v-for="attempt in inspection.attempts"
      :key="attempt.attemptNumber"
      class="admin-list-item"
    >
      <span
        >第 {{ attempt.attemptNumber }} 次 ·
        {{ attempt.verdict || attempt.errorCode }} ·
        {{ attempt.latencyMs }} ms</span
      ><span>{{ attempt.providerRequestId }}</span>
    </article>
    <NButton :loading="busy" @click="inspect(inspection)"
      >刷新检查结果</NButton
    ></NCard
  ><NAlert
    v-if="feedback"
    :type="failed ? 'error' : 'success'"
    class="admin-feedback"
    >{{ feedback }}</NAlert
  >
</template>
