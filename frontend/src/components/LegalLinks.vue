<template>
  <nav class="legal-links" aria-label="服务协议">
    <RouterLink to="/privacy" target="_blank" rel="noopener" title="隐私协议（新标签页打开）">隐私协议</RouterLink>
    <span aria-hidden="true">/</span>
    <RouterLink to="/terms" target="_blank" rel="noopener" title="使用条款（新标签页打开）">使用条款</RouterLink>
  </nav>
</template>

<style scoped>
.legal-links { display: flex; flex-wrap: wrap; align-items: center; gap: 12px; font-family: var(--font-admin); font-size: 12px; line-height: 1.8; }
.legal-links a { color: inherit; text-decoration: underline; text-decoration-color: transparent; text-underline-offset: 4px; }
.legal-links a:hover { text-decoration-color: currentColor; }
.legal-links a:focus-visible { outline: 2px solid var(--antique-gold); outline-offset: 4px; }
.legal-links span { opacity: 0.45; }
</style>
