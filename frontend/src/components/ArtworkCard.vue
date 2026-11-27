<script setup lang="ts">
import type { Artwork } from '../api/types'
import MediaImage from './MediaImage.vue'
defineProps<{ artwork: Artwork }>()
defineEmits<{ select: [artwork: Artwork] }>()
</script>

<template>
  <button class="artwork-card" type="button" @click="$emit('select', artwork)">
    <MediaImage
      :src="artwork.thumbnailUrl || artwork.imageUrl"
      :alt="artwork.title"
      loading="lazy"
      decoding="async"
    />
    <span class="artwork-caption"
      ><strong>{{ artwork.title }}</strong
      ><span>{{ artwork.nickname }}</span
      ><span class="artwork-number">馆藏 {{ artwork.id }}</span></span
    >
    <span v-if="artwork.source === 'FALLBACK'" class="source-tag"
      >灵感盲盒</span
    >
  </button>
</template>
