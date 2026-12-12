<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { DropdownMenuRoot, DropdownMenuTrigger, DropdownMenuPortal, DropdownMenuContent, DropdownMenuItem } from 'reka-ui'
import { MoreVertical, Search, Magnet, Trash2, ListOrdered, ExternalLink, ArrowDownWideNarrow, BookmarkX, Sparkles, Rss, Wand2 } from 'lucide-vue-next'
import Img from '../components/ui/Img.vue'
import Tabs from '../components/ui/Tabs.vue'
import Select from '../components/ui/Select.vue'
import SearchInput from '../components/ui/SearchInput.vue'
import Empty from '../components/ui/Empty.vue'
import ErrorBox from '../components/ui/ErrorBox.vue'
import Modal from '../components/ui/Modal.vue'
import { api, post, errText, type SubDetail, type SubJobs, type Subscription } from '../api'
import { useLoad } from '../composables/load'
import { mediaUrl } from '../native'
import { attempt, confirm, loadSubs, toast } from '../store'
import { resourcesLink } from '../actions'
import { ago } from '../fmt'

/** 订阅: card grid with progress (已入库 / 共 N 集), state, actions; ?id= opens the per-episode detail. */
const route = useRoute()
const router = useRouter()
const list = useLoad(() => api<{ items: Subscription[] }>('/v1/subscriptions', { timeoutMs: 45000 }))
const kind = ref<'all' | 'tv' | 'movie'>((route.query.type as any) || 'all')
const name = ref('')
const sort = ref('default')
const items = computed(() => list.data.value?.items || [])
const shown = computed(() => {
  const q = name.value.trim().toLowerCase()
  let l = items.value.filter(s => (kind.value === 'all' || s.type === kind.value) && (!q || s.title.toLowerCase().includes(q)))
  if (sort.value === 'update') l = l.slice().sort((a, b) => String(b.lastUpdate || '').localeCompare(String(a.lastUpdate || '')))
  if (sort.value === 'lack') l = l.slice().sort((a, b) => (b.lack ?? 0) - (a.lack ?? 0))
  return l
})
// background jobs: RSS check and the auto-subscribe helper
const jobs = useLoad(() => api<SubJobs>('/v1/subscriptions/status'))
const rssLine = computed(() => {
  const r = jobs.data.value?.rss
  if (!r) return ''
  if (!r.everyMin) return 'RSS 检查已关闭（RSS_EVERY_MIN=0）'
  if (!r.last) return `RSS 每 ${r.everyMin} 分钟检查一次，还没检查过`
  return `RSS 每 ${r.everyMin} 分钟检查 · 上次 ${ago(r.last.at)}：新发布 ${r.last.new} 条，命中订阅 ${r.last.matched.length} 个${r.last.errors.length ? `，${r.last.errors.length} 个来源出错` : ''}`
})
const autoLine = computed(() => {
  const a = jobs.data.value?.auto
  if (!a) return ''
  if (!a.enabled) return '自动订阅新番未开启（AUTO_SUBSCRIBE=bangumi）'
  if (!a.last) return '自动订阅新番：每天一次，还没运行过'
  if (a.last.error) return `自动订阅新番 ${ago(a.last.at)}：${a.last.error}`
  return `自动订阅新番 ${ago(a.last.at)}：本季 ${a.last.seen} 部，新增 ${a.last.added.length}，已订阅 ${a.last.existing}，跳过 ${a.last.skipped.length}`
})
async function runJob(which: 'rss' | 'auto') {
  const r = await attempt(which === 'rss' ? '未能检查 RSS' : '未能运行自动订阅', () => post(`/v1/subscriptions/${which}/run`, {}))
  if (r) toast(r.message || (r.ok ? '已开始' : '未能开始'), !r.ok)
  setTimeout(() => { jobs.reload(); list.reload() }, 5000)
}
const status = (code: string) => ({ R: '订阅中', C: '已完成' }[code] || code)
const got = (s: Subscription) => (s.total ? Math.max(0, s.total - (s.lack ?? 0)) : 0)
const stateTone = (st: string) => (/完成/.test(st) ? 'good' : /暂停|待定/.test(st) ? 'warn' : /未开始/.test(st) ? '' : 'blue')

async function searchNow(id: number) {
  const r = await attempt('未能搜索', () => post(`/v1/subscriptions/${id}/search`, {}))
  if (r) toast(r.ok ? '已开始搜索' : `未能搜索：${r.message || ''}`, !r.ok)
}
async function remove(s: { id: number; title: string; season: number | null }) {
  if (!(await confirm('取消订阅', `取消订阅「${s.title}」${s.season != null ? `第 ${s.season} 季` : ''}？已入库的文件不受影响。`, '取消订阅'))) return
  const r = await attempt('未能取消订阅', async () => {
    const x = await api(`/v1/subscriptions/${s.id}`, { method: 'DELETE' })
    if (!x.ok) throw new Error(x.message || '原因不明')
    return x
  })
  if (!r) return
  toast('已取消订阅')
  closeDetail()
  list.reload()
  loadSubs(true)
}

