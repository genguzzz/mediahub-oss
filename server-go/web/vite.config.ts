import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

// The Go server serves index.html at / and every other file under /web/ (internal/web/web.go), so the
// build puts its assets in dist/web/... and links them absolutely. The iOS app (Capacitor) serves dist/
// as its root, where the same paths resolve. `npm run dev` proxies the API to MEDIAHUB_API.
const api = process.env.MEDIAHUB_API || 'http://localhost:8793'

export default defineConfig({
  plugins: [vue()],
  base: '/',
  worker: { format: 'es' }, // JASSUB's subtitle worker is a module worker
  server: { proxy: { '/v1': { target: api, changeOrigin: true }, '/emby': { target: api, changeOrigin: true } } },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    assetsDir: 'web/assets',
    chunkSizeWarningLimit: 800,
  },
})
