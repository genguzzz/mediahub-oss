<script lang="ts">
// answers for the page's life (keyed by the request), shared by every mount of the view
const memo = new Map<string, unknown>()
</script>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { ChevronLeft, ChevronDown, ChevronRight, Check, Search, LoaderCircle } from 'lucide-vue-next'
import { api, errText } from '../../api'

/**
 * 在线字幕: the 音频和字幕 panel's second view. Searches /v1/subs/search for the item (迅雷, 射手网, sub_share; the
 * server adds the item's names, season / episode and runtime), lists the results best first with their match,
 * opens a 射手网 pack into its files (/v1/subs/files) and hands the chosen file to the player (`pick`).
 * Answers are kept for the page's life, so closing and reopening the panel doesn't search again.
 */
export interface OnlinePick { source: string; name: string; format: string }
interface Result { source: string; provider: 'xunlei' | 'assrt' | 'sub_share'; name: string; lang: string; format: string; pack?: boolean; release?: string; durationSec?: number; match?: 'episode' | 'duration' }
interface Answer { query: string; names?: string[]; runtimeSec?: number; season: number | null; episode: number | null; results: Result[]; errors: Record<string, string> }
interface PackFile { source: string; name: string; size: string }

const props = defineProps<{
  itemId: string
  item: { name?: string; series?: string; type?: string; season?: number | null; episode?: number | null; runtime?: number | null }
  current: string
  loading: string
}>()
const emit = defineEmits<{ pick: [OnlinePick]; back: [] }>()

const PROVIDERS: Record<string, string> = { xunlei: '迅雷', assrt: '射手网', sub_share: 'sub_share' }

const isEp = computed(() => props.item.type === 'Episode')
const ownTitle = computed(() => (isEp.value ? props.item.series : props.item.name) || '')
const title = ref(ownTitle.value)
const season = ref<string>(props.item.season != null ? String(props.item.season) : '')
const episode = ref<string>(props.item.episode != null ? String(props.item.episode) : '')
const busy = ref(false)
const err = ref('')
const answer = ref<Answer | null>(null)
const packs = reactive<Record<string, { open: boolean; loading: boolean; files: PackFile[]; err: string }>>({})
let ctl: AbortController | null = null

const runtimeMin = computed(() => {
  const s = answer.value?.runtimeSec || (props.item.runtime ? props.item.runtime / 1e7 : 0)
  return s ? Math.round(s / 60) : 0
})
const original = computed(() => (answer.value?.names || []).filter(n => n !== title.value.trim() && n !== ownTitle.value).slice(0, 2).join(' / '))
const failed = computed(() => Object.entries(answer.value?.errors || {}).map(([k, v]) => (v.startsWith(PROVIDERS[k] || k) ? v : `${PROVIDERS[k] || k}：${v}`)))

function queryPath() {
  const q = new URLSearchParams({ embyId: props.itemId })
  const t = title.value.trim()
  if (t && t !== ownTitle.value) q.set('q', t) // the item's own names are added by the server
  if (/^\d+$/.test(season.value.trim())) q.set('season', season.value.trim())
  if (/^\d+$/.test(episode.value.trim())) q.set('episode', episode.value.trim())
  return `/v1/subs/search?${q}`
}

async function search() {
  const path = queryPath()
  const hit = memo.get(path) as Answer | undefined
  if (hit) { answer.value = hit; err.value = ''; return }
  ctl?.abort()
  const c = (ctl = new AbortController())
  busy.value = true
  err.value = ''
  try {
    const a = await api<Answer>(path, { timeoutMs: 90000, signal: c.signal })
    if (c.signal.aborted) return
    answer.value = a
    if (!Object.keys(a.errors || {}).length) memo.set(path, a) // a source that failed is asked again next time
  } catch (e) {
    if (c.signal.aborted) return
    console.warn('online subtitle search failed', errText(e))
    err.value = errText(e)
  } finally {
    if (ctl === c) busy.value = false
  }
}

async function togglePack(r: Result) {
  if (!packs[r.source]) packs[r.source] = { open: false, loading: false, files: [], err: '' }
  const p = packs[r.source] // the reactive copy
  p.open = !p.open
  if (!p.open || p.loading || p.files.length) return
  p.loading = true
  p.err = ''
  try {
    p.files = (await api<{ files: PackFile[] }>(`/v1/subs/files?source=${encodeURIComponent(r.source)}`, { timeoutMs: 30000 })).files || []
  } catch (e) {
    console.warn('subtitle pack files failed', errText(e))
    p.err = errText(e)
  } finally { p.loading = false }
}

