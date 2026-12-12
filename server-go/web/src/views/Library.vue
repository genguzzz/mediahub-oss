<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import PosterCard from '../components/PosterCard.vue'
import { useRoute, useRouter } from 'vue-router'
import { LayoutGrid, ArrowDownWideNarrow, ChevronLeft, ChevronRight, Library as LibIcon, SearchX, Heart, History } from 'lucide-vue-next'
import EmbyCard from '../components/EmbyCard.vue'
import Empty from '../components/ui/Empty.vue'
import ErrorBox from '../components/ui/ErrorBox.vue'
import SearchInput from '../components/ui/SearchInput.vue'
import Select from '../components/ui/Select.vue'
import { api, errText, type EmbyBrief } from '../api'
import { useLoad } from '../composables/load'
import { store } from '../store'

/** 媒体库: library tiles → paged poster grid (/v1/emby/items) with search and sort. Item page is LibraryItem. */
const props = defineProps<{ view?: string }>()
const route = useRoute()
const router = useRouter()
const PAGE = 48
const SORTS = [{ value: 'added', label: '添加时间' }, { value: 'name', label: '名称' }, { value: 'year', label: '年份' }]

const views = useLoad(() => api<{ views: { id: string; name: string; adult?: boolean; type?: string }[] }>('/v1/emby/views'))
const shownViews = computed(() => (views.data.value?.views || []).filter(v => store.adult || !v.adult))

const sort = computed(() => String(route.query.sort || 'added'))
const q = computed(() => String(route.query.q || ''))
const start = computed(() => Math.max(0, Number(route.query.start) || 0))
const qIn = ref(q.value)
watch(q, v => (qIn.value = v))

function go(o: { view?: string; sort?: string; q?: string; start?: number }) {
  const v = o.view !== undefined ? o.view : props.view || ''
  const query: Record<string, string> = favorites.value ? { favorites: '1' } : {}
  const s = o.sort ?? sort.value, qq = o.q ?? q.value, st = o.start ?? 0
  if (s !== 'added') query.sort = s
  if (qq) query.q = qq
  if (st) query.start = String(st)
  router.push({ path: `/library${v ? `/${v}` : ''}`, query })
}

const favorites = computed(() => route.query.favorites === '1')
let serial = 0
const items = ref<{ items: EmbyBrief[]; total: number } | null>(null)
const err = ref('')
const loading = ref(false)
async function load() {
  const seq = ++serial
  loading.value = true
  err.value = ''
  const p = new URLSearchParams({ sort: sort.value, start: String(start.value), limit: String(PAGE) })
  if (favorites.value) p.set('favorites','1')
  if (props.view) p.set('parent', props.view)
  if (q.value) p.set('q', q.value)
  if (!store.adult) p.set('noAdult', '1')
  try {
    const result = await api<{ items: EmbyBrief[]; total: number }>(`/v1/emby/items?${p}`)
    if (seq === serial) items.value = result
  } catch (e) {
    if (seq === serial) { err.value = errText(e); items.value = null }
  } finally { if (seq === serial) loading.value = false }
}
watch(() => route.fullPath, load, { immediate: true })
const pages = computed(() => Math.ceil((items.value?.total || 0) / PAGE))
const cur = computed(() => Math.floor(start.value / PAGE))
const sortModel = computed({ get: () => sort.value, set: (v: string) => go({ sort: v }) })
</script>

<template>
  <div class="page">
    <div class="page-head">
      <h1>媒体库</h1>
      <span v-if="items" class="sub-t tnum">共 {{ items.total }} 项</span>
      <RouterLink to="/watch" class="btn ghost"><History :size="16" />观看记录</RouterLink>
      <span class="spacer"></span>
      <form @submit.prevent="go({ q: qIn.trim() })"><SearchInput v-model="qIn" placeholder="在媒体库中搜索" :shortcut="false" /></form>
      <Select v-model="sortModel" :options="SORTS" :icon="ArrowDownWideNarrow" aria-label="排序" />
    </div>

    <ErrorBox v-if="views.error.value" :text="views.error.value" @retry="views.reload" />
    <div v-else class="tiles hscroll">
      <button class="tile" :class="{ on: !view }" @click="go({ view: '' })"><LayoutGrid :size="17" />全部</button>
      <button v-for="v in shownViews" :key="v.id" class="tile" :class="{ on: view === v.id }" @click="go({ view: v.id })">
        <LibIcon :size="17" />{{ v.name }}
      </button>
      <RouterLink class="tile fav" :class="{ on: favorites }" :to="{query:{...route.query, start: undefined, favorites: favorites ? undefined : '1'}}"><Heart :size="16" :fill="favorites ? 'currentColor' : 'none'" />收藏</RouterLink>
    </div>

    <ErrorBox v-if="err && !views.error.value" :text="err" @retry="load" />
    <div v-else-if="!items && !err" class="posters"><PosterCard v-for="i in 18" :key="i" skeleton /></div>
    <Empty v-else-if="items && !items.items.length" :icon="SearchX" :text="q ? '没有匹配的条目' : favorites ? '还没有收藏' : '这个媒体库是空的'" />
    <template v-else-if="items">
      <div class="posters" :class="{ dim: loading }">
        <EmbyCard v-for="it in items.items" :key="it.id" :it="it" :sub="[it.year, it.count != null && it.type === 'Series' ? `${it.count} 集` : ''].filter(Boolean).join(' · ')" />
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
.tiles { gap: 10px; padding: 3px 0 8px; }
.tile { flex:none;display:inline-flex;align-items:center;gap:8px;border:1px solid var(--line);background:var(--bg-1);padding:10px 18px;border-radius: 24px;color:var(--text-2);cursor:pointer }
.tile:hover,.tile.on { color:var(--accent-ink);background:var(--accent-bg);border-color:color-mix(in srgb,var(--accent) 30%,transparent) }
.fav { margin-left:auto }
.posters.dim { opacity: .55; transition: opacity .2s; }
.pager { display: flex; align-items: center; justify-content: center; gap: 14px; margin-top: 8px; }
@media (max-width: 600px) { .tile { padding:8px 13px } .page-head form {flex-basis:54%}.page-head form :deep(> *) {width:100%} }
</style>
