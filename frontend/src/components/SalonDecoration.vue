<script setup lang="ts">
withDefaults(defineProps<{ variant?: 'paper' | 'gallery' }>(), {
  variant: 'paper',
})
</script>

<template>
  <!-- 装饰独立于内容层，读屏和指针操作直接经过这一层。 -->
  <div
    class="salon-decoration"
    :class="{ 'salon-decoration-gallery': variant === 'gallery' }"
    aria-hidden="true"
  >
    <span class="paper-shape paper-arch"></span>
    <span class="paper-shape paper-circle"></span>
    <span class="paper-shape paper-outline"></span>
    <svg class="salon-geometry" viewBox="0 0 300 360" fill="none" focusable="false">
      <g stroke="currentColor" stroke-width="0.8">
        <path d="M45 340V139A105 105 0 0 1 255 139V340M61 340V139A89 89 0 0 1 239 139V340M150 4V355M15 139H285M15 244H285" />
        <circle cx="150" cy="139" r="75" />
        <path d="M75 139L150 64L225 139L150 214Z" />
        <path d="M40 340H260M108 327H192" />
      </g>
      <g fill="currentColor">
        <circle cx="150" cy="34" r="3" />
        <circle cx="45" cy="139" r="3" />
        <circle cx="255" cy="139" r="3" />
        <circle cx="150" cy="244" r="3" />
      </g>
    </svg>
    <svg class="botanical botanical-branch" viewBox="0 0 200 350" fill="none" focusable="false">
      <g stroke="currentColor" stroke-width="1.3" stroke-linecap="round" stroke-linejoin="round">
        <path d="M62 338C87 263 106 173 133 39M87 251C61 227 41 201 28 169M104 179C138 157 162 132 174 104M119 109C95 91 82 69 80 44" />
        <path d="M93 227C107 202 125 197 141 198C135 217 114 231 93 227ZM101 194C80 188 66 170 65 151C87 157 101 173 101 194ZM111 151C125 128 141 122 156 122C149 142 131 153 111 151ZM122 97C137 82 151 77 166 78C155 94 139 101 122 97ZM130 58C116 47 114 30 119 15C131 26 136 42 130 58ZM55 212C35 208 20 196 15 179C35 182 50 194 55 212Z" />
        <path d="M35 183L21 145M79 45L72 23M175 104L181 78" />
        <ellipse cx="20" cy="139" rx="4" ry="7" transform="rotate(-18 20 139)" />
        <ellipse cx="71" cy="18" rx="4" ry="7" transform="rotate(-15 71 18)" />
        <ellipse cx="183" cy="72" rx="4" ry="7" transform="rotate(20 183 72)" />
      </g>
    </svg>
    <svg class="botanical botanical-flowers" viewBox="0 0 180 240" fill="none" focusable="false">
      <g stroke="currentColor" stroke-width="1.4" stroke-linecap="round">
        <path d="M69 230C73 174 86 111 111 53M76 189C52 166 37 139 35 111M83 148C114 130 132 104 141 84" />
        <path d="M75 193C87 176 100 170 113 171C109 185 94 196 75 193ZM89 132C72 121 65 108 65 94C81 101 89 114 89 132" />
      </g>
      <g fill="currentColor" fill-opacity="0.38">
        <ellipse cx="111" cy="40" rx="5" ry="12" />
        <ellipse cx="111" cy="40" rx="5" ry="12" transform="rotate(60 111 53)" />
        <ellipse cx="111" cy="40" rx="5" ry="12" transform="rotate(120 111 53)" />
        <ellipse cx="111" cy="40" rx="5" ry="12" transform="rotate(180 111 53)" />
        <ellipse cx="111" cy="40" rx="5" ry="12" transform="rotate(240 111 53)" />
        <ellipse cx="111" cy="40" rx="5" ry="12" transform="rotate(300 111 53)" />
        <circle cx="35" cy="103" r="7" /><circle cx="141" cy="77" r="6" />
      </g>
      <circle cx="111" cy="53" r="4" fill="currentColor" />
    </svg>
  </div>
</template>