const extOf = (name: string) => (/\.(\w+)$/.exec(name)?.[1] || '').toLowerCase()
const meta = (r: Result) => [PROVIDERS[r.provider] || r.provider, r.lang, r.format?.toUpperCase()].filter(Boolean).join(' · ')

onMounted(search)
onBeforeUnmount(() => ctl?.abort())
</script>

<template>
  <section class="pc os">
    <div class="hd">
      <button class="bk" aria-label="返回字幕列表" @click="emit('back')"><ChevronLeft :size="20" /></button>
      <h4>在线字幕</h4>
    </div>
    <form class="q" @submit.prevent="search">
      <input v-model="title" class="t" type="search" placeholder="片名" aria-label="片名" enterkeyhint="search">
      <label v-if="isEp || season || episode" class="n"><span>季</span><input v-model="season" inputmode="numeric" aria-label="季"></label>
      <label v-if="isEp || season || episode" class="n"><span>集</span><input v-model="episode" inputmode="numeric" aria-label="集"></label>
      <button class="go" type="submit" :disabled="busy" aria-label="搜索"><LoaderCircle v-if="busy" :size="16" class="rot" /><Search v-else :size="16" /></button>
    </form>
    <p v-if="original || runtimeMin" class="sub ellipsis">
      <template v-if="original">原名 {{ original }}</template><template v-if="original && runtimeMin"> · </template><template v-if="runtimeMin">时长 {{ runtimeMin }} 分钟</template>
    </p>
    <div class="pl">
      <div v-if="busy" class="st"><LoaderCircle :size="18" class="rot" />正在搜索在线字幕</div>
      <div v-else-if="err" class="st">
        <span>未能搜索在线字幕：{{ err }}</span>
        <button class="lk" @click="search">重试</button>
      </div>
      <div v-else-if="answer && !answer.results.length" class="st">
        <span>没有找到字幕</span>
        <small>可以改用原名或英文名，或去掉集数再搜</small>
      </div>
      <template v-else-if="answer">
        <template v-for="r in answer.results" :key="r.source">
          <button class="row" :class="{ sel: r.source === current }" @click="r.pack ? togglePack(r) : emit('pick', { source: r.source, name: r.name, format: r.format || extOf(r.name) })">
            <span class="ic">
              <LoaderCircle v-if="loading === r.source" :size="16" class="rot" />
              <template v-else-if="r.pack"><ChevronDown v-if="packs[r.source]?.open" :size="16" /><ChevronRight v-else :size="16" /></template>
              <Check v-else :size="16" class="ck" />
            </span>
            <span class="tx">
              <span class="nm ellipsis" :title="r.name">{{ r.name }}</span>
              <span class="mt">
                <span class="ellipsis">{{ meta(r) }}</span>
                <em v-if="r.match === 'episode'" class="ok">集数匹配</em>
                <em v-else-if="r.match === 'duration'" class="ok">时长匹配</em>
                <em v-if="r.pack">字幕包</em>
              </span>
              <span v-if="r.release" class="rl ellipsis" :title="r.release">{{ r.release }}</span>
            </span>
          </button>
          <div v-if="r.pack && packs[r.source]?.open" class="files">
            <div v-if="packs[r.source].loading" class="st sm"><LoaderCircle :size="14" class="rot" />正在列出字幕包里的文件</div>
            <div v-else-if="packs[r.source].err" class="st sm">未能列出文件：{{ packs[r.source].err }}</div>
            <div v-else-if="!packs[r.source].files.length" class="st sm">字幕包里没有可直接使用的字幕文件</div>
            <button v-for="f in packs[r.source].files" :key="f.source" class="row file" :class="{ sel: f.source === current }" @click="emit('pick', { source: f.source, name: f.name, format: extOf(f.name) })">
              <span class="ic"><LoaderCircle v-if="loading === f.source" :size="16" class="rot" /><Check v-else :size="16" class="ck" /></span>
              <span class="tx"><span class="nm ellipsis" :title="f.name">{{ f.name }}</span><span v-if="f.size" class="mt">{{ f.size }}</span></span>
            </button>
          </div>
        </template>
      </template>
    </div>
    <p v-if="failed.length" class="hint">{{ failed.join('；') }}</p>
    <p v-else-if="answer?.results.length" class="hint">共 {{ answer.results.length }} 条，匹配的排在前面</p>
  </section>
