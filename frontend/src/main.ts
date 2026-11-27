import { createApp } from 'vue'
import App from './App.vue'
import { router } from './router'
import '@fontsource/bodoni-moda/400.css'
import '@fontsource/noto-serif-sc/400.css'
import './style.css'

createApp(App).use(router).mount('#app')
