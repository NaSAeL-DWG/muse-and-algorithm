<script setup lang="ts">
import MediaImage from '../components/MediaImage.vue'
import { ref, watch } from 'vue'
import {
  NAlert,
  NButton,
  NCard,
  NEmpty,
  NInput,
  NPopconfirm,
  NSelect,
  NSpace,
  NTag,
} from 'naive-ui'
import { api } from '../api/client'
import type { Activity, Artwork, Job, ListResult } from '../api/types'
import { jobLabel } from '../api/types'
import { useFeedback } from './useFeedback'
const props = defineProps<{ activity: Activity | null }>()
const items = ref<Artwork[]>([])
const jobs = ref<Job[]>([])
const cursor = ref<string>()
const status = ref('')
const reason = ref('')
const showJobs = ref(false)
const { busy, feedback, failed, run } = useFeedback()
function selectMode(value: boolean) {
  showJobs.value = value
  status.value = ''
  void run(() => load())
}
async function load(more = false) {
  const params = new URLSearchParams()
  if (props.activity) params.set('activityId', props.activity.id)
  if (status.value) params.set('status', status.value)
  if (more && cursor.value) params.set('cursor', cursor.value)
  if (showJobs.value) {
    const result = await api<ListResult<Job>>(`/admin/generations?${params}`, {
      admin: true,
    })
    jobs.value = more ? [...jobs.value, ...result.items] : result.items
    cursor.value = result.nextCursor
  } else {
    const result = await api<ListResult<Artwork>>(`/admin/artworks?${params}`, {
      admin: true,
    })
    items.value = more ? [...items.value, ...result.items] : result.items
    cursor.value = result.nextCursor
  }
}
watch(
  () => props.activity?.id,
  () => {
    void run(() => load())
  },
  { immediate: true },
)
async function action(item: Artwork, operation: string) {
  await run(
    async () => {
      if (operation !== 'reveal' && !reason.value.trim())
        throw new Error('请填写管理操作原因。')
      await api(`/admin/artworks/${item.id}/${operation}`, {
        method: 'POST',
        admin: true,
        body: { reason: reason.value, expectedVersion: item.stateVersion },
        idempotencyKey: crypto.randomUUID(),
      })
      await load()
    },
    operation === 'reveal' ? '重新揭幕请求已发出。' : '作品状态已更新。',
  )
}
async function recheck(job: Job) {
  await run(async () => {
    const current = await api<Job>(`/admin/generations/${job.id}`, {
      admin: true,
    })
    const output = Boolean(current.artwork)
    const targetId = current.artwork?.id ?? current.id
    const expectedVersion =
      current.artwork?.stateVersion ?? current.stateVersion
    await api('/admin/moderation/runs', {
      method: 'POST',
      admin: true,
      body: {
        stage: output ? 'OUTPUT' : 'INPUT',
        targetId,
        expectedVersion,
        reason: reason.value,
      },
      idempotencyKey: crypto.randomUUID(),
    })
    await load()
  }, '自动复审已受理。')
}

async function recheckArtwork(item: Artwork) {
  await run(async () => {
    const current = await api<Artwork>(`/admin/artworks/${item.id}`, {
      admin: true,
    })
    await api('/admin/moderation/runs', {
      method: 'POST',
      admin: true,
      body: {
        stage: 'OUTPUT',
        targetId: item.id,
        expectedVersion: current.stateVersion,
        reason: reason.value,
      },
      idempotencyKey: crypto.randomUUID(),
    })
    await load()
  }, '自动图片复审已受理。')
}

async function resolveUnknown(job: Job) {
  await run(async () => {
    if (!reason.value.trim())
      throw new Error('请填写向供应商核实未生成结果的依据。')
    const current = await api<Job>(`/admin/generations/${job.id}`, {
      admin: true,
    })
    await api(`/admin/generations/${job.id}/resolve-unknown`, {
      method: 'POST',
      admin: true,
      body: { expectedVersion: current.stateVersion, reason: reason.value },
    })
    await load()
  }, '核实依据已记录，参与者可以重新提交创作。')
}

