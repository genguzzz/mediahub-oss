import { onActivated, onDeactivated, onMounted, onUnmounted, ref, shallowRef, watch, type Ref } from 'vue'
import { api, errText, type ApiOpts } from '../api'

/** A page kept alive (App.vue, nav.ts KEEP) that comes back after this long asks for its data again, in place. */
const STALE_MS = 60_000

// The last answer of every keyed load (by URL), for this page's life: what was shown once shows again at once
// and is refreshed quietly. Cleared on sign-out (dropLoaded).
const answers = new Map<string, unknown>()
const MAX = 200
function remember(key: string, v: unknown) {
  answers.delete(key)
  answers.set(key, v)
  if (answers.size > MAX) answers.delete(answers.keys().next().value!)
}
export const dropLoaded = () => answers.clear()

/**
 * Loads data with loading / error state. A failed reload keeps the previous data and sets `stale`
 * ("刷新失败，当前显示上次数据"). `every` (ms) refreshes while mounted and the tab is visible.
 *
 * With `key` (the request URL; useGet sets it) data is stale-while-revalidate: a key loaded before shows its
 * last answer at once and reloads quietly, so a skeleton appears only on a true first load. A change of key
 * (a tab, a filter, another id) switches to that key's answer, or to null, and reloads.
 * In a kept-alive page the timer stops while the page is hidden; coming back reloads in place when the data
 * is older than a minute.
 */
export function useLoad<T>(fn: () => Promise<T>, opts: { every?: number | (() => number); immediate?: boolean; key?: () => string } = {}) {
  const key = opts.key
  const data: Ref<T | null> = shallowRef<T | null>(key ? (answers.get(key()) as T) ?? null : null)
  const error = ref('')
  const stale = ref('')
  const loading = ref(false)
  let seq = 0
  let timer: number | undefined
  let alive = true
  let at = 0 // when the last load finished
  async function reload() {
    const my = ++seq
    const k = key?.()
    loading.value = true
    try {
      const v = await fn()
      if (k !== undefined) remember(k, v)
      if (my !== seq || !alive) return
      data.value = v
      error.value = ''
      stale.value = ''
    } catch (e) {
      if (my !== seq || !alive) return
      if (data.value == null) error.value = errText(e)
      else stale.value = errText(e)
    } finally {
      if (my === seq) { loading.value = false; at = Date.now() }
    }
  }
  const tick = () => {
    if (!alive) return
    if (!document.hidden) reload()
    timer = window.setTimeout(tick, typeof opts.every === 'function' ? opts.every() : opts.every)
  }
  let started = false
  onMounted(() => {
    if (opts.immediate === false) return
    started = true
    if (opts.every) tick()
    else reload()
  })
  if (key) {
    watch(key, k => {
      data.value = (answers.get(k) as T) ?? null
      error.value = ''
      stale.value = ''
      if (started || opts.immediate !== false) reload()
    })
  }
  // onActivated also runs right after the first mount; only a return counts.
  let shown = false
  onActivated(() => {
    if (!shown) { shown = true; return }
    if (!started) return
    if (opts.every) tick()
    else if (at && Date.now() - at > STALE_MS) reload()
  })
  onDeactivated(() => { clearTimeout(timer) })
  onUnmounted(() => { alive = false; clearTimeout(timer) })
  return { data, error, stale, loading, reload }
}

/** useLoad of a GET: `api(url())`, cached by URL (see useLoad `key`). An empty URL loads nothing (null). */
export function useGet<T>(url: () => string, apiOpts: ApiOpts = {}, opts: { every?: number | (() => number); immediate?: boolean } = {}) {
  return useLoad<T>(() => (url() ? api<T>(url(), apiOpts) : Promise.resolve(null as T)), { ...opts, key: url })
}
