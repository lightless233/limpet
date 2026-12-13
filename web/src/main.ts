import '@fontsource-variable/noto-sans-sc'
import { createApp } from 'vue'
import './style.css'
import App from './App.vue'
import { initTheme } from './theme'
import { initWakeLock } from './wake-lock'

initTheme()
initWakeLock()
createApp(App).mount('#app')