async function recoverResult(job: Job) {
  await run(async () => {
    if (!reason.value.trim()) throw new Error('请填写本次恢复下载的原因。')
    const current = await api<Job>(`/admin/generations/${job.id}`, {
      admin: true,
    })
    await api(`/admin/generations/${job.id}/recover-result`, {
      method: 'POST',
      admin: true,
      body: { expectedVersion: current.stateVersion, reason: reason.value },
    })
    await load()
  }, '已有结果下载恢复任务已受理，完成后继续原任务的图片检查。')
}
</script>
<template>
  <NCard title="作品巡视与任务查询"
    ><NSpace class="admin-feedback"
      ><NButton
        :type="!showJobs ? 'primary' : 'default'"
        @click="selectMode(false)"
        >作品巡视</NButton
      ><NButton
        :type="showJobs ? 'primary' : 'default'"
        @click="selectMode(true)"
        >生成任务</NButton
      ><NSelect
        v-model:value="status"
        style="width: 170px"
        :options="
          (showJobs
            ? [
                'QUEUED',
                'CHECKING_INPUT',
                'GENERATING',
                'SUCCEEDED',
                'DENIED',
                'ERROR',
                'UNKNOWN',
              ]
            : ['APPROVED', 'WITHDRAWN', 'DENIED', 'ERROR', 'PENDING']
          )
            .map((value) => ({ label: value, value }))
            .concat([{ label: '全部状态', value: '' }])
        "
      /><NButton :loading="busy" @click="run(() => load())"
        >筛选 / 刷新</NButton
      ></NSpace
    ><NInput
      v-model:value="reason"
      placeholder="撤展、误撤恢复或自动复审原因"
      class="admin-feedback"
    />
    <p class="admin-hint">撤展原因会展示给作品作者，请填写清晰、具体的说明。</p>
    <div v-if="showJobs">
      <NEmpty v-if="!jobs.length" description="暂无生成任务" />
      <article v-for="job in jobs" :key="job.id" class="admin-list-item">
        <div>
          <strong>{{ job.nickname }} · {{ jobLabel(job) }}</strong>
          <p>{{ job.prompt }}</p>
          <p>{{ job.reason }}</p>
          <p v-if="job.withdrawalReason">撤展原因：{{ job.withdrawalReason }}</p>
          <small>{{ job.id }} · {{ job.createdAt }}</small>
        </div>
        <NButton
          v-if="
            job.status === 'DENIED' ||
            (job.status === 'ERROR' && job.errorCode === 'MODERATION_ERROR') ||
            job.artwork?.status === 'DENIED' ||
            job.artwork?.status === 'ERROR'
          "
          :disabled="!reason.trim()"
          :loading="busy"
          @click="recheck(job)"
          >自动复审</NButton
        >
        <NButton
          v-if="job.status === 'UNKNOWN' && job.canRecover"
          :disabled="!reason.trim()"
          :loading="busy"
          @click="recoverResult(job)"
          >恢复已有结果下载</NButton
        >
        <NPopconfirm
          v-if="job.status === 'UNKNOWN' && !job.canRecover"
          @positive-click="resolveUnknown(job)"
        >
          <template #trigger
            ><NButton :disabled="!reason.trim()" :loading="busy"
              >已核实未生成</NButton
            ></template
          >
          请确认供应商明确表示本次请求未产生图片，并已在原因中记录核实依据。此操作会释放参与者的任务占位。
        </NPopconfirm>
      </article>
    </div>
    <div v-else class="admin-artworks">
      <NEmpty v-if="!items.length" description="暂无匹配的作品" />
      <article v-for="item in items" :key="item.id" class="admin-artwork">
        <MediaImage
          :src="`/api/admin/artworks/${item.id}/image`"
          :alt="item.title"
          loading="lazy"
        />
        <div>
          <NTag>{{ item.status }} · v{{ item.stateVersion }}</NTag>
          <h3>{{ item.title }}</h3>
          <p>
            {{ item.nickname }} ·
            {{ item.source === 'FALLBACK' ? '灵感盲盒' : 'AI绘图' }}
          </p>
          <p>{{ item.prompt }}</p>
          <!-- 状态切换时重建操作区，确认弹层的异步按钮状态不会复用到另一项管理动作。 -->
          <div
            :key="`${item.id}-${item.status}-${item.stateVersion}`"
            class="admin-artwork-actions"
          >
            <template v-if="item.status === 'APPROVED'">
              <NPopconfirm
                key="withdraw"
                @positive-click="action(item, 'withdraw')"
              >
                <template #trigger
                  ><NButton
                    size="small"
                    type="warning"
                    :disabled="!reason.trim()"
                    >撤展</NButton
                  ></template
                >
                撤展后立即收回公开图片并从大屏移除，确定继续？
              </NPopconfirm>
              <NButton
                key="reveal"
                size="small"
                :loading="busy"
                @click="action(item, 'reveal')"
                >重新揭幕</NButton
              >
            </template>
            <NButton
              v-else-if="item.status === 'WITHDRAWN'"
              key="restore"
              size="small"
              :disabled="!reason.trim()"
              :loading="busy"
              @click="action(item, 'restore')"
              >误撤恢复</NButton
            >
            <NButton
              v-else-if="item.status === 'DENIED' || item.status === 'ERROR'"
              key="review"
              size="small"
              :disabled="!reason.trim()"
              :loading="busy"
              @click="recheckArtwork(item)"
              >自动图片复审</NButton
            >
          </div>
        </div>
      </article>
    </div>
    <NButton v-if="cursor" :loading="busy" @click="run(() => load(true))"
      >更多内容</NButton
    ></NCard
  ><NAlert
    v-if="feedback"
    :type="failed ? 'error' : 'success'"
    class="admin-feedback"
    >{{ feedback }}</NAlert
  >
</template>
