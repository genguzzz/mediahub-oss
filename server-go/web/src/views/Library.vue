<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import PosterCard from '../components/PosterCard.vue'
import { useRoute, useRouter } from 'vue-router'
import { LayoutGrid, ChevronLeft, ChevronRight, Library as LibIcon, SearchX, History, X } from 'lucide-vue-next'
import EmbyCard from '../components/EmbyCard.vue'
import Empty from '../components/ui/Empty.vue'
import ErrorBox from '../components/ui/ErrorBox.vue'
import SearchInput from '../components/ui/SearchInput.vue'
import SortControl from '../components/library/SortControl.vue'
import FilterPanel from '../components/library/FilterPanel.vue'
import { ascByDefault, chips, filterQuery, readFilter, type FilterOptions, type LibFilter } from '../components/library/filters'
import { api, errText, type EmbyBrief } from '../api'
import { useLoad } from '../composables/load'
import { store } from '../store'

/**
 * 媒体库: library tiles → paged poster grid (/v1/emby/items) with search, Emby's sorts and filters
 * (/v1/emby/filters lists a library's genres, years and tags). Everything lives in the URL query. While new
 * results load the old grid stays (dimmed) so nothing jumps. Item page is LibraryItem.
 */
const props = defineProps<{ view?: string }>()
const route = useRoute()
const router = useRouter()
const PAGE = 48

const views = useLoad(() => api<{ views: { id: string; name: string; adult?: boolean; type?: string }[] }>('/v1/emby/views'))
const shownViews = computed(() => (views.data.value?.views || []).filter(v => store.adult || !v.adult))

const sort = computed(() => String(route.query.sort || 'added'))
const asc = computed(() => (route.query.order === 'asc' ? true : route.query.order === 'desc' ? false : ascByDefault(sort.value)))
const q = computed(() => String(route.query.q || ''))
const start = computed(() => Math.max(0, Number(route.query.start) || 0))
const filter = computed(() => readFilter(route.query))
const active = computed(() => chips(filter.value))
const qIn = ref(q.value)
watch(q, v => (qIn.value = v))

/** Navigate with some parts changed; any change but the page goes back to the first page. */
function go(o: { view?: string; sort?: string; asc?: boolean; q?: string; start?: number; filter?: LibFilter }) {
  const v = o.view !== undefined ? o.view : props.view || ''
  const s = o.sort ?? sort.value
  const a = o.asc ?? (o.sort !== undefined ? ascByDefault(s) : asc.value)
  const qq = o.q ?? q.value, st = o.start ?? 0
  const query: Record<string, string | string[]> = filterQuery(o.filter ?? filter.value)
  if (s !== 'added') query.sort = s
  if (a !== ascByDefault(s)) query.order = a ? 'asc' : 'desc'
  if (qq) query.q = qq
  if (st) query.start = String(st)
  router.push({ path: `/library${v ? `/${v}` : ''}`, query })
}

let serial = 0
const items = ref<{ items: EmbyBrief[]; total: number } | null>(null)
const err = ref('')
const loading = ref(false)
function itemsQuery() {
  const p = new URLSearchParams({ sort: sort.value, order: asc.value ? 'asc' : 'desc', start: String(start.value), limit: String(PAGE) })
  for (const [k, v] of Object.entries(filterQuery(filter.value))) for (const x of [v].flat()) p.append(k, x)
  if (props.view) p.set('parent', props.view)
  if (q.value) p.set('q', q.value)
  if (!store.adult) p.set('noAdult', '1')
  return p
}
async function load() {
  if (!route.path.startsWith('/library')) return
  const seq = ++serial
  loading.value = true
  err.value = ''
  try {
    const result = await api<{ items: EmbyBrief[]; total: number }>(`/v1/emby/items?${itemsQuery()}`)
    if (seq === serial) items.value = result
  } catch (e) {
    if (seq === serial) { err.value = errText(e); items.value = null }
  } finally { if (seq === serial) loading.value = false }
}
watch(() => route.fullPath, load, { immediate: true })

// what this library can be filtered by
const opts = ref<FilterOptions | null>(null)
const optsErr = ref('')
let optSerial = 0
async function loadOpts() {
  if (!route.path.startsWith('/library')) return
  const seq = ++optSerial
  opts.value = null
  optsErr.value = ''
  const p = new URLSearchParams()
  if (props.view) p.set('parent', props.view)
  if (!store.adult) p.set('noAdult', '1')
  try {
    const r = await api<FilterOptions>(`/v1/emby/filters?${p}`)
    if (seq === optSerial) opts.value = r
  } catch (e) {
    if (seq === optSerial) optsErr.value = errText(e)
  }
}
watch(() => [props.view, store.adult], loadOpts, { immediate: true })

