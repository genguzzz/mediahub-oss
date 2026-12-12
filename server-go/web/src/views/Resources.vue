<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { Play, Square, RotateCw, LayoutGrid, List, ArrowDownWideNarrow, ArrowUp, ArrowDown, ThumbsUp, EyeOff, Sparkles, Users, HardDrive, Clock, FilterX, Magnet } from 'lucide-vue-next'
import Segmented from '../components/ui/Segmented.vue'
import Select from '../components/ui/Select.vue'
import ChipMenu from '../components/ui/ChipMenu.vue'
import FilterChip from '../components/ui/FilterChip.vue'
import ChipGroup from '../components/ui/ChipGroup.vue'
import SearchInput from '../components/ui/SearchInput.vue'
import Meter from '../components/ui/Meter.vue'
import Empty from '../components/ui/Empty.vue'
import ErrorBox from '../components/ui/ErrorBox.vue'
import IngestDialog from '../components/IngestDialog.vue'
import { api, post, sse, errText, type Resource, type SearchData, type SearchTask, type Source } from '../api'
import { store, toast } from '../store'
import { size, ago } from '../fmt'

/**
 * 资源搜索: SSE /v1/search/stream. Smart mode (tmdbid/type/season) or raw keywords over chosen sources.
 * Events: job → update (results when changed, per-source tasks, more) → error. 加载更多 = POST /v1/search/stream/more.
 */
const route = useRoute()
const router = useRouter()
const tmdbid = Number(route.query.tmdbid) || null
const smart = !!tmdbid
const titleQ = String(route.query.title || '')
const type = ref(String(route.query.type || 'tv'))
const season = ref(route.query.season != null ? String(route.query.season) : '')
const kws = ref(([] as string[]).concat((route.query.kw as any) || []).join(' | '))

const TASK_STATE: Record<string, string> = { queued: '排队', running: '搜索中', more: '有下一页', end: '完成', error: '出错', timeout: '超时', cancelled: '已取消' }

// ---- sources (raw mode) ----
const sources = ref<Source[]>([])
const srcErr = ref('')
const chosen = ref<string[]>(([] as string[]).concat((route.query.src as any) || []))
if (!chosen.value.length) { try { chosen.value = JSON.parse(localStorage.getItem('mh_sources') || 'null') || [] } catch { chosen.value = [] } }
watch(chosen, v => localStorage.setItem('mh_sources', JSON.stringify(v)))
async function loadSources() {
  try {
    const r = await api<{ sources: Source[] }>('/v1/sources')
    sources.value = (r.sources || []).filter(s => store.adult || s.kind !== 'adult')
    chosen.value = chosen.value.filter(id => sources.value.some(s => s.id === id))
    if (!chosen.value.length) chosen.value = sources.value.filter(s => s.enabled).map(s => s.id)
    srcErr.value = ''
  } catch (e) { srcErr.value = errText(e) }
}

// ---- stream state ----
const st = reactive({ job: '' as string, data: null as SearchData | null, tasks: [] as SearchTask[], busy: false, more: false, open: false, error: '' })
let ctrl: AbortController | null = null

