<script setup lang="ts">
import { useRoute } from 'vue-router'
import { useScreen } from '../realtime/useScreen'
import SalonDecoration from '../components/SalonDecoration.vue'
import SalonEmblem from '../components/SalonEmblem.vue'
import SalonSpecimen from '../components/SalonSpecimen.vue'
import LegalLinks from '../components/LegalLinks.vue'
import MediaImage from '../components/MediaImage.vue'
const route = useRoute()
const {
  activity,
  gallery,
  connected,
  offlineFallback,
  fallback,
  message,
  motion,
  sound,
  toggleMotion,
  toggleSound,
  synchronize,
  offlineSeconds,
  setOfflineTimeout,
} = useScreen(
  typeof route.query.activityId === 'string'
    ? route.query.activityId
    : undefined,
)
</script>

<template>
  <main class="screen-gallery" :class="{ 'motion-off': !motion }">
    <SalonDecoration variant="gallery" />
    <header class="screen-header">
      <div class="screen-brand">
        <SalonEmblem />
        <div>
          <p class="eyebrow">MUSE & ALGORITHM</p>
          <h1>{{ activity?.name || '缪斯与算法' }}</h1>
          <p class="screen-subtitle">校园数字艺术沙龙 · 共创现场</p>
        </div>
      </div>
      <div class="screen-controls">
        <span :class="['connection-state', { online: connected }]">{{
          message
        }}</span
        ><button type="button" @click="toggleMotion">
          动效{{ motion ? '开启' : '关闭' }}</button
        ><button type="button" @click="toggleSound">
          {{ sound ? '声音开启' : '静音' }}</button
        ><button type="button" @click="synchronize(true)">同步馆藏</button>
        <label class="offline-setting"
          >离线保护
          <input
            v-model.number="offlineSeconds"
            type="number"
            min="5"
            max="300"
            aria-label="持续失联后切换固定内容的秒数"
            @change="setOfflineTimeout"
          />
          秒</label
        >
      </div>
    </header>
    <div class="screen-exhibition-heading" aria-hidden="true">
      <span>THE LIVING COLLECTION</span>
      <span class="exhibition-heading-rule"></span>
      <span>IMAGINATION, FRAMED.</span>
    </div>
    <div class="screen-exhibition">
      <div class="screen-wall-viewport">
        <div
          v-show="offlineFallback"
          class="screen-wall"
          :class="{ 'is-empty': !fallback.length }"
        >
          <figure v-for="item in fallback.slice(0, 24)" :key="item.id">
            <MediaImage :src="item.imageUrl" alt="预先检查的固定展览作品" />
          </figure>
          <p v-if="!fallback.length" class="screen-empty">让想象在此停留片刻</p>
        </div>
        <div
          v-show="!offlineFallback"
          class="screen-wall"
          :class="{ 'is-empty': !gallery.items.length }"
        >
          <figure
            v-for="item in gallery.items"
            :key="`${item.id}-${item.stateVersion}`"
          >
            <MediaImage
              :src="item.thumbnailUrl || item.imageUrl"
              :alt="item.title"
              decoding="async"
            />
            <figcaption>
              {{ item.title }} <span>{{ item.nickname }}</span>
            </figcaption>
          </figure>
          <div
            v-if="!gallery.items.length && !gallery.current"
            class="screen-empty"
          >
            <div class="screen-empty-specimen" aria-hidden="true">
              <SalonSpecimen />
            </div>
            <p class="eyebrow">A BLANK CANVAS, A WORLD OF POSSIBILITY</p>
            <h2>每一束灵感，都有一方画框</h2>
            <p>走进沙龙，让想象成为此刻的馆藏。</p>
          </div>
        </div>
      </div>
      <Transition name="reveal">
        <section
          v-if="gallery.current && !offlineFallback"
          :key="gallery.current.id"
          class="reveal-stage"
        >
          <p class="eyebrow reveal-overline" aria-hidden="true">
            <span></span>A NEW WORK JOINS THE SALON<span></span>
          </p>
          <div class="reveal-artwork">
            <MediaImage :src="gallery.current.imageUrl" :alt="gallery.current.title" />
          </div>
          <h2>{{ gallery.current.title }}</h2>
          <p class="reveal-artist">
            {{ gallery.current.nickname }}
            <span v-if="gallery.current.source === 'FALLBACK'">· 灵感盲盒</span>
          </p>
        </section>
      </Transition>
    </div>
    <footer class="screen-footer">
      <span>文字是起点，想象没有边界。</span
      ><span>{{
        gallery.queue.length
          ? `还有 ${gallery.queue.length} 束灵感等待揭幕`
          : '缪斯与算法 · 数字艺术沙龙'
      }}</span>
      <LegalLinks />
    </footer>
  </main>
</template>
