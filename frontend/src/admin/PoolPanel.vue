<script setup lang="ts">
import { ref } from 'vue'
import MediaImage from '../components/MediaImage.vue'
import {
  NAlert,
  NButton,
  NCard,
  NCheckbox,
  NFormItem,
  NInput,
  NEmpty,
} from 'naive-ui'
import { api } from '../api/client'
import type { ListResult, PoolImage } from '../api/types'
import { useFeedback } from './useFeedback'
const items = ref<PoolImage[]>([])
const files = ref<File[]>([])
const checked = ref(false)
const reason = ref('')
const { busy, feedback, failed, run } = useFeedback()
async function load() {
  items.value = (
    await api<ListResult<PoolImage>>('/admin/pool', { admin: true })
  ).items
}
function select(event: Event) {
  files.value = Array.from((event.target as HTMLInputElement).files ?? [])
  checked.value = false
}
async function upload() {
  await run(async () => {
    if (!files.value.length || !checked.value || !reason.value.trim())
      throw new Error('请选择图片，完成预先检查并填写检查说明。')
    for (const file of files.value) {
      const body = new FormData()
      body.set('image', file)
      body.set('checked', 'true')
      body.set('reason', reason.value)
      await api('/admin/pool', { method: 'POST', admin: true, body })
      files.value = files.value.filter((candidate) => candidate !== file)
    }
    files.value = []
    checked.value = false
    await load()
  }, '已检查的素材已入池，可用于灵感盲盒及离线固定展示。')
}
void run(load)
</script>
<template>
  <NCard title="预先检查的图片池"
    ><NAlert type="info"
      >图库素材用于灵感盲盒及大屏离线展示。请逐张检查画面及图片内文字，确认适合校园公共活动。</NAlert
    ><NFormItem label="选择图片" class="admin-feedback"
      ><input
        type="file"
        accept="image/jpeg,image/png,image/webp"
        multiple
        @change="select"
    /></NFormItem>
    <p v-if="files.length">已选择 {{ files.length }} 张图片</p>
    <NFormItem label="检查说明"
      ><NInput
        v-model:value="reason"
        type="textarea"
        placeholder="素材来源、检查人及检查结论" /></NFormItem
    ><NCheckbox v-model:checked="checked"
      >我已逐张检查选中的图片及其中的文字，确认适合公开展示。</NCheckbox
    >
    <div class="admin-feedback">
      <NButton
        type="primary"
        :disabled="!files.length || !checked || !reason.trim()"
        :loading="busy"
        @click="upload"
        >上传已检查素材</NButton
      >
    </div>
    <NEmpty v-if="!items.length" description="素材池暂无图片" />
    <div class="pool-grid">
      <figure v-for="item in items" :key="item.id">
        <MediaImage
          :src="item.thumbnailUrl || item.imageUrl"
          alt="已检查的图库素材"
          loading="lazy"
        />
        <figcaption>
          {{ item.id }}<small>{{ item.sha256 }}</small>
        </figcaption>
      </figure>
    </div></NCard
  ><NAlert
    v-if="feedback"
    :type="failed ? 'error' : 'success'"
    class="admin-feedback"
    >{{ feedback }}</NAlert
  >
</template>