// ---- detail ----
const openId = computed(() => (route.query.id ? String(route.query.id) : ''))
const detail = ref<SubDetail | null>(null)
const dErr = ref('')
async function loadDetail() {
  if (!openId.value) return
  detail.value = null; dErr.value = ''
  try { detail.value = await api(`/v1/subscriptions/${encodeURIComponent(openId.value)}`, { timeoutMs: 65000 }) } catch (e) { dErr.value = errText(e) }
}
watch(openId, loadDetail, { immediate: true })
const openDetail = (id: number) => router.push({ query: { ...route.query, id: String(id) } })
const closeDetail = () => { const q = { ...route.query }; delete q.id; router.replace({ query: q }) }
const counts = computed(() => {
  const c: Record<string, number> = {}
  for (const e of detail.value?.episodes || []) c[e.state] = (c[e.state] || 0) + 1
  return Object.entries(c)
})
const EP_TONE: Record<string, string> = { 已入库: 'good', 缺: 'warn', 卡住: 'bad', 失败: 'bad', 已取消: 'warn', 下载中: 'blue', 入库中: 'blue', 已提交: 'blue', 未播: '' }
const dSub = computed(() => detail.value?.sub)
const isFilm = computed(() => dSub.value?.season == null)
const dTm = computed(() => detail.value?.tmdb)
</script>

