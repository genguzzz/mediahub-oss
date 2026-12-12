<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import PosterCard from '../components/PosterCard.vue'
import { useRoute, useRouter } from 'vue-router'
import { Film, Tv, Flame, Star, Clock } from 'lucide-vue-next'
import MediaCard from '../components/MediaCard.vue'
import Segmented from '../components/ui/Segmented.vue'
import Empty from '../components/ui/Empty.vue'
import ErrorBox from '../components/ui/ErrorBox.vue'
import { api, errText, type MediaBrief } from '../api'
import { pageKey } from '../nav'

/** 探索: TMDb discover grid with chip filters (类型, 风格, 平台, 排序) kept in the URL; loads more on scroll. */
const route = useRoute()
const router = useRouter()
const GENRES = {
  movie: [[28, '动作'], [12, '冒险'], [16, '动画'], [35, '喜剧'], [80, '犯罪'], [99, '纪录'], [18, '剧情'], [10751, '家庭'], [14, '奇幻'], [36, '历史'], [27, '恐怖'], [10402, '音乐'], [9648, '悬疑'], [10749, '爱情'], [878, '科幻'], [53, '惊悚'], [10752, '战争'], [37, '西部']],
  tv: [[10759, '动作冒险'], [16, '动画'], [35, '喜剧'], [80, '犯罪'], [99, '纪录'], [18, '剧情'], [10751, '家庭'], [10762, '儿童'], [9648, '悬疑'], [10764, '真人秀'], [10765, '科幻奇幻'], [10767, '脱口秀'], [10768, '战争政治'], [37, '西部']],
} as Record<string, [number, string][]>
const NETWORKS: [number, string][] = [[213, 'Netflix'], [49, 'HBO'], [2739, 'Disney+'], [2552, 'Apple TV+'], [1024, 'Prime Video'], [2007, '腾讯视频'], [1330, '爱奇艺'], [1419, '优酷'], [1605, 'bilibili']]

const type = computed(() => (route.query.type === 'movie' ? 'movie' : 'tv'))
const genre = computed(() => String(route.query.genre || ''))
const network = computed(() => String(route.query.network || ''))
const sort = computed(() => String(route.query.sort || 'popularity.desc'))
const set = (k: string, v: string) => router.replace({ query: { ...route.query, [k]: v || undefined, ...(k === 'type' ? { genre: undefined, network: undefined } : {}) } })
const typeModel = computed({ get: () => type.value, set: v => set('type', v) })
const sortModel = computed({ get: () => sort.value, set: v => set('sort', v) })

const items = ref<MediaBrief[]>([])
const page = ref(0)
const busy = ref(false)
const err = ref('')
const done = ref(false)
let seq = 0
async function more() {
  if (busy.value || done.value) return
  const my = seq
  busy.value = true; err.value = ''
  const p = new URLSearchParams({ type: type.value, page: String(page.value + 1) })
  const by = sort.value === 'new' ? (type.value === 'movie' ? 'primary_release_date.desc' : 'first_air_date.desc') : sort.value
  p.set('sort_by', by)
  if (genre.value) p.set('with_genres', genre.value)
  if (network.value && type.value === 'tv') p.set('with_networks', network.value)
  try {
    const r = await api<{ items: MediaBrief[] }>(`/v1/tmdb/discover?${p}`, { timeoutMs: 45000 })
    if (my !== seq) return
    page.value++
    items.value.push(...(r.items || []))
    done.value = !(r.items || []).length || page.value >= 20
  } catch (e) { if (my === seq) err.value = errText(e) } finally { if (my === seq) busy.value = false }
}
function reset() { seq++; items.value = []; page.value = 0; done.value = false; busy.value = false; err.value = ''; more() }
watch(pageKey(() => route.fullPath), reset, { immediate: true })

const sentinel = ref<HTMLElement>()
let io: IntersectionObserver | null = null
onMounted(() => {
  io = new IntersectionObserver(es => { if (es.some(e => e.isIntersecting) && items.value.length && !err.value) more() }, { rootMargin: '600px' })
  if (sentinel.value) io.observe(sentinel.value)
})
onUnmounted(() => io?.disconnect())
</script>

<template>
  <div class="page">
    <div class="page-head">
      <h1>探索</h1>
      <span class="spacer"></span>
      <Segmented v-model="typeModel" :options="[{ value: 'tv', label: '剧集', icon: Tv }, { value: 'movie', label: '电影', icon: Film }]" aria-label="类型" />
      <Segmented v-model="sortModel" :options="[{ value: 'popularity.desc', label: '热门', icon: Flame }, { value: 'vote_average.desc', label: '高分', icon: Star }, { value: 'new', label: '最新', icon: Clock }]" aria-label="排序" />
    </div>
    <div class="filters panel">
      <div class="fr"><span class="fl">风格</span>
        <div class="hscroll chips">
          <button class="fchip" :data-state="!genre ? 'on' : 'off'" @click="set('genre', '')">全部</button>
          <button v-for="[id, n] in GENRES[type]" :key="id" class="fchip" :data-state="genre === String(id) ? 'on' : 'off'" @click="set('genre', genre === String(id) ? '' : String(id))">{{ n }}</button>
        </div>
      </div>
      <div v-if="type === 'tv'" class="fr"><span class="fl">平台</span>
        <div class="hscroll chips">
          <button class="fchip" :data-state="!network ? 'on' : 'off'" @click="set('network', '')">全部</button>
          <button v-for="[id, n] in NETWORKS" :key="id" class="fchip" :data-state="network === String(id) ? 'on' : 'off'" @click="set('network', network === String(id) ? '' : String(id))">{{ n }}</button>
        </div>
      </div>
    </div>
    <div v-if="items.length" class="posters"><MediaCard v-for="(m, i) in items" :key="`${i}${m.tmdbid}`" :m="m" :rank="sort === 'vote_average.desc' ? i + 1 : undefined" /></div>
    <div v-else-if="busy" class="posters"><PosterCard v-for="i in 18" :key="i" skeleton /></div>
    <ErrorBox v-if="err" :text="err" @retry="more" />
    <div v-else-if="busy && items.length" class="posters"><PosterCard v-for="i in 6" :key="i" skeleton /></div>
    <Empty v-else-if="!busy && !items.length" text="TMDb 里没有符合的作品" />
    <div ref="sentinel" style="height: 1px"></div>
  </div>
</template>

<style scoped>
.filters { display: grid; gap: 10px; padding: 12px 14px; }
.fr { display: flex; align-items: center; gap: 12px; min-width: 0; }
.fl { flex: none; width: 32px; font-size: var(--fs-sm); color: var(--text-3); }
.chips { gap: 6px; flex: 1; }
</style>
