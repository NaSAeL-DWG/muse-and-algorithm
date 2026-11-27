<script setup lang="ts">
import { NTabs, NTabPane } from 'naive-ui'
import type { Activity } from '../api/types'
import CaptchaSettings from './CaptchaSettings.vue'
import CaptchaData from './CaptchaData.vue'
defineProps<{ activities: Activity[] }>()
</script>
<template>
  <NTabs type="card">
    <NTabPane name="settings" tab="认证设置" display-directive="if"><CaptchaSettings /></NTabPane>
    <NTabPane name="stats" tab="数据概况" display-directive="if"><CaptchaData kind="stats" :activities="activities" /></NTabPane>
    <NTabPane name="history" tab="认证历史" display-directive="if"><CaptchaData kind="history" :activities="activities" /></NTabPane>
  </NTabs>
</template>
