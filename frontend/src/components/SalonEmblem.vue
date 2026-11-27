<template>
  <!-- 花瓣与几何刻度组成沙龙徽记，作为纯装饰保持静态。 -->
  <svg
    class="salon-emblem"
    viewBox="0 0 100 100"
    fill="none"
    aria-hidden="true"
    focusable="false"
  >
    <g stroke="currentColor" stroke-linecap="round" stroke-linejoin="round">
      <circle cx="50" cy="50" r="37" stroke-opacity="0.4" stroke-width="0.8" />
      <path d="M50 4V13M50 87V96M4 50H13M87 50H96" stroke-opacity="0.6" />
      <path d="M20 20L25 25M75 75L80 80M20 80L25 75M75 25L80 20" stroke-opacity="0.45" />
      <path d="M50 20C60 32 60 42 50 50C40 42 40 32 50 20Z" />
      <path d="M80 50C68 60 58 60 50 50C58 40 68 40 80 50Z" />
      <path d="M50 80C40 68 40 58 50 50C60 58 60 68 50 80Z" />
      <path d="M20 50C32 40 42 40 50 50C42 60 32 60 20 50Z" />
      <path d="M50 32V68M32 50H68" stroke-opacity="0.45" stroke-width="0.7" />
      <circle cx="50" cy="50" r="5" fill="currentColor" fill-opacity="0.15" />
    </g>
    <g fill="currentColor">
      <circle cx="23.8" cy="23.8" r="1.5" />
      <circle cx="76.2" cy="23.8" r="1.5" />
      <circle cx="23.8" cy="76.2" r="1.5" />
      <circle cx="76.2" cy="76.2" r="1.5" />
    </g>
  </svg>
</template>

<style scoped>
.salon-emblem {
  pointer-events: none;
}
</style>
