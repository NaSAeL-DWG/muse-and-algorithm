<script setup lang="ts">
import { reactive, ref, watch } from 'vue'
import {
  NAlert,
  NButton,
  NCard,
  NFormItem,
  NInput,
  NSelect,
  NSpace,
  NSwitch,
  NEmpty,
} from 'naive-ui'
import { api } from '../api/client'
import type { Activity, ListResult, Style } from '../api/types'
import { useFeedback } from './useFeedback'
import { stylePresets } from './stylePresets'
const props = defineProps<{ activity: Activity | null }>()
const items = ref<Style[]>([])
const editing = ref<Style | null>(null)
const selectedPreset = ref(stylePresets[0]!.id)
const presetOptions = stylePresets.map((preset) => ({
  label: preset.name,
  value: preset.id,
}))
const form = reactive({
  name: '',
  description: '',
  promptTemplate: '{{prompt}}',
  aspectRatio: '1:1',
  enabled: true,
})
const { busy, feedback, failed, run } = useFeedback()
async function load() {
  const activityId = props.activity?.id
  if (activityId) {
    const result = (
      await api<ListResult<Style>>(
        `/admin/styles?activityId=${activityId}`,
        { admin: true },
      )
    ).items
    // 切换活动后，旧请求的结果保持在原活动范围内。
    if (props.activity?.id === activityId) items.value = result
  }
}
watch(
  () => props.activity?.id,
  () => {
    items.value = []
    clear()
    void run(load)
  },
  { immediate: true },
)
function edit(item: Style) {
  editing.value = item
  Object.assign(form, item)
}
function clear() {
  editing.value = null
  Object.assign(form, {
    name: '',
    description: '',
    promptTemplate: '{{prompt}}',
    aspectRatio: '1:1',
    enabled: true,
  })
}
function applyPreset() {
  const preset = stylePresets.find((item) => item.id === selectedPreset.value)
  if (!preset || editing.value) return
  Object.assign(form, {
    name: preset.name,
    description: preset.description,
    promptTemplate: preset.promptTemplate,
    aspectRatio: '1:1',
    enabled: true,
  })
  feedback.value = ''
}
async function save() {
  await run(async () => {
    if (!props.activity) throw new Error('请先选择活动。')
    if (!form.name.trim() || !form.promptTemplate.trim())
      throw new Error('请填写画风名称和提示词模板。')
    const body = {
      name: form.name,
      description: form.description,
      promptTemplate: form.promptTemplate,
      aspectRatio: form.aspectRatio,
      enabled: form.enabled,
      activityId: props.activity.id,
      expectedVersion: editing.value?.stateVersion,
    }
    await api(`/admin/styles${editing.value ? `/${editing.value.id}` : ''}`, {
      method: editing.value ? 'PATCH' : 'POST',
      admin: true,
      body,
    })
    await load()
    clear()
  }, '画风已保存，新提交将使用当前模板。')
}
</script>
<template>
  <div class="admin-columns">
    <NCard title="活动画风"
      ><NEmpty v-if="!items.length" description="此活动暂无画风" />
      <article v-for="item in items" :key="item.id" class="admin-list-item">
        <div>
          <strong>{{ item.name }}</strong>
          <p>{{ item.description }}</p>
          <small
            >{{ item.aspectRatio }} · {{ item.enabled ? '已启用' : '已停用' }} ·
            v{{ item.stateVersion }}</small
          >
        </div>
        <NButton @click="edit(item)">编辑</NButton>
      </article></NCard
    ><NCard :title="editing ? '编辑画风' : '添加画风'"
      ><template v-if="!editing">
        <NFormItem label="内置画风预设">
          <NSelect v-model:value="selectedPreset" :options="presetOptions" :disabled="busy" />
        </NFormItem>
        <NButton :disabled="!activity || busy" @click="applyPreset">填入预设</NButton>
        <p>预设包含名称、介绍与提示词，可编辑后保存到当前活动。</p>
      </template>
      <NFormItem label="画风名称"
        ><NInput v-model:value="form.name" /></NFormItem
      ><NFormItem label="画风介绍"
        ><NInput v-model:value="form.description" /></NFormItem
      ><NFormItem label="提示词模板（{{prompt}}代表用户描述）"
        ><NInput
          v-model:value="form.promptTemplate"
          type="textarea" /></NFormItem
      ><NFormItem label="图片比例"
        ><NInput
          v-model:value="form.aspectRatio"
          placeholder="1:1" /></NFormItem
      ><NFormItem label="启用"
        ><NSwitch v-model:value="form.enabled" /></NFormItem
      ><NSpace
        ><NButton type="primary" :loading="busy" @click="save">保存画风</NButton
        ><NButton @click="clear">新建画风</NButton></NSpace
      ></NCard
    >
  </div>
  <NAlert
    v-if="feedback"
    :type="failed ? 'error' : 'success'"
    class="admin-feedback"
    >{{ feedback }}</NAlert
  >
</template>