<template>
  <div class="page">
    <div class="page-head">
      <h1>我的订阅</h1>
      <span v-if="list.data.value" class="sub-t tnum">{{ items.length }} 个</span>
      <span class="spacer"></span>
      <SearchInput v-model="name" placeholder="按名称筛选" :shortcut="false" />
      <Select v-model="sort" :options="[{ value: 'default', label: '默认顺序' }, { value: 'update', label: '最后更新' }, { value: 'lack', label: '缺失集数' }]" :icon="ArrowDownWideNarrow" aria-label="排序" />
    </div>
    <Tabs v-model="kind" :items="[{ value: 'all', label: '全部', count: items.length }, { value: 'tv', label: '剧集', count: items.filter(s => s.type === 'tv').length }, { value: 'movie', label: '电影', count: items.filter(s => s.type === 'movie').length }]" />

    <div v-if="jobs.data.value" class="jobs xs">
      <div class="row wrap"><Rss :size="13" /><span class="grow muted">{{ rssLine }}</span><button v-if="jobs.data.value.rss.everyMin" class="btn sm" @click="runJob('rss')">检查 RSS</button></div>
      <div class="row wrap"><Wand2 :size="13" /><span class="grow muted">{{ autoLine }}</span><button v-if="jobs.data.value.auto.enabled" class="btn sm" @click="runJob('auto')">运行自动订阅</button></div>
      <details v-if="jobs.data.value.auto.last?.skipped?.length"><summary class="muted">跳过的新番</summary>
        <div v-for="x in jobs.data.value.auto.last.skipped" :key="x.name" class="muted">{{ x.name }}：{{ x.why }}</div>
      </details>
      <div v-for="e in jobs.data.value.rss.last?.errors || []" :key="e" class="warn-t">{{ e }}</div>
    </div>
    <ErrorBox v-if="list.error.value" :text="list.error.value" @retry="list.reload" />
    <div v-else-if="!list.data.value" class="sgrid"><div v-for="i in 6" :key="i" class="skel" style="height: 168px; border-radius: var(--radius-lg)"></div></div>
    <Empty v-else-if="!shown.length" :icon="BookmarkX" :text="items.length ? '没有符合的订阅' : '还没有订阅'" hint="在推荐或作品页点「订阅」，新的一集播出后会自动搜索并入库。">
      <RouterLink v-if="!items.length" to="/discover" class="btn primary"><Sparkles :size="14" />去推荐看看</RouterLink>
    </Empty>
    <div v-else class="sgrid">
      <article v-for="s in shown" :key="s.id" class="sc" tabindex="0" @click="openDetail(s.id)" @keydown.enter="openDetail(s.id)">
        <div class="bg" :style="s.backdrop || s.poster ? { backgroundImage: `url(&quot;${mediaUrl(s.backdrop || s.poster)}&quot;)` } : undefined"></div>
        <div class="fg">
          <Img :src="s.poster" ratio="2 / 3" class="pst" />
          <div class="grow info">
            <div class="row" style="align-items: flex-start">
              <div class="grow">
                <div class="t ellipsis">{{ s.title }}</div>
                <div class="xs sub2">{{ [s.year, s.season != null ? `第 ${s.season} 季` : '', s.type === 'tv' ? '剧集' : '电影'].filter(Boolean).join(' · ') }}</div>
              </div>
              <DropdownMenuRoot>
                <DropdownMenuTrigger class="menu" aria-label="订阅操作" @click.stop><MoreVertical :size="16" /></DropdownMenuTrigger>
                <DropdownMenuPortal>
                  <DropdownMenuContent class="pop" align="end" :side-offset="4">
                    <DropdownMenuItem class="pop-i" @select="openDetail(s.id)"><ListOrdered :size="15" />分集状态</DropdownMenuItem>
                    <DropdownMenuItem class="pop-i" @select="searchNow(s.id)"><Search :size="15" />立即搜索</DropdownMenuItem>
                    <DropdownMenuItem v-if="s.tmdbid" class="pop-i" @select="router.push(resourcesLink(s, s.season))"><Magnet :size="15" />搜索资源</DropdownMenuItem>
                    <DropdownMenuItem v-if="s.tmdbid" class="pop-i" @select="router.push(`/media/${s.type}/${s.tmdbid}`)"><ExternalLink :size="15" />作品页</DropdownMenuItem>
                    <div class="pop-sep"></div>
                    <DropdownMenuItem class="pop-i danger" @select="remove(s)"><Trash2 :size="15" />取消订阅</DropdownMenuItem>
                  </DropdownMenuContent>
                </DropdownMenuPortal>
              </DropdownMenuRoot>
            </div>
            <div class="row wrap" style="gap: 4px">
              <span class="tag" :class="stateTone(status(s.state))">{{ status(s.state) }}</span>
              <span v-if="s.lack" class="tag warn">缺 {{ s.lack }} 集</span>
              <span v-if="s.by === '自动订阅助手'" class="tag">自动订阅</span>
              <span v-if="s.start && s.start > 1" class="tag">从第 {{ s.start }} 集</span>
            </div>
            <div v-if="s.type === 'tv' && s.lack != null" class="pg">
              <div class="row xs"><span class="grow sub2">{{ s.total ? `已入库 ${got(s)} · 共 ${s.total} 集` : '集数未知' }}</span><span v-if="s.total" class="tnum">{{ Math.round((got(s) / s.total) * 100) }}%</span></div>
              <div class="bar"><i :style="{ width: s.total ? (got(s) / s.total) * 100 + '%' : '0' }"></i></div>
              <div class="xs sub2 ellipsis">上次搜索 {{ ago(s.lastSearch) || '无' }}</div>
            </div>
            <div v-else class="xs sub2">上次搜索 {{ ago(s.lastSearch) || '无' }}</div>
          </div>
        </div>
      </article>
    </div>

    <Modal :open="!!openId" :title="dSub ? `${dSub.name}${dSub.year ? ` (${dSub.year})` : ''}` : '订阅'" wide @close="closeDetail">
      <ErrorBox v-if="dErr" :text="dErr" @retry="loadDetail" />
      <div v-else-if="!detail" class="dh" aria-busy="true"><div class="dpst skel" style="aspect-ratio: 2 / 3"></div><div class="grow stack" style="gap: 8px"><div class="skel" style="height: 22px; width: 50%"></div><div class="skel" style="height: 16px; width: 35%"></div><div class="skel" style="height: 60px"></div></div></div>
      <Empty v-else-if="!dSub" :text="detail.error || '没有找到这条订阅'" />
      <template v-else-if="dSub">
        <div v-if="detail.ok === false && detail.error" class="err-t small">{{ detail.error }}</div>
        <div class="dh">
          <Img :src="dSub.poster" ratio="2 / 3" class="dpst" />
          <div class="grow stack" style="gap: 8px">
            <div class="tags">
              <span class="tag" :class="stateTone(status(dSub.state))">{{ status(dSub.state) }}</span>
              <span v-for="x in [dSub.season != null ? `第 ${dSub.season} 季` : '', dSub.total ? `共 ${dSub.total} 集` : '', dSub.lack != null ? `缺 ${dSub.lack} 集` : '', dSub.source === 'themoviedb' ? 'TMDb' : dSub.source].filter(Boolean)" :key="x" class="tag">{{ x }}</span>
            </div>
            <div v-if="!isFilm" class="xs muted">TMDb 第 {{ dTm?.season ?? '?' }} 季，已播 {{ dTm?.aired ?? '?' }} / {{ dTm?.episodes ?? '?' }} 集{{ dTm?.offset ? `，集数偏移 ${dTm.offset}` : '' }}</div>
            <div class="xs muted">上次搜索 {{ ago(dSub.lastSearch) || '无' }} · 上次更新 {{ ago(dSub.lastUpdate) || '无' }}</div>
            <div class="tags"><span v-for="[k, n] in counts" :key="k" class="tag" :class="EP_TONE[k]">{{ k }} {{ n }}</span></div>
            <div v-for="w in detail.warnings || []" :key="w" class="xs warn-t">{{ w }}</div>
            <div class="row wrap">
              <button class="btn primary sm" @click="searchNow(dSub.id)"><Search :size="13" />立即搜索</button>
              <RouterLink v-if="dTm?.id" class="btn sm" :to="resourcesLink({ tmdbid: dTm.id, type: isFilm ? 'movie' : 'tv', title: dSub.name }, isFilm ? null : dTm.season ?? dSub.season ?? 1)"><Magnet :size="13" />搜索资源</RouterLink>
              <RouterLink v-if="dTm?.id" class="btn sm" :to="`/media/${isFilm ? 'movie' : 'tv'}/${dTm.id}`"><ExternalLink :size="13" />作品页</RouterLink>
              <button class="btn sm danger" @click="remove({ id: dSub.id, title: dSub.name, season: dSub.season })"><Trash2 :size="13" />取消订阅</button>
            </div>
          </div>
        </div>
        <div v-if="detail.episodes?.length" class="table-scroll" style="margin-top: 14px">
          <table>
            <thead><tr><th>集</th><th>TMDb 集</th><th>状态</th><th>说明</th></tr></thead>
            <tbody>
              <tr v-for="e in detail.episodes" :key="e.ep">
                <td class="tnum">{{ e.ep }}</td><td class="tnum muted">{{ e.tmdbEp }}</td>
                <td><span class="tag" :class="EP_TONE[e.state]">{{ e.state }}</span></td>
                <td class="small" style="white-space: normal"><RouterLink v-if="e.hash" :to="`/tasks?hash=${e.hash}`">{{ e.detail || '查看任务' }}</RouterLink><span v-else class="muted">{{ e.detail }}</span></td>
              </tr>
            </tbody>
          </table>
        </div>
        <Empty v-else-if="!isFilm" text="没有分集信息" compact />
      </template>
    </Modal>
  </div>
