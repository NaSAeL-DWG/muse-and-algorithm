<template>
  <!-- 植物线稿与几何轨道共用一个标本画框，呼应自然灵感和算法。 -->
  <svg class="salon-specimen" viewBox="0 0 280 330" fill="none" aria-hidden="true" focusable="false">
    <path d="M32 304V136a108 108 0 0 1 216 0v168" stroke="currentColor" stroke-opacity=".35" />
    <path d="M41 304V136a99 99 0 0 1 198 0v168M21 304h238" stroke="currentColor" stroke-opacity=".2" />
    <circle cx="140" cy="143" r="77" fill="currentColor" fill-opacity=".035" stroke="currentColor" stroke-opacity=".4" />
    <ellipse cx="140" cy="143" rx="105" ry="33" transform="rotate(-31 140 143)" stroke="currentColor" stroke-opacity=".45" />
    <path d="M140 45v199M40 143h200M85 88l110 110M85 198 195 88" stroke="currentColor" stroke-opacity=".18" stroke-dasharray="2 5" />
    <g stroke="currentColor" stroke-width="1.25" stroke-linecap="round" stroke-linejoin="round">
      <path d="M130 279c-5-42 2-75 11-112 5-19 11-47 9-71M137 190c-19-12-35-28-43-47M141 167c20-9 37-24 46-42M132 223c-18-6-33-18-44-34" />
      <path d="M135 202c-22-1-39-12-47-29 23 1 39 12 47 29Z" fill="currentColor" fill-opacity=".08" />
      <path d="M137 184c3-22 15-37 34-43-2 21-15 37-34 43ZM145 150c-17-8-27-23-26-41 17 8 27 24 26 41ZM154 130c6-18 20-29 38-29-7 18-21 29-38 29Z" fill="currentColor" fill-opacity=".06" />
      <path d="M131 241c10-17 24-25 43-22-10 17-24 25-43 22Z" fill="currentColor" fill-opacity=".08" />
      <path d="M150 99c-10-7-13-17-8-27 9 4 13 14 8 27Zm0 0c4-12 12-18 23-16-2 10-11 16-23 16Zm0 0c-12 2-21-3-24-13 11-3 20 2 24 13Z" />
      <path d="M120 280h29M115 286h39" stroke-opacity=".5" />
    </g>
    <g fill="currentColor">
      <circle cx="50" cy="196" r="3" />
      <circle cx="231" cy="89" r="2.5" />
      <circle cx="140" cy="66" r="2" />
      <circle cx="217" cy="143" r="2" />
      <path d="m69 63 2-7 2 7 7 2-7 2-2 7-2-7-7-2Zm149 174 1.5-5 1.5 5 5 1.5-5 1.5-1.5 5-1.5-5-5-1.5Z" />
    </g>
    <path d="M26 38h18M35 29v18M237 276h18M246 267v18" stroke="currentColor" stroke-opacity=".35" />
  </svg>
</template>

<style scoped>
.salon-specimen {
  display: block;
  pointer-events: none;
}
</style>
