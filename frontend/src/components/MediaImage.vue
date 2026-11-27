<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'

const props = defineProps<{ src?: string; alt: string }>()
const revision = ref(0)
let timer: ReturnType<typeof setTimeout> | undefined
let attempts = 0
const source = computed(() => {
  if (!props.src || !revision.value) return props.src
  const url = new URL(props.src, location.href)
  // 同域入口会重新检查可见性并签发短链，COS 签名本身保持完整。
  if (url.origin !== location.origin) return props.src
  url.searchParams.set('mediaRefresh', String(revision.value))
  return url.href
})

function clearTimer() {
  if (timer !== undefined) clearTimeout(timer)
  timer = undefined
}

function retry() {
  if (!props.src || attempts >= 2 || !/^https?:/.test(new URL(props.src, location.href).protocol)) return
  if (new URL(props.src, location.href).origin !== location.origin) return
  clearTimer()
  attempts += 1
  timer = setTimeout(() => { revision.value = Date.now() }, attempts * 1500)
}

watch(() => props.src, () => {
  clearTimer()
  attempts = 0
  revision.value = 0
})
onBeforeUnmount(clearTimer)
</script>

<template>
  <img :src="source" :alt="alt" referrerpolicy="no-referrer" @error="retry" />
</template>