const pages = computed(() => Math.ceil((items.value?.total || 0) / PAGE))
const cur = computed(() => Math.floor(start.value / PAGE))
const emptyText = computed(() => (q.value || active.value.length ? '没有符合条件的条目' : '这个媒体库是空的'))
</script>

<template>
  <div class="page">
    <div class="page-head">
      <h1>媒体库</h1>
      <span v-if="items" class="sub-t tnum">共 {{ items.total }} 项</span>
      <RouterLink to="/watch" class="btn ghost"><History :size="16" />观看记录</RouterLink>
      <span class="spacer"></span>
      <div class="lib-tools">
        <form @submit.prevent="go({ q: qIn.trim() })"><SearchInput v-model="qIn" placeholder="在媒体库中搜索" :shortcut="false" /></form>
        <SortControl :sort="sort" :asc="asc" @sort="s => go({ sort: s })" @asc="a => go({ asc: a })" />
        <FilterPanel :filter="filter" :options="opts" :error="optsErr" :count="active.length" @change="f => go({ filter: f })" @retry="loadOpts" />
      </div>
    </div>

    <ErrorBox v-if="views.error.value" :text="views.error.value" @retry="views.reload" />
    <div v-else class="tiles hscroll">
      <button class="tile" :class="{ on: !view }" @click="go({ view: '' })"><LayoutGrid :size="17" />全部</button>
      <button v-for="v in shownViews" :key="v.id" class="tile" :class="{ on: view === v.id }" @click="go({ view: v.id })">
        <LibIcon :size="17" />{{ v.name }}
      </button>
    </div>

    <div v-if="active.length" class="active">
      <button v-for="c in active" :key="c.key" class="fchip" data-state="on" :aria-label="`去掉 ${c.label}`" @click="go({ filter: c.drop(filter) })">
        {{ c.label }}<X :size="12" class="fc-ic" />
      </button>
      <button class="btn ghost sm" @click="go({ filter: readFilter({}) })">清除全部</button>
    </div>

    <ErrorBox v-if="err && !views.error.value" :text="err" @retry="load" />
    <div v-else-if="!items && !err" class="posters"><PosterCard v-for="i in 18" :key="i" skeleton /></div>
    <Empty v-else-if="items && !items.items.length" :icon="SearchX" :text="emptyText" />
    <template v-else-if="items">
      <div class="grid-wrap">
        <div v-if="loading" class="busy" role="status" aria-label="正在加载"></div>
        <div class="posters" :class="{ dim: loading }" :aria-busy="loading">
          <EmbyCard v-for="it in items.items" :key="it.id" :it="it" :sub="[it.year, it.count != null && it.type === 'Series' ? `${it.count} 集` : ''].filter(Boolean).join(' · ')" />
        </div>
      </div>
      <div v-if="pages > 1" class="pager">
        <button class="btn" :disabled="cur === 0" @click="go({ start: Math.max(0, start - PAGE) })"><ChevronLeft :size="14" />上一页</button>
        <span class="muted small tnum">第 {{ cur + 1 }} / {{ pages }} 页</span>
        <button class="btn" :disabled="cur + 1 >= pages" @click="go({ start: start + PAGE })">下一页<ChevronRight :size="14" /></button>
      </div>
    </template>
  </div>
</template>

<style scoped>
.lib-tools { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.tiles { gap: 10px; padding: 3px 0 8px; }
.tile { flex:none;display:inline-flex;align-items:center;gap:8px;border:1px solid var(--line);background:var(--bg-1);padding:10px 18px;border-radius: 24px;color:var(--text-2);cursor:pointer }
.tile:hover,.tile.on { color:var(--accent-ink);background:var(--accent-bg);border-color:color-mix(in srgb,var(--accent) 30%,transparent) }
.active { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; margin-top: -6px; }
.posters.dim { opacity: .55; transition: opacity .2s; }
/* new results loading over the old ones: a thin running line above the grid, outside the layout */
.grid-wrap { position: relative; }
.busy { position: absolute; left: 0; right: 0; top: -9px; height: 2px; border-radius: 2px; overflow: hidden; opacity: 0; animation: busy-in .2s ease .15s forwards; }
.busy::after { content: ''; position: absolute; inset: 0; width: 30%; background: var(--accent); border-radius: inherit; animation: busy-run 1s ease-in-out infinite; }
@keyframes busy-in { to { opacity: 1; } }
@keyframes busy-run { from { transform: translateX(-100%); } to { transform: translateX(340%); } }
@media (prefers-reduced-motion: reduce) { .busy::after { animation: none; width: 100%; opacity: .5; } }
.pager { display: flex; align-items: center; justify-content: center; gap: 14px; margin-top: 8px; }
@media (max-width: 600px) {
  .tile { padding:8px 13px }
  .lib-tools { width: 100%; }
  .lib-tools form { flex: 1; min-width: 0; }
  .lib-tools form :deep(> *) { width: 100% }
}
</style>
