<script setup lang="ts">
import { computed, onUnmounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { ArrowLeft, Search, BookmarkPlus, Wand2, Library, Star, CheckCircle2, Loader } from 'lucide-vue-next'
import Img from '../components/ui/Img.vue'
import ErrorBox from '../components/ui/ErrorBox.vue'
import Empty from '../components/ui/Empty.vue'
import SlideRow from '../components/ui/SlideRow.vue'
import MediaCard from '../components/MediaCard.vue'
import { api, post, errText, type MediaDetail, type MediaRelated } from '../api'
import { useLoad } from '../composables/load'
import { mediaUrl } from '../native'
import { confirm, toast, isAdmin } from '../store'
import { pickSeason, resourcesLink, subscribe } from '../actions'
import { vote } from '../fmt'

/** TMDb work page: hero, seasons with per-season library state, cast, related; 订阅 / 搜索资源 / 自动入库. */
const props = defineProps<{ type: string; id: string }>()
const router = useRouter()
const d = useLoad(() => api<MediaDetail>(`/v1/media/${props.type}/${props.id}`, { timeoutMs: 45000 }))
const rel = useLoad(() => api<MediaRelated>(`/v1/media/${props.type}/${props.id}/related`, { timeoutMs: 45000 }))
const m = computed(() => d.data.value?.media)
const status = computed(() => {
  const raw = m.value?.status || ''
  const labels: Record<string, string> = { Released: '已上映', 'Returning Series': '连载中', 'In Production': '制作中', 'Post Production': '后期制作', Ended: '已完结', Canceled: '已取消', Planned: '筹备中', Rumored: '待确认', Pilot: '试播' }
  return labels[raw] || raw
})
const lib = computed(() => d.data.value?.library)
const subs = computed(() => d.data.value?.subscriptions || [])
const seasons = computed(() => (d.data.value?.seasons || []).filter(s => s.season > 0))
const have = (s: number) => lib.value?.seasons?.[String(s)]?.length ?? 0
const subOf = (s: number) => subs.value.find(x => x.season === s)
const lastSeason = computed(() => (m.value?.type === 'tv' ? seasons.value.at(-1)?.season ?? 1 : null))

async function doSubscribe(season?: number) {
  if (!m.value) return
  const opts = season != null ? seasons.value.filter(s => s.season === season) : seasons.value
  if (await subscribe(m.value, opts)) d.reload()
}

// 自动入库: aired seasons are searched and picked by the policy; airing ones become a subscription.
const auto = ref<{ state: 'running' | 'done' | 'error'; lines: string[] } | null>(null)
let alive = true
onUnmounted(() => { alive = false })
async function autoIngest() {
  const mm = m.value
  if (!mm) return
  let seasonList: number[] | undefined
  if (mm.type === 'tv' && seasons.value.length) {
    const s = await pickSeason('自动入库哪一季', seasons.value, true)
    if (s === undefined) return
    if (s != null) seasonList = [s]
  }
  if (!(await confirm('自动入库', `按选片规则搜索并下载「${mm.title}」${seasonList ? `第 ${seasonList[0]} 季` : ''}。正在播出的季会改为订阅。`, '开始', false))) return
  auto.value = { state: 'running', lines: ['正在搜索资源…'] }
  try {
    const r = await post('/v1/ingest/auto', { tmdbid: mm.tmdbid, type: mm.type, ...(seasonList ? { seasons: seasonList } : {}) }, { timeoutMs: 60000 })
    if (!r.ok || !r.job) throw new Error(r.error || '未能开始')
    toast('已开始自动入库，正在搜索资源')
    for (let i = 0; i < 60 && alive; i++) {
      await new Promise(res => setTimeout(res, 5000))
      const j = await api(`/v1/ingest/auto/${r.job}`).catch(e => { console.warn('auto ingest poll:', errText(e)); return null })
      if (!j || j.status === 'running' || j.status === 'queued') continue
      const lines: string[] = (j.results || []).flatMap((x: any) => x.error ? [x.error] : (x.seasons || []).map((s: any) => `${s.season != null ? `第 ${s.season} 季：` : ''}${s.action || ''}${s.chosen?.length ? ` ${s.chosen.map((c: any) => c.title).join('，')}` : ''}`))
      auto.value = { state: 'done', lines: lines.length ? lines : ['已结束'] }
      toast('自动入库已结束')
      return
    }
    if (alive) auto.value = { state: 'running', lines: ['自动入库仍在进行，可在入库任务里查看'] }
  } catch (e) {
    auto.value = { state: 'error', lines: [errText(e)] }
  }
}
</script>

<template>
  <div>
    <div v-if="d.error.value" class="page"><ErrorBox :text="d.error.value" @retry="d.reload" /></div>
    <section v-else-if="!m" class="hero" aria-busy="true">
      <div class="in">
        <button class="btn ghost back" @click="router.back()"><ArrowLeft :size="15" />返回</button>
        <div class="body">
          <div class="pst skel" style="aspect-ratio: 2 / 3"></div>
          <div class="info">
            <div class="skel" style="height: 56px; width: min(46%, 420px)"></div>
            <div class="skel" style="height: 20px; width: min(32%, 300px)"></div>
            <div class="skel" style="height: 44px; width: min(100%, 400px)"></div>
            <div class="skel" style="height: 96px; max-width: 660px"></div>
          </div>
        </div>
      </div>
    </section>
    <template v-else>
      <section class="hero">
        <div class="bd" :style="m.backdrop ? { backgroundImage: `url(&quot;${mediaUrl(m.backdrop)}&quot;)` } : undefined"></div>
        <div class="in">
          <button class="btn ghost back" @click="router.back()"><ArrowLeft :size="15" />返回</button>
          <div class="body">
            <Img class="pst" :src="m.poster" :alt="m.title" ratio="2 / 3" />
            <div class="info">
              <div>
                <h1>{{ m.title }}<span v-if="m.year" class="yr"> ({{ m.year }})</span></h1>
                <div v-if="m.originalTitle && m.originalTitle !== m.title" class="muted">{{ m.originalTitle }}</div>
              </div>
              <div class="meta">
                <span class="tag">{{ m.type === 'tv' ? '剧集' : '电影' }}</span>
                <span v-if="m.vote" class="tag rate"><Star :size="10" fill="currentColor" />{{ vote(m.vote) }}</span>
                <span v-for="x in [status, m.date, ...(m.country || []), ...(m.genres || [])].filter(Boolean)" :key="x" class="tag">{{ x }}</span>
              </div>
              <div class="acts">
                <!-- in the library: going there (and playing) comes first; fetching more is secondary -->
                <RouterLink v-if="lib?.found && lib.id" :to="`/item/${lib.id}`" class="btn primary lg"><Library :size="15" />去媒体库</RouterLink>
                <template v-if="isAdmin()">
                <RouterLink :to="resourcesLink(m, lastSeason)" class="btn lg" :class="{ primary: !lib?.found }"><Search :size="15" />搜索资源</RouterLink>
                <button v-if="!(m.type === 'movie' && subs.length)" class="btn lg" @click="doSubscribe()"><BookmarkPlus :size="15" />{{ subs.length ? '再订阅一季' : '订阅' }}</button>
                <button class="btn lg" :disabled="auto?.state === 'running'" @click="autoIngest"><Wand2 :size="15" />自动入库</button>
                </template>
              </div>
              <div v-if="lib?.found" class="state ok-t"><CheckCircle2 :size="14" />已入库{{ lib.lib ? `：${lib.lib}` : '' }}{{ lib.seasons ? '，' + Object.entries(lib.seasons).map(([s, e]) => `第 ${s} 季 ${e.length} 集`).join('，') : '' }}</div>
              <div v-else-if="lib?.ok" class="state muted">媒体库里还没有</div>
              <div v-if="subs.length" class="state">订阅：<RouterLink v-for="s in subs" :key="s.id" :to="`/subscribe?id=${s.id}`" class="tag blue">{{ s.season != null ? `第 ${s.season} 季 ` : '' }}{{ s.state === 'R' ? '订阅中' : s.state === 'C' ? '已完成' : s.state }}</RouterLink></div>
              <div v-if="auto" class="auto" :class="auto.state">
                <Loader v-if="auto.state === 'running'" :size="14" class="spin-ic" />
                <div><div v-for="(l, i) in auto.lines" :key="i">{{ l }}</div></div>
              </div>
              <div v-if="m.tagline" class="muted tagline">{{ m.tagline }}</div>
              <p v-if="m.overview" class="ov">{{ m.overview }}</p>
            </div>
          </div>
        </div>
      </section>

      <div class="page">
        <section v-if="m.type === 'tv' && seasons.length">
          <div class="section-t" style="margin-bottom: 12px">季</div>
          <div class="seasons">
            <div v-for="s in seasons" :key="s.season" class="season panel">
              <Img :src="s.poster || m.poster" ratio="2 / 3" class="sp" />
              <div class="grow sbody">
                <div class="ellipsis st">{{ s.name || `第 ${s.season} 季` }}</div>
                <div class="xs muted">{{ s.episodes }} 集{{ s.airDate ? ` · ${s.airDate}` : '' }}</div>
                <div class="row wrap" style="gap: 4px; margin-top: 2px">
                  <span class="tag" :class="have(s.season) >= s.episodes && have(s.season) ? 'good' : have(s.season) ? 'warn' : ''">{{ have(s.season) ? `已入库 ${have(s.season)}/${s.episodes}` : '未入库' }}</span>
                  <span v-if="subOf(s.season)" class="tag blue">已订阅</span>
                </div>
                <div v-if="isAdmin()" class="row" style="margin-top: auto; gap: 6px">
                  <RouterLink :to="resourcesLink(m, s.season)" class="btn sm"><Search :size="12" />搜索资源</RouterLink>
                  <button v-if="!subOf(s.season)" class="btn sm" @click="doSubscribe(s.season)"><BookmarkPlus :size="12" />订阅</button>
                </div>
              </div>
            </div>
          </div>
        </section>

        <SlideRow v-if="m.people?.length" title="演职员" :item-width="104">
          <RouterLink v-for="p in m.people.slice(0, 24)" :key="`${p.id}${p.role}`" class="person" :to="`/person/${p.id}`">
            <Img :src="p.photo" ratio="1" class="av" :icon="false" :alt="p.name.slice(0, 1)" />
            <div class="small ellipsis">{{ p.name }}</div>
            <div class="xs muted ellipsis">{{ p.role }}</div>
          </RouterLink>
        </SlideRow>

        <ErrorBox v-if="rel.error.value" :text="rel.error.value" @retry="rel.reload" />
        <template v-else-if="rel.data.value">
          <SlideRow v-if="rel.data.value.collection?.parts?.length" :title="`合集：${rel.data.value.collection.name}`" :item-width="150">
            <MediaCard v-for="x in rel.data.value.collection.parts" :key="`c${x.tmdbid}`" :m="x" />
          </SlideRow>
          <SlideRow title="相关推荐" :item-width="150">
            <MediaCard v-for="x in rel.data.value.recommendations" :key="`r${x.type}${x.tmdbid}`" :m="x" />
            <Empty v-if="!rel.data.value.recommendations?.length" text="没有推荐" compact style="flex: 1 1 auto" />
          </SlideRow>
          <div v-if="rel.data.value.keywords?.length" class="tags">
            <span v-for="k in rel.data.value.keywords" :key="k.id" class="tag">{{ k.name }}</span>
          </div>
        </template>
      </div>
    </template>
  </div>
</template>

<style scoped>
.hero { position: relative; overflow: hidden; border-bottom: 1px solid var(--line); }
.bd { position: absolute; inset: 0; animation: reveal var(--dur-slow) var(--ease-out) both; background-size: cover; background-position: center 25%; opacity: .86; }
.bd::after { content: ''; position: absolute; inset: 0; background: linear-gradient(90deg, var(--bg-0) 0%, color-mix(in srgb, var(--bg-0) 80%, transparent) 45%, color-mix(in srgb, var(--bg-0) 30%, transparent) 100%), linear-gradient(0deg, var(--bg-0) 0%, transparent 40%); }
.in { position: relative; margin: 0 auto; padding: 26px var(--gutter) 54px; }
.back { margin-left: -8px; margin-bottom: 8px; }
.body { display: flex; gap: 28px; align-items: flex-start; }
.pst { width: 220px; flex: none; border-radius: var(--radius-lg); box-shadow: var(--shadow); }
.info { flex: 1; min-width: 0; display: grid; gap: 12px; align-content: start; padding-top: 6px; }
h1 { font-size: clamp(32px,3vw,52px); font-weight: 700; line-height: 1.2; }
.yr { color: var(--text-3); font-weight: 500; }
.meta, .acts { display: flex; flex-wrap: wrap; gap: 6px; }
.acts { gap: 8px; }
.rate { color: var(--gold); }
.state { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; font-size: var(--fs-sm); }
.auto { display: flex; gap: 8px; align-items: flex-start; padding: 10px 12px; border-radius: var(--radius-md); background: var(--bg-2); font-size: var(--fs-sm); max-width: 720px; }
.auto.done { background: var(--up-bg); } .auto.error { background: var(--down-bg); color: var(--down); }
.auto svg { margin-top: 3px; flex: none; }
.tagline { font-style: italic; }
.ov { margin: 0; color: var(--text-2); line-height: 1.7; max-width: 660px; font-size:15px; }
.seasons { display: grid; gap: 12px; grid-template-columns: repeat(auto-fill, minmax(min(100%, 280px), 1fr)); }
.season { display: flex; gap: 12px; padding: 10px; }
.sp { width: 76px; flex: none; border-radius: var(--radius-md); }
.sbody { display: flex; flex-direction: column; gap: 4px; }
.st { font-weight: 600; }
.person { color:inherit;text-align: center; }
.av { width: 84px; border-radius: 50%; margin: 0 auto 6px; }
@media (max-width: 900px) {
  .in { padding: 10px 14px 20px; }
  .body { gap: 14px; flex-direction: column; }
  .pst { width: 120px; }
  h1 { font-size: var(--fs-2xl); }
  .bd { opacity: .9; height:360px; }
  .bd::after {background:linear-gradient(0deg,var(--bg-0),transparent 90%)}
  .body {padding-top:36px}.info{width:100%}
  .back{background:var(--media-chip);color:var(--media-ink);margin-left:0}
  .acts .btn { font-size:14px; padding-inline:12px }
  .ov{font-size:14px}
}
</style>
