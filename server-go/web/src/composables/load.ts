import { onMounted, onUnmounted, ref, shallowRef, type Ref } from 'vue'
import { errText } from '../api'

/**
 * Loads data with loading / error state. A failed reload keeps the previous data and sets `stale`
 * ("刷新失败，当前显示上次数据"). `every` (ms) refreshes while mounted and the tab is visible.
 */
export function useLoad<T>(fn: () => Promise<T>, opts: { every?: number; immediate?: boolean } = {}) {
  const data: Ref<T | null> = shallowRef<T | null>(null)
  const error = ref('')
  const stale = ref('')
  const loading = ref(false)
  let seq = 0
  let timer: number | undefined
  let alive = true
  async function reload() {
    const my = ++seq
    loading.value = true
    try {
      const v = await fn()
      if (my !== seq || !alive) return
      data.value = v
      error.value = ''
      stale.value = ''
    } catch (e) {
      if (my !== seq || !alive) return
      if (data.value == null) error.value = errText(e)
      else stale.value = errText(e)
    } finally {
      if (my === seq) loading.value = false
    }
  }
  const tick = () => {
    if (!alive) return
    if (!document.hidden) reload()
    timer = window.setTimeout(tick, opts.every)
  }
  onMounted(() => {
    if (opts.immediate === false) return
    if (opts.every) tick()
    else reload()
  })
  onUnmounted(() => { alive = false; clearTimeout(timer) })
  return { data, error, stale, loading, reload }
}
