<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { warmLink } from '../player/warm'
import { Play, Heart, CircleCheck, RefreshCw, ScanSearch, Trash2, Share2, ExternalLink, ArrowLeft, Star, Copy, MoreHorizontal } from 'lucide-vue-next'
import { DropdownMenuRoot, DropdownMenuTrigger, DropdownMenuPortal, DropdownMenuContent, DropdownMenuItem } from 'reka-ui'
import Img from '../components/ui/Img.vue'
import ErrorBox from '../components/ui/ErrorBox.vue'
import Empty from '../components/ui/Empty.vue'
import Modal from '../components/ui/Modal.vue'
import Loading from '../components/ui/Loading.vue'
import Tabs from '../components/ui/Tabs.vue'
import SlideRow from '../components/ui/SlideRow.vue'
import EmbyCard from '../components/EmbyCard.vue'
import AppPlay from '../components/AppPlay.vue'
import MediaCard from '../components/MediaCard.vue'
import PosterCard from '../components/PosterCard.vue'
import RefreshDialog from '../components/RefreshDialog.vue'
import IdentifyDialog from '../components/IdentifyDialog.vue'
import DeleteDialog from '../components/DeleteDialog.vue'
import { post, embyImg, errText, type EmbyDetail, type EmbyRelated, type MediaDetail, type MediaRelated } from '../api'
import { useGet } from '../composables/load'
import { mediaUrl } from '../native'
import { date, vote } from '../fmt'
import { toast, isAdmin, store } from '../store'

/**
 * Emby item page: backdrop hero, poster, overview, seasons and episodes, and the item tools; below them the people
 * (TMDb's when the work has a TMDb id, so they link to 人物; else Emby's), the library's similar items, and TMDb's
 * collection and recommendations.
 */
const props = defineProps<{ id: string }>()
const router = useRouter()
const d = useGet<EmbyDetail>(() => `/v1/emby/item/${encodeURIComponent(props.id)}`)
const it = computed(() => d.data.value?.item)
const seasons = computed(() => d.data.value?.seasons || [])
const season = ref('')
watch(seasons, s => { if (s.length && !s.some(x => String(x.season) === season.value)) season.value = String(s.find(x => x.season > 0)?.season ?? s[0].season) }, { immediate: true })
const eps = computed(() => seasons.value.find(s => String(s.season) === season.value)?.episodes || [])
const firstEp = computed(() => {
  const regular = seasons.value.filter(s => s.season > 0).flatMap(s => s.episodes)
  return regular.find(e => !e.watched) || regular[0] || seasons.value[0]?.episodes[0]
})
// What 播放 opens: its 115 link is fetched now, so the player starts without waiting for it.
const playId = computed(() => (it.value?.type === 'Series' ? firstEp.value?.id : it.value?.type === 'Movie' || it.value?.type === 'Episode' || it.value?.type === 'Video' ? it.value.id : undefined))
watch(playId, id => { if (id) warmLink(id) }, { immediate: true })
const saving = ref(false)
async function toggle(field: 'watched' | 'favorite') {
  const item = it.value
  if (!item || saving.value) return
  saving.value = true
  try {
    await post(`/v1/emby/item/${item.id}/state`, { field, value: !item[field] })
    await d.reload()
  } catch (e) { toast(`未能更新：${errText(e)}`, true) }
  finally { saving.value = false }
}
const kind = computed(() => (it.value?.type === 'Series' ? 'tv' : 'movie'))