function start(force = false) {
  stop()
  const p = new URLSearchParams()
  if (smart) {
    p.set('mode', 'smart'); p.set('tmdbid', String(tmdbid)); p.set('type', type.value)
    if (type.value === 'tv' && season.value !== '') p.set('season', season.value)
  } else {
    const list = kws.value.split('|').map(s => s.trim()).filter(Boolean).slice(0, 4)
    if (!list.length) return toast('请输入关键词', true)
    if (!chosen.value.length) return toast('请至少选择一个来源', true)
    p.set('mode', 'raw'); p.set('type', type.value)
    list.forEach(k => p.append('kw', k))
    chosen.value.forEach(s => p.append('src', s))
  }
  if (force) p.set('force', '1')
  Object.assign(st, { job: '', data: null, tasks: [], busy: true, more: false, open: true, error: '' })
  const c = (ctrl = new AbortController())
  sse(`/v1/search/stream?${p}`, ev => {
    if (c.signal.aborted) return
    if (ev.type === 'job') st.job = ev.job
    else if (ev.type === 'error') { st.error = ev.error || '搜索出错'; st.busy = false }
    else if (ev.type === 'update') {
      if (ev.results) st.data = ev
      else if (st.data) st.data = { ...st.data, elapsed: ev.elapsed, error: ev.error ?? st.data.error }
      else if (!ev.busy && ev.error) st.error = ev.error
      st.tasks = ev.tasks || st.tasks; st.busy = ev.busy; st.more = ev.more
    }
  }, c.signal).catch(e => { if (!c.signal.aborted) st.error = errText(e) })
    .finally(() => { if (!c.signal.aborted) { st.open = false; st.busy = false; st.more = false } })
}
function stop() {
  ctrl?.abort()
  ctrl = null
  st.open = false; st.busy = false; st.more = false
}
async function more() {
  if (!st.job || st.busy || !st.more || !st.open) return
  st.busy = true
  try {
    const r = await post('/v1/search/stream/more', { job: st.job })
    if (!r.ok) { st.more = false; st.busy = false; st.error = r.error || '未能加载下一页' }
    else if (!r.started) { st.more = false; st.busy = false }
  } catch (e) { st.more = false; st.busy = false; st.error = `未能加载下一页：${errText(e)}` }
}
const doneN = computed(() => st.tasks.filter(t => t.state !== 'running' && t.state !== 'queued').length)

// ---- filters, sort, view ----
const f = reactive({ source: [] as string[], group: [] as string[], season: [] as string[], res: [] as string[], codec: [] as string[], effect: [] as string[], text: '', hideExcluded: false, onlyRec: false })
const sortKey = ref<string>(localStorage.getItem('mh_res_sort') || 'default')
const desc = ref(true)
const view = ref<'card' | 'list'>((localStorage.getItem('mh_res_view') as any) || 'card')
watch(view, v => localStorage.setItem('mh_res_view', v))
watch(sortKey, v => localStorage.setItem('mh_res_sort', v))
const SORTS = [{ value: 'default', label: '默认' }, { value: 'score', label: '评分' }, { value: 'size', label: '大小' }, { value: 'seeders', label: '做种数' }, { value: 'pubdate', label: '发布时间' }, { value: 'source', label: '来源' }]

const results = computed(() => st.data?.results || [])
const count = (key: (r: Resource) => string | null | undefined) => {
  const m = new Map<string, number>()
  for (const r of results.value) { const k = key(r); if (k != null && k !== '') m.set(k, (m.get(k) || 0) + 1) }
  return [...m].sort((a, b) => b[1] - a[1]).map(([value, n]) => ({ value, count: n }))
}
const opts = computed(() => ({
  source: (st.data?.sources || []).map(([s, n]) => ({ value: s, count: n })),
  group: (st.data?.groups || []).map(([g, n]) => ({ value: g, label: g || '未知', count: n })),
  season: count(r => (r.season != null ? String(r.season) : null)).map(o => ({ ...o, label: `第 ${o.value} 季` })),
  res: count(r => r.res),
  codec: count(r => r.codec),
  effect: count(r => r.effect),
}))
const anyFilter = computed(() => f.source.length + f.group.length + f.season.length + f.res.length + f.codec.length + f.effect.length > 0 || !!f.text || f.hideExcluded || f.onlyRec)
function clearFilters() { Object.assign(f, { source: [], group: [], season: [], res: [], codec: [], effect: [], text: '', hideExcluded: false, onlyRec: false }) }
const has = (list: string[], v: string | null | undefined) => !list.length || list.includes(v ?? '')
const rows = computed(() => {
  let list = results.value.filter(r => has(f.source, r.source) && has(f.group, r.group) && has(f.season, r.season != null ? String(r.season) : '') && has(f.res, r.res) && has(f.codec, r.codec) && has(f.effect, r.effect))
  if (f.hideExcluded) list = list.filter(r => !r.excluded)
  if (f.onlyRec) list = list.filter(r => r.recommended)
  if (f.text) { const t = f.text.toLowerCase(); list = list.filter(r => r.title.toLowerCase().includes(t)) }
  if (sortKey.value !== 'default') {
    const k = sortKey.value as keyof Resource, dir = desc.value ? -1 : 1
    list = list.slice().sort((a, b) => {
      const x = a[k], y = b[k]
      if (x == null || y == null) return Number(x == null) - Number(y == null)
      return (typeof x === 'number' && typeof y === 'number' ? x - y : String(x).localeCompare(String(y))) * dir
    })
  }
  return list
})
const LIMIT = ref(200)
watch(rows, () => (LIMIT.value = 200))
const shown = computed(() => rows.value.slice(0, LIMIT.value))
function headSort(k: string) { if (sortKey.value === k) desc.value = !desc.value; else { sortKey.value = k; desc.value = true } }

