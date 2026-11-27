import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import tailwindcss from '@tailwindcss/vite'
import { env } from 'node:process'

// 仅供开发服务器代理使用，不以 VITE_ 前缀向浏览器暴露。
const apiTarget = env.GALLERY_DEV_API_TARGET || 'http://127.0.0.1:8080'

export default defineConfig({
  plugins: [vue(), tailwindcss()],
  server: {
    proxy: {
      '/api': { target: apiTarget },
      '/ws': { target: apiTarget, ws: true },
    },
  },
})