// Loaded once the item is in, each row on its own: a failure leaves the rest of the page as it is.
const rel = useGet<EmbyRelated>(() => (it.value ? `/v1/emby/item/${encodeURIComponent(props.id)}/related${store.adult ? '' : '?noAdult=1'}` : ''))
const tmdbPath = computed(() => {
  const t = it.value?.providers?.Tmdb
  return t && /^\d+$/.test(t) && (it.value?.type === 'Movie' || it.value?.type === 'Series') ? `/v1/media/${kind.value}/${t}` : ''
})
const tm = useGet<MediaDetail>(() => tmdbPath.value, { timeoutMs: 45000 })
const tmRel = useGet<MediaRelated>(() => (tmdbPath.value ? `${tmdbPath.value}/related` : ''), { timeoutMs: 45000 })
const tmdbWaiting = computed(() => !!tmdbPath.value && !tm.data.value && !tm.error.value)
interface PersonRow { key: string; name: string; role: string; crew: boolean; photo: string; to: string }
const people = computed<PersonRow[]>(() => {
  if (tmdbWaiting.value) return [] // TMDb's people replace Emby's: wait for them rather than swap
  const t = tm.data.value?.media.people
  if (t?.length) return t.slice(0, 30).map(p => ({ key: `t${p.id}${p.role}`, name: p.name, role: p.role || '', crew: ['导演', '主创', '编剧'].includes(p.role || ''), photo: p.photo || '', to: `/person/${p.id}` }))
  return (rel.data.value?.people || []).map(p => ({ key: `e${p.id}${p.role}`, name: p.name, role: p.role, crew: p.kind === 'crew', photo: embyImg(p.photo, 200), to: p.tmdb ? `/person/${p.tmdb}` : '' }))
})
/** 导演 甲、乙 · 编剧 丙 · 出品 丁: who made it, in one line under the tags. */
const credits = computed(() => {
  const by = new Map<string, string[]>()
  const src = rel.data.value?.people?.length ? rel.data.value.people.filter(p => p.kind === 'crew') : people.value.filter(p => p.crew)
  for (const p of src) { const l = by.get(p.role) || []; if (l.length < 3 && !l.includes(p.name)) l.push(p.name); by.set(p.role, l) }
  const parts = [...by].map(([r, n]) => `${r} ${n.join('、')}`)
  const st = rel.data.value?.studios || []
  if (st.length) parts.push(`出品 ${st.slice(0, 3).join('、')}`)
  return parts.join(' · ')
})
const typeName = computed(() => ({ Series: '剧集', Movie: '电影' } as Record<string, string>)[it.value?.type || ''] || it.value?.type)

const refreshing = ref<{ id: string; name: string } | null>(null)
const identifying = ref<{ id: string; name: string } | null>(null)
const deleting = ref<{ id: string; name: string } | null>(null)
const deleteTop = ref(false)
const ref0 = () => ({ id: it.value!.id, name: it.value!.name })

const share = ref<any>(null)
const shareOpen = ref(false)
const shareErr = ref('')
async function makeShare() {
  shareOpen.value = true; share.value = null; shareErr.value = ''
  try {
    const r = await post(`/v1/emby/item/${props.id}/share`, { hours: 72 }, { timeoutMs: 95000 })
    if (!r.ok) throw new Error(r.error || '生成失败')
    share.value = r
  } catch (e) { shareErr.value = errText(e) }
}
const copy = (s: string) => navigator.clipboard?.writeText(s).then(() => toast('已复制链接'), () => toast('未能复制', true))
</script>