const picked = ref<Resource | null>(null)
const ctx = computed(() => ({ tmdbid, type: type.value, season: season.value }))
const scoreTone = (s: number | null) => (s == null ? '' : s >= 80 ? 'good' : s >= 50 ? 'info' : '')

let mounted = true
onMounted(async () => {
  if (smart) { start(); return }
  await loadSources()
  if (mounted && kws.value && sources.value.length) start()
})
onUnmounted(() => { mounted = false; stop() })

// The page is keyed by its full URL (router meta keyFull): a new keyword list remounts it, which starts the search.
function runRaw() {
  if (!chosen.value.length) return toast('请至少选择一个来源', true)
  const list = kws.value.split('|').map(s => s.trim()).filter(Boolean)
  if (!list.length) return toast('请输入关键词', true)
  const cur = ([] as string[]).concat((route.query.kw as any) || [])
  if (list.join('|') === cur.join('|')) start()
  else router.replace({ query: { kw: list, type: type.value } })
}
</script>

<template>
  <div class="page">
    <div class="page-head">
      <h1 class="ellipsis">{{ smart ? `搜索资源：${titleQ || `TMDb ${tmdbid}`}` : '资源搜索' }}</h1>
      <span class="spacer"></span>
    </div>

    <section class="panel qbar">
      <template v-if="smart">
        <Segmented v-model="type" :options="[{ value: 'tv', label: '剧集' }, { value: 'movie', label: '电影' }]" aria-label="类型" />
        <label v-if="type === 'tv'" class="seasonin"><span>季</span><input v-model="season" type="number" min="0" placeholder="全部" /></label>
      </template>
      <template v-else>
        <form class="kw grow" @submit.prevent="runRaw"><Magnet :size="15" class="muted" /><input v-model="kws" placeholder="关键词，多个用 | 分隔" /></form>
        <Segmented v-model="type" :options="[{ value: 'tv', label: '剧集' }, { value: 'movie', label: '电影' }]" aria-label="类型" />
      </template>
      <span class="spacer"></span>
      <button v-if="st.open" class="btn" @click="stop"><Square :size="13" />停止</button>
      <button v-else-if="st.data" class="btn" @click="start(true)"><RotateCw :size="14" />重新搜索</button>
      <button v-if="!st.open" class="btn primary" @click="smart ? start() : runRaw()"><Play :size="14" fill="currentColor" />开始搜索</button>
      <div v-if="!smart" class="srcs">
        <div class="xs muted" style="margin-bottom: 6px">来源（点击切换）</div>
        <ErrorBox v-if="srcErr" :text="srcErr" @retry="loadSources" />
        <ChipGroup v-else-if="sources.length" v-model="chosen" :options="sources.map(s => ({ value: s.id, label: s.name, title: s.note || s.desc || '' }))" aria-label="来源" />
        <div v-else class="row"><div v-for="i in 5" :key="i" class="skel" style="width: 72px; height: 28px; border-radius: var(--radius-pill)"></div></div>
      </div>
    </section>

    <!-- progress per source -->
    <section v-if="st.open || st.tasks.length || st.error || st.data" class="panel prog">
      <div class="row wrap">
        <b class="small">{{ st.tasks.length ? `已完成 ${doneN}/${st.tasks.length} 个来源` : st.open ? '正在开始搜索…' : '搜索已结束' }}</b>
        <span v-if="st.data" class="small muted tnum">共 {{ st.data.results.length }} 条{{ st.data.elapsed ? `，用时 ${Math.round(st.data.elapsed)} 秒` : '' }}</span>
        <span class="spacer" style="flex: 1"></span>
        <span v-if="st.data?.media" class="small">识别为 <b>{{ st.data.media.title }} ({{ st.data.media.year }})</b>{{ st.data.season != null ? ` 第 ${st.data.season} 季` : '' }}{{ st.data.library?.have?.length ? `，库里已有 ${st.data.library.have.length} 集` : '' }}</span>
      </div>
      <Meter v-if="st.tasks.length" :value="doneN" :max="st.tasks.length" :height="4" :tone="st.busy ? '' : 'ok'" />
      <div v-if="st.tasks.length" class="tasks hscroll">
        <span v-for="t in st.tasks" :key="t.name" class="srctag" :class="t.state" :title="t.error || `${t.pages} 页，原始 ${t.raw} 条，保留 ${t.kept} 条`">
          <span class="dot" :class="t.state === 'error' || t.state === 'timeout' ? 'bad' : t.state === 'end' || t.state === 'more' ? 'ok' : 'warn'"></span>
          {{ t.name }}<span class="muted">{{ TASK_STATE[t.state] || t.state }}</span><b v-if="t.kept" class="tnum">{{ t.kept }}</b>
        </span>
      </div>
      <div v-if="st.data?.notice" class="xs muted">{{ st.data.notice }}</div>
      <div v-if="st.error || st.data?.error" class="err-t small">{{ st.error || st.data?.error }}</div>
    </section>

    <!-- filters -->
    <section v-if="st.data?.results.length" class="fbar">
      <ChipMenu v-model="f.source" label="来源" :options="opts.source" />
      <ChipMenu v-if="opts.season.length" v-model="f.season" label="季" :options="opts.season" />
      <ChipMenu v-model="f.res" label="分辨率" :options="opts.res" />
      <ChipMenu v-model="f.codec" label="编码" :options="opts.codec" />
      <ChipMenu v-if="opts.effect.length" v-model="f.effect" label="特效" :options="opts.effect" />
      <ChipMenu v-model="f.group" label="制作组" :options="opts.group" />
      <FilterChip v-model="f.onlyRec" label="只看推荐" :icon="ThumbsUp" />
      <FilterChip v-model="f.hideExcluded" label="隐藏被排除的" :icon="EyeOff" />
      <button v-if="anyFilter" class="btn ghost sm" @click="clearFilters"><FilterX :size="13" />清除筛选</button>
      <div class="fright">
      <SearchInput v-model="f.text" placeholder="筛选标题" :shortcut="false" class="ftext" />
      <Select v-model="sortKey" :options="SORTS" :icon="ArrowDownWideNarrow" size="sm" aria-label="排序" />
      <button class="btn icon sm" :aria-label="desc ? '降序' : '升序'" :title="desc ? '降序' : '升序'" :disabled="sortKey === 'default'"  @click="desc = !desc"><component :is="desc ? ArrowDown : ArrowUp" :size="14" /></button>
      <Segmented v-model="view" size="sm" :options="[{ value: 'card', icon: LayoutGrid, title: '卡片' }, { value: 'list', icon: List, title: '列表' }]" aria-label="视图" />
      </div>
    </section>

    <!-- results -->
    <template v-if="!st.data">
      <div v-if="st.open" class="tgrid"><div v-for="i in 6" :key="i" class="skel" style="height: 132px"></div></div>
      <Empty v-else-if="!st.error" :icon="Magnet" :text="smart ? '点击开始搜索' : '输入关键词并选择来源，然后开始搜索'" />
    </template>
    <Empty v-else-if="!rows.length" :text="results.length ? '没有符合筛选的结果' : st.open ? '还没有结果' : '没有找到资源'">
      <button v-if="anyFilter" class="btn" @click="clearFilters">清除筛选</button>
    </Empty>
    <div v-else-if="view === 'card'" class="tgrid">
      <article v-for="r in shown" :key="r.id" class="tc panel clickable" :class="{ dim: r.excluded, rec: r.recommended }" tabindex="0" @keydown.enter="picked = r" @click="picked = r">
        <div class="tc-h">
          <span class="src">{{ r.source || r.indexer }}</span>
          <span v-if="r.recommended" class="tag solid"><ThumbsUp :size="10" />推荐</span>
          <span v-if="r.have" class="tag warn">已有 {{ r.have }} 集</span>
          <span class="spacer" style="flex: 1"></span>
          <span v-if="r.score != null" class="score tnum" :class="scoreTone(r.score)" title="选片评分">{{ Number(r.score).toFixed(0) }}</span>
        </div>
        <div class="tc-t clamp2" :title="r.title">{{ r.title }}</div>
        <div class="tags">
          <span v-if="r.se" class="tag info">{{ r.se }}</span>
          <span v-if="r.res" class="tag blue">{{ r.res }}</span>
          <span v-if="r.codec" class="tag">{{ r.codec }}</span>
          <span v-if="r.effect" class="tag">{{ r.effect }}</span>
          <span v-if="r.group" class="tag"><Users :size="10" />{{ r.group }}</span>
          <span v-for="t in r.tags || []" :key="t" class="tag">{{ t }}</span>
        </div>
        <div class="tc-f">
          <span><HardDrive :size="12" />{{ size(r.size) }}</span>
          <span :class="r.seeders > 0 ? 'ok-t' : 'err-t'"><ArrowUp :size="12" />{{ r.seeders }}</span>
          <span v-if="r.pubdate"><Clock :size="12" />{{ ago(r.pubdate) }}</span>
        </div>
        <div v-if="r.excluded" class="xs err-t">排除：{{ r.excluded }}</div>
        <div v-else-if="r.why?.length" class="xs muted ellipsis" :title="r.why.join('\n')"><Sparkles :size="10" /> {{ r.why.slice(0, 3).join('；') }}</div>
      </article>
    </div>
    <div v-else class="panel" style="padding: 0">
      <div class="table-scroll">
        <table>
          <thead><tr>
            <th>标题</th><th>季集</th><th>分辨率</th>
            <th class="num sortable" @click="headSort('size')">大小{{ sortKey === 'size' ? (desc ? ' ↓' : ' ↑') : '' }}</th>
            <th class="num sortable" @click="headSort('seeders')">做种{{ sortKey === 'seeders' ? (desc ? ' ↓' : ' ↑') : '' }}</th>
            <th class="sortable" @click="headSort('source')">来源{{ sortKey === 'source' ? (desc ? ' ↓' : ' ↑') : '' }}</th>
            <th class="num sortable" @click="headSort('score')">评分{{ sortKey === 'score' ? (desc ? ' ↓' : ' ↑') : '' }}</th>
            <th class="sortable" @click="headSort('pubdate')">发布{{ sortKey === 'pubdate' ? (desc ? ' ↓' : ' ↑') : '' }}</th>
          </tr></thead>
          <tbody>
            <tr v-for="r in shown" :key="r.id" class="click" :class="{ dim: r.excluded }" tabindex="0" @keydown.enter="picked = r" @click="picked = r">
              <td class="tt">
                <div><span v-if="r.recommended" class="tag solid" style="margin-right: 6px">推荐</span>{{ r.title }}</div>
                <div class="tags" style="margin-top: 4px">
                  <span v-for="t in [r.group, r.codec, r.effect, ...(r.tags || [])].filter(Boolean)" :key="t" class="tag">{{ t }}</span>
                  <span v-if="r.have" class="tag warn">已有 {{ r.have }} 集</span>
                </div>
                <div v-if="r.excluded" class="xs err-t">排除：{{ r.excluded }}</div>
              </td>
              <td>{{ r.se }}</td><td>{{ r.res }}</td>
              <td class="num">{{ size(r.size) }}</td><td class="num">{{ r.seeders }}</td><td>{{ r.source || r.indexer }}</td>
              <td class="num">{{ r.score != null ? Number(r.score).toFixed(0) : '' }}</td><td class="xs muted">{{ ago(r.pubdate) }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </div>
    <div v-if="rows.length > LIMIT" style="text-align: center"><button class="btn" @click="LIMIT += 200">显示更多（还有 {{ rows.length - LIMIT }} 条）</button></div>
    <div v-if="st.open && st.more" style="text-align: center"><button class="btn" :disabled="st.busy" @click="more">{{ st.busy ? '正在搜索…' : '加载下一页' }}</button></div>

    <IngestDialog :r="picked" :data="st.data" :ctx="ctx" @close="picked = null" />
  </div>
</template>

<style scoped>
.qbar { display: flex; flex-wrap: wrap; align-items: center; gap: 10px; }
.qbar .spacer { flex: 1; }
.seasonin { display: inline-flex; align-items: center; gap: 6px; font-size: var(--fs-sm); color: var(--text-3); }
.seasonin input { width: 76px; }
.kw { display: flex; align-items: center; gap: 8px; height: 34px; padding: 0 10px; background: var(--bg-2); border: 1px solid var(--line-2); border-radius: var(--radius-md); min-width: min(100%, 280px); }
.kw:focus-within { border-color: var(--accent); box-shadow: 0 0 0 3px var(--accent-bg); }
.kw input { all: unset; flex: 1; min-width: 0; color: var(--text-1); }
.srcs { flex-basis: 100%; padding-top: 10px; border-top: 1px solid var(--line); }
.prog { display: grid; gap: 10px; }
.tasks { gap: 6px; }
.srctag { display: inline-flex; align-items: center; gap: 6px; height: 26px; padding: 0 10px; border-radius: var(--radius-pill); background: var(--bg-2); font-size: var(--fs-xs); white-space: nowrap; flex: none; }
.fbar { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; }
.fright { display: flex; align-items: center; gap: 6px; margin-left: auto; }
.ftext { width: 170px; height: 28px; }
@media (max-width: 600px) { .fright { width: 100%; flex-wrap:wrap } .ftext { flex: 1; min-width:90px; width: auto; } }
.tgrid { display: grid; gap: 12px; grid-template-columns: repeat(auto-fill, minmax(min(100%, 340px), 1fr)); }
.tc { display: grid; gap: 8px; padding: 12px 14px; align-content: start; }
.tc.rec { border-color: color-mix(in srgb, var(--accent) 45%, var(--line)); }
.tc.dim { opacity: .5; }
.tc-h { display: flex; align-items: center; gap: 6px; }
.src { font-size: var(--fs-xs); font-weight: 600; color: var(--text-2); }
.tc-t { font-weight: 500; line-height: 1.45; word-break: break-all; }
.tc-f { display: flex; flex-wrap: wrap; gap: 14px; font-size: var(--fs-sm); color: var(--text-2); }
.tc-f span { display: inline-flex; align-items: center; gap: 4px; }
.score { min-width: 34px; height: 22px; line-height: 22px; text-align: center; border-radius: var(--radius-sm); padding: 0 6px; font-weight: 700; background: var(--bg-3); color: var(--text-2); }
.score.good { background: var(--up-bg); color: var(--up); } .score.info { background: var(--accent-bg); color: var(--accent-ink); }
.tt { min-width: 360px; white-space: normal; word-break: break-all; }
th.sortable { cursor: pointer; user-select: none; }
@media (hover: hover) { th.sortable:hover { color: var(--text-1); } }
td { white-space: nowrap; }
</style>