</template>

<style scoped>
.jobs { display: grid; gap: 6px; margin: 2px 0 14px; padding: 10px 12px; border: 1px solid var(--line); border-radius: var(--radius-md); background: var(--bg-1); }
.jobs summary { cursor: pointer; }
.sgrid { display: grid; gap: 14px; grid-template-columns: repeat(auto-fill, minmax(min(100%, 360px), 1fr)); }
.sc { position: relative; overflow: hidden; border-radius: var(--radius-lg); border: 1px solid var(--line); background: var(--bg-1); cursor: pointer; transition: border-color .12s, transform .15s; color: var(--media-ink); }
@media (hover: hover) { .sc:hover { border-color: var(--line-2); transform: translateY(-2px); } }
.sc:focus-visible { outline: 2px solid var(--accent); }
.bg { position: absolute; inset: -20px; background-size: cover; background-position: center; filter: blur(18px) saturate(1.2); opacity: .55; transform: scale(1.1); }
.bg::after { content: ''; position: absolute; inset: 0; background: linear-gradient(90deg, var(--media-scrim-strong), var(--media-scrim)); }
.fg { position: relative; display: flex; gap: 14px; padding: 14px; }
.pst { width: 92px; flex: none; border-radius: var(--radius-md); box-shadow: var(--media-shadow); }
.info { display: flex; flex-direction: column; gap: 8px; min-width: 0; }
.t { font-size: var(--fs-lg); font-weight: 600; }
.sub2 { color: var(--media-ink-2); }
.menu { all: unset; display: inline-flex; padding: 4px; border-radius: var(--radius-sm); color: var(--media-ink-2); cursor: pointer; }
@media (hover: hover) { .menu:hover { background: var(--media-glass); color: var(--media-ink); } }
.pg { margin-top: auto; display: grid; gap: 4px; }
.bar { height: 5px; border-radius: var(--radius-pill); background: var(--media-track); overflow: hidden; }
.bar i { display: block; height: 100%; border-radius: inherit; background: var(--accent); }
.sc .tag { background: var(--media-glass); color: var(--media-ink); }
.sc .tag.good { background: var(--up); } .sc .tag.warn { background: var(--warn); color: var(--on-warn); } .sc .tag.blue { background: var(--info); }
.dh { display: flex; gap: 16px; }
.dpst { width: 110px; flex: none; border-radius: var(--radius-md); }
@media (max-width: 600px) { .dpst { width: 80px; } }
</style>