<style scoped>
.salon-decoration {
  position: absolute;
  inset: 0;
  z-index: -1;
  overflow: hidden;
  pointer-events: none;
}
.paper-shape,
.botanical,
.salon-geometry {
  position: absolute;
}
.salon-geometry {
  width: 230px;
  top: 18px;
  right: -58px;
  color: #ab8b55;
  opacity: 0.22;
  transform: rotate(12deg);
}
.paper-arch {
  width: 260px;
  height: 330px;
  top: 108px;
  right: -115px;
  border-radius: 150px 150px 6px 6px;
  background: #ead9cd;
  opacity: 0.58;
  transform: rotate(17deg);
}
.paper-circle {
  width: 260px;
  height: 260px;
  top: 830px;
  left: -160px;
  border-radius: 50%;
  background: #dce2d4;
  opacity: 0.6;
}
.paper-outline {
  width: 320px;
  height: 410px;
  bottom: 190px;
  left: -210px;
  border: 1px solid #bda478;
  border-radius: 170px 170px 0 0;
  opacity: 0.28;
  transform: rotate(-12deg);
}
.botanical-branch {
  width: 185px;
  top: 110px;
  left: -28px;
  color: #8f9376;
  opacity: 0.6;
  transform: rotate(-13deg);
}
.botanical-flowers {
  width: 150px;
  top: 620px;
  right: -16px;
  color: #ac8069;
  opacity: 0.65;
  transform: rotate(12deg);
}
/* 展厅装饰沿墙边展开，中心区域留给作品和揭幕。 */
.salon-decoration-gallery .paper-arch {
  width: 520px;
  height: 760px;
  top: 160px;
  right: -330px;
  border: 1px solid #c5a059;
  border-radius: 280px 280px 0 0;
  background: transparent;
  opacity: 0.16;
  transform: rotate(10deg);
}
.salon-decoration-gallery .paper-circle {
  width: 560px;
  height: 560px;
  top: 140px;
  left: -440px;
  border: 1px solid #c5a059;
  background: transparent;
  opacity: 0.14;
}
.salon-decoration-gallery .paper-outline {
  width: 410px;
  height: 620px;
  bottom: 160px;
  left: -280px;
  border-color: #c5a059;
  border-radius: 220px 220px 0 0;
  opacity: 0.14;
}
.salon-decoration-gallery .salon-geometry {
  width: 360px;
  top: 190px;
  right: -140px;
  color: #c5a059;
  opacity: 0.16;
  transform: rotate(7deg);
}
.salon-decoration-gallery .botanical-branch {
  width: 240px;
  top: 310px;
  left: -75px;
  color: #abb497;
  opacity: 0.19;
}
.salon-decoration-gallery .botanical-flowers {
  width: 200px;
  top: auto;
  bottom: 90px;
  right: -48px;
  color: #c5a059;
  opacity: 0.21;
  transform: rotate(-10deg);
}
@media (max-width: 850px) {
  .botanical-branch { width: 125px; left: -38px; top: 130px; }
  .botanical-flowers { width: 110px; right: -38px; }
  .paper-arch { width: 170px; height: 240px; right: -105px; }
  .salon-geometry { width: 160px; right: -70px; top: 55px; }
  .salon-decoration-gallery .salon-geometry { width: 280px; right: -140px; }
  .salon-decoration-gallery .botanical-branch { width: 180px; left: -80px; }
}
@media (max-width: 520px) {
  .botanical-branch { width: 95px; left: -28px; top: 150px; opacity: 0.4; }
  .botanical-flowers { top: 460px; width: 95px; opacity: 0.4; }
  .paper-arch { top: 158px; width: 135px; height: 180px; right: -98px; }
  .paper-circle { width: 180px; height: 180px; left: -135px; }
  .paper-outline { width: 220px; height: 290px; left: -180px; }
  .salon-geometry { width: 125px; top: 52px; right: -58px; opacity: 0.18; }
  .salon-decoration-gallery .botanical-branch { width: 140px; left: -65px; opacity: 0.14; }
  .salon-decoration-gallery .botanical-flowers { width: 150px; right: -70px; }
}
</style>