<template>
  <div>
    <div v-if="d.error.value" class="page"><ErrorBox :text="d.error.value" @retry="d.reload" /></div>
    <section v-else-if="!it" class="hero" aria-busy="true">
      <div class="in">
        <button class="btn ghost back" @click="router.back()"><ArrowLeft :size="15" />返回</button>
        <div class="body">
          <div class="pst skel" style="aspect-ratio: 2 / 3"></div>
          <div class="info">
            <h1><span class="skel skel-t" style="width: min(70%, 420px)">&nbsp;</span></h1>
            <div class="meta"><span v-for="w in [44, 52, 40]" :key="w" class="tag skel" :style="{ width: w + 'px' }">&nbsp;</span></div>
            <div class="acts"><span class="btn lg skel" style="width: 104px"></span><span class="btn lg skel" style="width: 96px"></span></div>
            <p class="ov skel" style="height: 3lh">&nbsp;</p>
          </div>
        </div>
      </div>
    </section>
    <template v-else>
      <section class="hero">
        <div class="bd" :style="it.backdrop ? { backgroundImage: `url(&quot;${mediaUrl(embyImg(it.backdrop, 1280, 'Backdrop'))}&quot;)` } : undefined"></div>
        <div class="in">
          <button class="btn ghost back" @click="router.back()"><ArrowLeft :size="15" />返回</button>
          <div class="body">
            <Img class="pst" :src="embyImg(it.image, 400)" :alt="it.name" ratio="2 / 3" />
            <div class="info">
              <h1>{{ it.name }}<span v-if="it.year" class="yr"> ({{ it.year }})</span></h1>
              <div class="meta">
                <span class="tag">{{ typeName }}</span>
                <span v-if="it.rating" class="tag rate"><Star :size="10" fill="currentColor" />{{ vote(it.rating) }}</span>
                <span v-if="it.status" class="tag">{{ it.status }}</span>
                <span v-for="g in it.genres || []" :key="g" class="tag">{{ g }}</span>
              </div>
              <div class="acts">
                <RouterLink v-if="it.type !== 'Series'" :to="`/play/${it.id}`" class="btn primary lg"><Play :size="16" fill="currentColor" />播放</RouterLink>
                <RouterLink v-else-if="firstEp" :to="`/play/${firstEp.id}`" class="btn primary lg"><Play :size="16" fill="currentColor" />播放 S{{ firstEp.season }} E{{ firstEp.episode }}</RouterLink>
                <AppPlay v-if="playId" :id="playId" />
                <template v-if="d.data.value?.canTrack">
                  <button class="btn lg" :disabled="saving" :aria-pressed="!!it.favorite" @click="toggle('favorite')"><Heart :size="16" :fill="it.favorite ? 'currentColor' : 'none'" />{{ it.favorite ? '已收藏' : '收藏' }}</button>
                  <button class="btn lg" :disabled="saving" :aria-pressed="!!it.watched" @click="toggle('watched')"><CircleCheck :size="16" />{{ it.watched ? '已看' : '标为已看' }}</button>
                </template>
                <template v-if="isAdmin()">
                <button class="btn lg" @click="refreshing = ref0()"><RefreshCw :size="15" />刷新元数据</button>
                <button v-if="it.type === 'Movie' || it.type === 'Series'" class="btn lg" @click="identifying = ref0()"><ScanSearch :size="15" />识别</button>
                <DropdownMenuRoot>
                  <DropdownMenuTrigger class="btn lg icon" aria-label="更多"><MoreHorizontal :size="16" /></DropdownMenuTrigger>
                  <DropdownMenuPortal>
                    <DropdownMenuContent class="pop" align="start" :side-offset="6">
                      <DropdownMenuItem v-if="it.providers?.Tmdb" class="pop-i" @select="router.push(`/media/${kind}/${it.providers.Tmdb}`)"><ExternalLink :size="15" />TMDb 详情</DropdownMenuItem>
                      <DropdownMenuItem class="pop-i" @select="makeShare"><Share2 :size="15" />生成分享链接</DropdownMenuItem>
                      <div class="pop-sep"></div>
                      <DropdownMenuItem class="pop-i danger" @select="deleteTop = true; deleting = ref0()"><Trash2 :size="15" />删除</DropdownMenuItem>
                    </DropdownMenuContent>
                  </DropdownMenuPortal>
                </DropdownMenuRoot>
                </template>
              </div>
              <p v-if="credits" class="credits">{{ credits }}</p>
              <p v-if="it.overview" class="ov">{{ it.overview }}</p>
              <details><summary>文件信息</summary><dl class="kv">
                <template v-if="it.path"><dt>路径</dt><dd class="mono">{{ it.path }}</dd></template>
                <template v-if="Object.keys(it.providers || {}).length"><dt>编号</dt><dd>{{ Object.entries(it.providers).map(([k, v]) => `${k}: ${v}`).join('  ') }}</dd></template>
                <template v-if="it.added"><dt>入库于</dt><dd>{{ date(it.added) }}</dd></template>
              </dl></details>
            </div>
          </div>
        </div>
      </section>

      <div v-if="seasons.length" class="page">
        <div class="section-t">季与分集</div>
        <Tabs v-model="season" :items="seasons.map(s => ({ value: String(s.season), label: s.season === 0 ? '特别篇' : `第 ${s.season} 季`, count: s.episodes.length }))" />
        <div class="eps">
          <div v-for="e in eps" :key="e.id" class="ep">
            <RouterLink :to="`/play/${e.id}`" class="th" @pointerenter="warmLink(e.id)">
              <Img :src="embyImg(e.image, 400)" ratio="16 / 9" />
              <span class="pl"><Play :size="16" fill="currentColor" /></span>
              <span v-if="e.episode != null" class="no tnum">{{ e.episode }}</span>
              <AppPlay corner :id="e.id" class="app" />
            </RouterLink>
            <div class="row" style="align-items: flex-start">
              <div class="grow">
                <div class="ellipsis t">{{ e.episode != null ? `${e.episode}. ` : '' }}{{ e.name }}</div>
                <div class="xs" :class="e.scraped ? 'muted' : 'warn-t'">{{ e.watched ? '已看 · ' : '' }}{{ e.scraped ? date(e.added).slice(0, 10) : '未刮削' }}</div>
              </div>
              <DropdownMenuRoot>
                <DropdownMenuTrigger class="btn ghost icon sm" aria-label="分集操作"><MoreHorizontal :size="15" /></DropdownMenuTrigger>
                <DropdownMenuPortal>
                  <DropdownMenuContent class="pop" align="end" :side-offset="4">
                    <DropdownMenuItem class="pop-i" @select="router.push(`/play/${e.id}`)"><Play :size="15" />播放</DropdownMenuItem>
                    <DropdownMenuItem class="pop-i" @select="refreshing = { id: e.id, name: e.name }"><RefreshCw :size="15" />刷新元数据</DropdownMenuItem>
                    <div class="pop-sep"></div>
                    <DropdownMenuItem class="pop-i danger" @select="deleteTop = false; deleting = { id: e.id, name: e.name }"><Trash2 :size="15" />删除</DropdownMenuItem>
                  </DropdownMenuContent>
                </DropdownMenuPortal>
              </DropdownMenuRoot>
            </div>
          </div>
        </div>
        <Empty v-if="!eps.length" text="这一季没有分集" compact />
      </div>

      <div class="page more">
        <SlideRow v-if="people.length" title="演职员" :item-width="104">
          <component :is="p.to ? 'RouterLink' : 'div'" v-for="p in people" :key="p.key" class="person" :to="p.to || undefined">
            <Img :src="p.photo" ratio="1" class="av" :icon="false" :alt="p.name.slice(0, 1)" />
            <div class="small ellipsis">{{ p.name }}</div>
            <div class="xs muted ellipsis">{{ p.role }}</div>
          </component>
        </SlideRow>
        <SlideRow v-else-if="(!rel.data.value && !rel.error.value) || tmdbWaiting" :item-width="104" skeleton>
          <div v-for="i in 8" :key="i" class="person"><div class="av skel" style="aspect-ratio: 1"></div><div class="skel skel-t small" style="width: 70%; margin: 0 auto">&nbsp;</div></div>
        </SlideRow>

        <ErrorBox v-if="rel.error.value" :text="rel.error.value" @retry="rel.reload" />
        <SlideRow v-else-if="rel.data.value?.similar.length" title="媒体库里的相似作品" :item-width="150">
          <EmbyCard v-for="x in rel.data.value.similar" :key="x.id" :it="x" :sub="x.year ? String(x.year) : ''" />
        </SlideRow>
        <p v-else-if="rel.data.value?.similarError" class="muted small">{{ rel.data.value.similarError }}</p>

        <template v-if="tmdbPath">
          <ErrorBox v-if="tmRel.error.value" :text="tmRel.error.value" @retry="tmRel.reload" />
          <template v-else-if="tmRel.data.value">
            <SlideRow v-if="tmRel.data.value.collection?.parts?.length" :title="`合集：${tmRel.data.value.collection.name}`" :item-width="150">
              <MediaCard v-for="x in tmRel.data.value.collection.parts" :key="`c${x.tmdbid}`" :m="x" />
            </SlideRow>
            <SlideRow v-if="tmRel.data.value.recommendations?.length" title="相关推荐" :item-width="150">
              <MediaCard v-for="x in tmRel.data.value.recommendations" :key="`r${x.type}${x.tmdbid}`" :m="x" />
            </SlideRow>
          </template>
          <SlideRow v-else :item-width="150" skeleton><PosterCard v-for="i in 8" :key="i" skeleton /></SlideRow>
        </template>
      </div>
    </template>

    <RefreshDialog :item="refreshing" @close="refreshing = null" @done="d.reload" />
    <IdentifyDialog :item="identifying" @close="identifying = null" @done="d.reload" />
    <DeleteDialog :item="deleting" @close="deleting = null" @done="deleteTop ? router.push('/library') : d.reload()" />
    <Modal :open="shareOpen" title="分享链接" @close="shareOpen = false">
      <ErrorBox v-if="shareErr" :text="shareErr" @retry="makeShare" />
      <Loading v-else-if="!share" text="正在生成分享链接" />
      <div v-else class="stack">
        <div class="row"><input :value="share.url" readonly class="grow" /><button class="btn" @click="copy(share.url)"><Copy :size="14" />复制</button></div>
        <div class="xs muted">{{ share.expires ? `有效期至 ${date(share.expires)}` : '长期有效' }}{{ share.reused ? '，沿用已有链接' : '' }}</div>
        <div v-if="share.files?.length" class="list">
          <div v-for="f in share.files" :key="f.url" class="li small"><span class="grow ellipsis">{{ f.name }}</span><button class="btn sm" @click="copy(f.url)">复制</button></div>
        </div>
      </div>
    </Modal>
  </div>