</template>

<style scoped>
.os { display: flex; flex-direction: column; flex: 1 1 0; min-width: 0; min-height: 0; }
.hd { flex: none; display: flex; align-items: center; gap: 4px; margin: 0 0 8px; padding: 0 6px 0 2px; }
.hd h4 { margin: 0; font-size: var(--fs-lg); font-weight: 700; }
.bk { display: inline-grid; place-items: center; width: 30px; height: 30px; border: 0; border-radius: var(--radius-pill); background: none; color: var(--media-ink); cursor: pointer; transition: background var(--dur-fast); }
.bk:hover { background: var(--media-glass-hover); }
.q { flex: none; display: flex; align-items: center; gap: 6px; padding: 0 10px; min-width: 0; }
.q input { min-width: 0; height: 32px; padding: 0 10px; border-radius: var(--radius-sm); border: 1px solid var(--media-line); background: var(--media-glass); color: var(--media-ink); font: inherit; font-size: var(--fs-sm); outline: none; user-select: text; -webkit-user-select: text; }
.q input:focus { border-color: var(--media-ink-3); }
.q .t { flex: 1 1 auto; }
.q .n { flex: none; display: flex; align-items: center; gap: 4px; font-size: var(--fs-xs); color: var(--media-ink-3); }
.q .n input { width: 42px; padding: 0 6px; text-align: center; }
.go { flex: none; display: inline-grid; place-items: center; width: 32px; height: 32px; border: 0; border-radius: var(--radius-sm); background: var(--media-ink); color: #000; cursor: pointer; }
.go:disabled { opacity: .6; cursor: default; }
.sub { flex: none; margin: 6px 10px 0; font-size: var(--fs-xs); color: var(--media-ink-3); }
.pl { flex: 1 1 auto; min-height: 0; margin-top: 8px; overflow-x: hidden; overflow-y: auto; overscroll-behavior: contain; scrollbar-width: thin; scrollbar-color: var(--media-line) transparent; }
.pl::-webkit-scrollbar { width: 6px; }
.pl::-webkit-scrollbar-thumb { background: var(--media-line); border-radius: 3px; }
.st { display: grid; justify-items: center; gap: 8px; padding: 28px 12px; text-align: center; font-size: var(--fs-sm); color: var(--media-ink-2); }
.st:has(> svg) { display: flex; justify-content: center; align-items: center; }
.st small { font-size: var(--fs-xs); color: var(--media-ink-3); }
.st.sm { padding: 8px 12px 8px 40px; justify-content: flex-start; justify-items: start; text-align: left; font-size: var(--fs-xs); }
.lk { border: 0; background: none; padding: 0; color: var(--accent); font: inherit; font-weight: 600; cursor: pointer; }
.row { display: flex; align-items: flex-start; gap: 10px; width: 100%; min-width: 0; padding: 8px 10px; border: 0; border-radius: var(--radius-sm); background: none; color: var(--media-ink-2); text-align: left; cursor: pointer; }
.row:hover { background: var(--media-glass-hover); color: var(--media-ink); }
.row.sel { color: var(--media-ink); }
.row.file { padding-left: 30px; }
.ic { flex: none; display: inline-grid; place-items: center; width: 16px; height: 20px; }
.ck { visibility: hidden; color: var(--accent); }
.row.sel .ck { visibility: visible; }
.tx { display: grid; gap: 2px; min-width: 0; flex: 1; }
.nm { font-size: var(--fs-sm); font-weight: 600; }
.mt { display: flex; align-items: center; gap: 6px; min-width: 0; font-size: var(--fs-xs); color: var(--media-ink-3); }
.mt em { flex: none; font-style: normal; padding: 0 6px; border-radius: var(--radius-xs); border: 1px solid var(--media-line); }
.mt em.ok { color: var(--accent); border-color: currentColor; }
.rl { font-size: var(--fs-xs); color: var(--media-ink-3); }
.hint { flex: none; margin: 8px 10px 0; font-size: var(--fs-xs); color: var(--media-ink-3); line-height: 1.6; }
.rot { animation: spin 0.9s linear infinite; }
@keyframes spin { to { transform: rotate(360deg); } }
</style>
