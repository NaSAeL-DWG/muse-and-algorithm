<script setup lang="ts">
import { reactive, ref } from 'vue'
import {
  NAlert,
  NButton,
  NCard,
  NFormItem,
  NInput,
  NSpace,
  NTag,
} from 'naive-ui'
import { api } from '../api/client'
import { useFeedback } from './useFeedback'
interface Keywords {
  version: number
  terms: string[]
  source: string
  license: string
  attribution: string
  normalization: string
}
const keywords = reactive<Keywords>({
  version: 0,
  terms: [],
  source: '',
  license: '',
  attribution: '',
  normalization: '',
})
const terms = ref('')
const sample = ref('金色银杏与牛奶色的校园晨光')
const testResult = ref<{
  matched: boolean
  matches: string[]
  normalized: string
}>()
const { busy, feedback, failed, run } = useFeedback()
async function load() {
  Object.assign(
    keywords,
    await api<Keywords>('/admin/moderation/keywords', { admin: true }),
  )
  terms.value = keywords.terms.join('\n')
}
async function save() {
  await run(async () => {
    await api('/admin/moderation/keywords', {
      method: 'PUT',
      admin: true,
      body: {
        ...keywords,
        terms: terms.value
          .split('\n')
          .map((term) => term.trim())
          .filter(Boolean),
        expectedVersion: keywords.version,
      },
    })
    await load()
  }, '新词库版本已保存。')
}
async function test() {
  await run(async () => {
    testResult.value = await api('/admin/moderation/keywords/test', {
      method: 'POST',
      admin: true,
      body: { text: sample.value, version: keywords.version },
    })
  }, '样例检查完成。')
}
void run(load)
</script>
<template>
  <div class="admin-columns">
    <NCard title="关键词版本"
      ><NTag>v{{ keywords.version }} · {{ keywords.terms.length }} 条</NTag>
      <p class="admin-hint">归一化版本：{{ keywords.normalization }}</p>
      <NFormItem label="词条（每行一条）"
        ><NInput
          v-model:value="terms"
          type="textarea"
          :autosize="{ minRows: 10, maxRows: 24 }" /></NFormItem
      ><NFormItem label="来源与固定提交"
        ><NInput v-model:value="keywords.source" /></NFormItem
      ><NFormItem label="许可链接"
        ><NInput v-model:value="keywords.license" /></NFormItem
      ><NFormItem label="署名与筛选说明"
        ><NInput
          v-model:value="keywords.attribution"
          type="textarea" /></NFormItem
      ><NSpace
        ><NButton type="primary" :loading="busy" @click="save"
          >保存新词库版本</NButton
        ><NButton :loading="busy" @click="run(load)">刷新</NButton></NSpace
      ></NCard
    ><NCard title="样例测试"
      ><NFormItem label="测试文本"
        ><NInput
          v-model:value="sample"
          type="textarea"
          :autosize="{ minRows: 5 }" /></NFormItem
      ><NButton :loading="busy" @click="test">测试当前词库</NButton
      ><NAlert
        v-if="testResult"
        :type="testResult.matched ? 'warning' : 'success'"
        class="admin-feedback"
        >{{
          testResult.matched
            ? `命中：${testResult.matches.join('、')}`
            : '未命中词条'
        }}
        <p>归一化结果：{{ testResult.normalized }}</p></NAlert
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
