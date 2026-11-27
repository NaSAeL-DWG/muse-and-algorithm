<script setup lang="ts">
import { ref } from 'vue'
import {
  NAlert,
  NButton,
  NCard,
  NInput,
  NPopconfirm,
  NSpace,
  NTag,
} from 'naive-ui'
import { api } from '../api/client'
import type { Activity, ListResult } from '../api/types'
import { useFeedback } from './useFeedback'
const props = defineProps<{ activity: Activity | null }>()
const emit = defineEmits<{ changed: [] }>()
const emergency = ref(false)
const reason = ref('')
const archiveId = ref('')
interface Action {
  id: string
  action: string
  targetId: string
  reason: string
  createdAt: string
  actor: string
}
const actions = ref<Action[]>([])
const { busy, feedback, failed, run } = useFeedback()
async function load() {
  const [state, history] = await Promise.all([
    api<{ enabled: boolean }>('/admin/emergency', { admin: true }),
    api<ListResult<Action>>('/admin/actions', { admin: true }),
  ])
  emergency.value = state.enabled
  actions.value = history.items
}
async function toggleEmergency() {
  await run(async () => {
    await api('/admin/emergency', {
      method: 'POST',
      admin: true,
      body: { enabled: !emergency.value },
    })
    await load()
  }, '应急预设已更新，仅作用于新任务。')
}
async function archive() {
  if (!props.activity) return
  await run(async () => {
    const result = await api<{ archiveId: string }>(
      `/admin/activities/${props.activity!.id}/archive`,
      {
        method: 'POST',
        admin: true,
        body: {
          expectedVersion: props.activity!.stateVersion,
          reason: reason.value,
        },
      },
    )
    archiveId.value = result.archiveId
    emit('changed')
    await load()
  }, '活动归档已建立，活动与作品关联完整保留。')
}
void run(load)
</script>
<template>
  <div class="admin-columns">
    <NCard title="现场应急预设"
      ><NTag :type="emergency ? 'warning' : 'default'">{{
        emergency ? '应急模式已开启' : '正常配置'
      }}</NTag>
      <p>
        开启后新任务使用预先检查的本地图片池，开启关键词前审，关闭 AI
        前审和后审。进行中的任务沿用原快照。
      </p>
      <p>退出后恢复开启前保存的绘图和审核配置。</p>
      <NPopconfirm @positive-click="toggleEmergency"
        ><template #trigger
          ><NButton :type="emergency ? 'primary' : 'warning'" :loading="busy">{{
            emergency ? '退出并恢复原配置' : '启用应急预设'
          }}</NButton></template
        >{{
          emergency
            ? '恢复开启应急前的配置？'
            : '为新任务启用应急预设？请确认图片池已有检查合格的素材。'
        }}</NPopconfirm
      ></NCard
    ><NCard title="导出与归档"
      ><p v-if="activity">当前活动：{{ activity.name }}</p>
      <NSpace
        ><a
          v-if="activity"
          :href="`/api/admin/activities/${activity.id}/export`"
          target="_blank"
          rel="noopener"
          >导出活动数据 JSON ↗</a
        ></NSpace
      ><NInput
        v-model:value="reason"
        type="textarea"
        placeholder="归档原因"
        class="admin-feedback"
      /><NPopconfirm @positive-click="archive"
        ><template #trigger
          ><NButton :disabled="!activity || !reason.trim()" :loading="busy"
            >建立活动归档</NButton
          ></template
        >归档将保存活动数据与媒体索引，保留活动和作品关联。确定继续？</NPopconfirm
      >
      <p v-if="archiveId">归档编号：{{ archiveId }}</p></NCard
    >
  </div>
  <NCard title="管理操作记录" class="admin-feedback"
    ><NButton :loading="busy" @click="run(load)">刷新记录</NButton>
    <article v-for="item in actions" :key="item.id" class="admin-list-item">
      <div>
        <strong>{{ item.action }}</strong>
        <p>{{ item.targetId }} · {{ item.reason }}</p>
      </div>
      <small>{{ item.actor }} · {{ item.createdAt }}</small>
    </article></NCard
  ><NAlert
    v-if="feedback"
    :type="failed ? 'error' : 'success'"
    class="admin-feedback"
    >{{ feedback }}</NAlert
  >
</template>
