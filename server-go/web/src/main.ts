import { createApp } from 'vue'
import App from './App.vue'
import { router } from './router'
import { initNative } from './native'
import { applyTheme, savedTheme } from './theme'
import './style.css'

applyTheme(savedTheme(), false)
initNative()
createApp(App).use(router).mount('#app')
