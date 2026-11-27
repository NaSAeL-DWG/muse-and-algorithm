<script setup lang="ts">
import { onBeforeUnmount, ref } from 'vue'
import { NAlert, NButton, NCard, NSpace, NTag } from 'naive-ui'
import { api, adminErrorMessage } from '../api/client'
import type { MediaStatus } from '../api/types'

const status = ref<MediaStatus>()
const busy = ref(false)
const error = ref('')
let request: AbortController | undefined
let disposed = false

async function refresh() {
  if (busy.value || disposed) return
  busy.value = true
  const controller = new AbortController()
  request = controller
  try {
    const result = await api<MediaStatus>('/admin/media/status', {
      admin: true,
      signal: AbortSignal.any([controller.signal, AbortSignal.timeout(15000)]),
    })
    if (disposed || controller.signal.aborted) return
    status.value = result
    error.value = ''
  } catch (cause) {
    if (!disposed && !controller.signal.aborted) error.value = adminErrorMessage(cause)
  } finally {
    if (!disposed) busy.value = false
  }
}
onBeforeUnmount(() => { disposed = true; request?.abort() })
void refresh()
</script>

<template>
  <NCard title="图片存储与执行节点">
    <NSpace v-if="status" class="admin-feedback">
      <NTag>{{ status.mode === 'remote' ? '国内节点与私有对象存储' : '本地图片存储' }}</NTag>
      <NTag :type="status.reachable ? 'success' : 'warning'">{{ status.reachable ? '连接就绪' : '连接待恢复' }}</NTag>
      <NTag :type="status.posterSupported ? 'success' : 'warning'">{{ status.posterSupported ? '海报能力就绪' : '海报能力待配置' }}</NTag>
    </NSpace>
    <p v-if="status?.mode === 'remote'">作品在国内处理并保存到私有桶；三端通过授权链接显示和下载，海报由国内节点装裱。</p>
    <p v-else-if="status">作品在当前服务保存，收藏海报由浏览器装裱。</p>
    <p v-if="status?.code" class="admin-hint">诊断代码：{{ status.code }}</p>
    <NAlert v-if="error" type="error" class="admin-feedback">{{ error }}</NAlert>
    <NButton :loading="busy" @click="refresh" data-testid="refresh-media-status">刷新节点诊断</NButton>
    <p class="admin-hint">绘图与审核连接继续在对应配置页管理。保存并生效后应用于新任务，模型列表和能力测试通过当前执行节点访问供应商。</p>
  </NCard>
</template>