</template>

<style scoped>
.credits { color: var(--text-2); font-size: 14px; margin: 0 0 6px; }
.more { display: flex; flex-direction: column; gap: 6px; }
.person { color: inherit; text-align: center; }
.av { width: 84px; border-radius: 50%; margin: 0 auto 6px; }
summary{cursor:pointer;color:var(--text-3)}.btn[aria-pressed=true]{color:var(--accent-ink)}
.hero { position: relative; overflow: hidden; border-bottom: 1px solid var(--line); }
.bd { position: absolute; inset: 0; animation: reveal var(--dur-slow) var(--ease-out) both; background-size: cover; background-position: center 25%; opacity: .95; }
.bd::after { content: ''; position: absolute; inset: 0; background: linear-gradient(90deg, var(--bg-0) 0%, color-mix(in srgb, var(--bg-0) 80%, transparent) 45%, color-mix(in srgb, var(--bg-0) 30%, transparent) 100%), linear-gradient(0deg, var(--bg-0) 0%, transparent 40%); }
.in { position: relative; margin: 0 auto; padding: 26px var(--gutter) 54px; }
.back { margin-left: -8px; margin-bottom: 8px; }
.body { display: flex; gap: 28px; align-items: flex-start; }
.pst { width: 220px; flex: none; border-radius: var(--radius-lg); box-shadow: var(--shadow); }
.info { flex: 1; min-width: 0; display: grid; gap: 12px; align-content: start; padding-top: 6px; }
h1 { font-size: clamp(32px,3vw,52px); font-weight: 700; line-height: 1.2; }
.yr { color: var(--text-3); font-weight: 500; }
.meta { display: flex; flex-wrap: wrap; gap: 6px; }
.rate { color: var(--gold); }
.acts { display: flex; flex-wrap: wrap; gap: 8px; }
.ov { margin: 0; color: var(--text-2); line-height: 1.7; max-width: 660px; font-size:15px; }
.eps { display: grid; gap: 16px 14px; grid-template-columns: repeat(auto-fill, minmax(min(100%, 240px), 1fr)); }
.ep { display: grid; gap: 8px; min-width: 0; }
.th { position: relative; display: block; border-radius: 10px; overflow: hidden; box-shadow: 0 0 0 1px var(--line) inset; }
.pl { position: absolute; left: 50%; top: 50%; transform: translate(-50%, -50%); width: 40px; height: 40px; border-radius: 50%; display: grid; place-items: center; background: var(--accent); color: var(--on-accent); opacity: 0; transition: opacity .15s; }
@media (hover: hover) { .th:hover .pl { opacity: 1; } }
.no { position: absolute; left: 8px; bottom: 6px; font-weight: 800; font-size: var(--fs-xl); color: #fff; text-shadow: 0 1px 6px rgba(0,0,0,.8); }
.app { position: absolute; right: 8px; bottom: 8px; }
.t { font-weight: 500; }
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
