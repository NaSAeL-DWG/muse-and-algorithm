<script setup lang="ts">
import { computed, onUnmounted, ref } from 'vue'
import { ApiError, api, setAdminToken } from '../api/client'
import type { Activity, ListResult } from '../api/types'
import {
  NAlert,
  NButton,
  NCard,
  NConfigProvider,
  NFormItem,
  NInput,
  NSelect,
  NSpace,
  NTabs,
  NTabPane,
  zhCN,
  dateZhCN,
} from 'naive-ui'
import ActivityPanel from '../admin/ActivityPanel.vue'
import StylesPanel from '../admin/StylesPanel.vue'
import ConfigPanel from '../admin/ConfigPanel.vue'
import KeywordsPanel from '../admin/KeywordsPanel.vue'
import RecordsPanel from '../admin/RecordsPanel.vue'
import ArtworksPanel from '../admin/ArtworksPanel.vue'
import PoolPanel from '../admin/PoolPanel.vue'
import OperationsPanel from '../admin/OperationsPanel.vue'
import LogsPanel from '../admin/LogsPanel.vue'
import MediaStatusPanel from '../admin/MediaStatusPanel.vue'
import CaptchaPanel from '../admin/CaptchaPanel.vue'
import { useFeedback } from '../admin/useFeedback'
const authenticated = ref(false)
const checking = ref(true)
const password = ref('')
const activities = ref<Activity[]>([])
const selectedId = ref<string | null>(null)
const activity = computed(
  () => activities.value.find((item) => item.id === selectedId.value) ?? null,
)
const { busy, feedback, failed, run } = useFeedback()
function sessionExpired() {
  authenticated.value = false
  setAdminToken('')
  feedback.value = '管理会话已过期，请重新登录。'
  failed.value = true
}
window.addEventListener('salon:admin-expired', sessionExpired)
onUnmounted(() =>
  window.removeEventListener('salon:admin-expired', sessionExpired),
)
const theme = {
  common: {
    primaryColor: '#84642f',
    primaryColorHover: '#a1824f',
    primaryColorPressed: '#624b26',
    borderRadius: '3px',
    fontFamily:
      '"Segoe UI", "Microsoft YaHei", "PingFang SC", system-ui, sans-serif',
  },
}
async function loadActivities(preferredId?: string) {
  activities.value = (
    await api<ListResult<Activity>>('/admin/activities', { admin: true })
  ).items
  if (preferredId && activities.value.some((item) => item.id === preferredId))
    selectedId.value = preferredId
  if (
    !selectedId.value ||
    !activities.value.some((item) => item.id === selectedId.value)
  )
    selectedId.value =
      activities.value.find((item) => item.status === 'OPEN')?.id ??
      activities.value[0]?.id ??
      null
}
async function reloadActivities(preferredId?: string) {
  await run(() => loadActivities(preferredId))
}
async function login() {
  await run(async () => {
    const result = await api<{ csrfToken: string }>('/admin/login', {
      method: 'POST',
      body: { password: password.value },
      admin: true,
    })
    setAdminToken(result.csrfToken)
    password.value = ''
    authenticated.value = true
    await loadActivities()
  })
}
async function logout() {
  await run(async () => {
    await api('/admin/logout', { method: 'POST', admin: true })
    setAdminToken('')
    authenticated.value = false
  })
}
async function checkSession() {
  try {
    const result = await api<{ authenticated: boolean; csrfToken: string }>(
      '/admin/session',
      { admin: true },
    )
    if (result.authenticated) {
      setAdminToken(result.csrfToken)
      authenticated.value = true
      await loadActivities()
    }
  } catch (error) {
    if (!(error instanceof ApiError && error.status === 401))
      await run(() => Promise.reject(error))
  } finally {
    checking.value = false
  }
}
void checkSession()
</script>

<template>
  <NConfigProvider
    class="admin-provider"
    :locale="zhCN"
    :date-locale="dateZhCN"
    :theme-overrides="theme"
    ><main class="admin-page">
      <header class="admin-header">
        <div>
          <RouterLink to="/" class="eyebrow">MUSE & ALGORITHM</RouterLink>
          <h1>沙龙管理</h1>
        </div>
        <NSpace v-if="authenticated"
          ><NButton @click="run(loadActivities)">刷新活动</NButton
          ><NButton :loading="busy" @click="logout">退出登录</NButton></NSpace
        >
      </header>
      <NCard v-if="checking" title="正在确认管理身份…" /><NCard
        v-else-if="!authenticated"
        title="管理员登录"
        class="login-card"
        ><form @submit.prevent="login">
          <NFormItem label="管理密码"
            ><NInput
              v-model:value="password"
              type="password"
              show-password-on="click"
              autocomplete="current-password"
              placeholder="输入管理员密码" /></NFormItem
          ><NButton type="primary" attr-type="submit" :loading="busy"
            >登录管理后台</NButton
          >
        </form></NCard
      ><template v-else
        ><div class="admin-activity-select">
          <label for="admin-activity">管理活动</label
          ><NSelect
            id="admin-activity"
            v-model:value="selectedId"
            :options="
              activities.map((item) => ({
                label: `${item.name} · ${item.status}`,
                value: item.id,
              }))
            "
            placeholder="请先建立活动"
          />
        </div>
        <NTabs type="line" animated
          ><NTabPane name="activity" tab="活动" display-directive="if"
            ><ActivityPanel
              :activity="activity"
              @changed="reloadActivities" /></NTabPane
          ><NTabPane name="styles" tab="画风" display-directive="if"
            ><StylesPanel :activity="activity" /></NTabPane
          ><NTabPane name="generation" tab="绘图服务" display-directive="if"
            ><ConfigPanel kind="generation" /></NTabPane
          ><NTabPane name="moderation" tab="审核设置" display-directive="if"
            ><ConfigPanel kind="moderation" /></NTabPane
          ><NTabPane name="keywords" tab="关键词" display-directive="if"
            ><KeywordsPanel /></NTabPane
          ><NTabPane name="captcha" tab="人机认证" display-directive="if"
            ><CaptchaPanel :activities="activities" /></NTabPane
          ><NTabPane name="records" tab="审核记录" display-directive="if"
            ><RecordsPanel :activity="activity" /></NTabPane
          ><NTabPane name="artworks" tab="作品巡视" display-directive="if"
            ><ArtworksPanel :activity="activity" /></NTabPane
          ><NTabPane name="pool" tab="素材池" display-directive="if"
            ><PoolPanel /></NTabPane
          ><NTabPane name="media" tab="存储与节点" display-directive="if"
            ><MediaStatusPanel /></NTabPane
          ><NTabPane name="operations" tab="应急与归档" display-directive="if"
            ><OperationsPanel
              :activity="activity"
              @changed="reloadActivities" /></NTabPane
          ><NTabPane name="logs" tab="实时日志" display-directive="if"
            ><LogsPanel /></NTabPane></NTabs></template
      ><NAlert
        v-if="feedback"
        :type="failed ? 'error' : 'success'"
        class="admin-feedback"
        >{{ feedback }}</NAlert
      >
    </main></NConfigProvider
  >
</template>
