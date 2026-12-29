<script setup lang="ts">
import { computed, onActivated, onDeactivated, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { ChevronLeft, ChevronRight, Play, Info, Star, Clapperboard, Library } from 'lucide-vue-next'
import { embyImg, type EmbyBrief, type MediaBrief } from '../api'
import { mediaUrl } from '../native'
import AppPlay from './AppPlay.vue'

const props = defineProps<{ library?: EmbyBrief[]; trends?: MediaBrief[]; loading?: boolean }>()
const slides = computed(() => {
  const local = (props.library || []).map(m => ({
    title: m.name, year: m.year, score: m.rating, overview: m.overview,
    type: m.type === 'Series' ? '剧集' : '电影', genres: m.genres?.slice(0, 3),
    length: m.type === 'Series' ? '' : m.minutes ? `${m.minutes} 分钟` : '',
    image: embyImg(m.backdrop, 1600, 'Backdrop'),
    to: '/item/' + m.id, id: m.id, kind: m.type, play: m.type === 'Movie' ? '/play/' + m.id : '', label: '最新入库',
    more: { to: '/library', label: '媒体库' },
  }))
  const trends = (props.trends || []).filter(m => m.backdrop && m.tmdbid).map(m => ({
    title: m.title, year: m.year, score: m.vote, overview: m.overview, type: m.type === 'tv' ? '剧集' : '电影',
    image: m.backdrop!.replace('/w780/', '/w1280/'), genres: [] as string[], length: '',
    to: `/media/${m.type}/${m.tmdbid}`, id: '', kind: '', play: '', label: '本周趋势',
    more: { to: '/explore', label: '分类探索' },
  }))
  return [...local.filter(x => x.image), ...trends, ...local.filter(x => !x.image)].slice(0, 6)
})
const index = ref(0)
const loaded = reactive(new Set<string>())
const current = computed(() => slides.value[index.value])
// Nothing is shown until both lists have arrived and the first backdrop has loaded (or failed): until then a
// skeleton holds the space, so a slide never appears only to be replaced by another one.
const shown = computed(() => !props.loading && !!current.value && (!current.value.image || loaded.has(current.value.to)))
const failed = (to: string, e: Event) => { (e.target as HTMLImageElement).hidden = true; loaded.add(to) }
watch(() => slides.value[0]?.to, () => { index.value = 0 })
const move = (delta: number) => { index.value = (index.value + delta + slides.value.length) % slides.value.length }
// Advance every 8 s while visible and not hovered; a manual move restarts the wait.
const paused = ref(false)
let timer = 0
const arm = () => { clearInterval(timer); timer = window.setInterval(() => { if (shown.value && !paused.value && !document.hidden && slides.value.length > 1) move(1) }, 8000) }
watch(index, arm)
onMounted(arm)
onActivated(arm) // the home page is kept alive: it stays on its slide while hidden
onDeactivated(() => clearInterval(timer))
onUnmounted(() => clearInterval(timer))
let touch = 0
function swipe(e: TouchEvent) {
  const dx = e.changedTouches[0].clientX - touch
  if (Math.abs(dx) > 55 && slides.value.length > 1) move(dx < 0 ? 1 : -1)
}
</script>

<template>
  <section v-if="loading || slides.length" class="spot" :class="{ ready: shown }" :aria-busy="!shown" aria-label="精选放映" @mouseenter="paused = true" @mouseleave="paused = false" @touchstart.passive="touch = $event.touches[0].clientX" @touchend.passive="swipe">
    <!-- every backdrop stays mounted; the active one fades over the others -->
    <img v-for="(s, i) in slides" v-show="s.image" :key="s.to" class="still" :class="{ on: shown && i === index && loaded.has(s.to) }"
      :src="s.image ? mediaUrl(s.image) : undefined" alt="" :fetchpriority="i === 0 ? 'high' : 'low'" :loading="i === 0 ? 'eager' : 'lazy'"
      @load="loaded.add(s.to)" @error="failed(s.to, $event)" />
    <div class="wash"></div>
    <Transition name="copy" mode="out-in">
    <div v-if="shown && current" :key="current.to" class="copy">
      <div class="kicker"><Clapperboard :size="16" />{{ current.label }}</div>
      <h1>{{ current.title }}</h1>
      <div class="details">
        <strong v-if="current.score"><Star :size="15" fill="currentColor" />{{ current.score.toFixed(1) }}</strong>
        <span v-for="part in [current.year, current.type, current.length, ...(current.genres || [])].filter(Boolean)" :key="String(part)">{{ part }}</span>
      </div>
      <p v-if="current.overview">{{ current.overview }}</p>
      <div class="actions">
        <RouterLink v-if="current.play" class="btn primary lg" :to="current.play"><Play :size="18" fill="currentColor" />立即播放</RouterLink>
        <AppPlay v-if="current.id" :id="current.id" :type="current.kind" class="secondary">{{ current.play ? 'App 播放' : '在 App 中打开' }}</AppPlay>
        <RouterLink :class="current.play ? 'secondary' : 'primary'" class="btn lg" :to="current.to"><Info :size="18" />查看详情</RouterLink>
        <RouterLink v-if="!current.play" class="btn lg secondary" :to="current.more.to">
          <Library :size="17" />{{ current.more.label }}
        </RouterLink>
      </div>
    </div>
    <div v-else class="copy" aria-hidden="true">
      <div class="skel" style="height: 16px; width: 96px"></div>
      <div class="skel title"></div>
      <div class="skel" style="height: 16px; width: 60%"></div>
      <div class="skel" style="height: 16px; width: 85%; margin-top: 16px"></div>
      <div class="actions"><div class="skel pill"></div><div class="skel pill"></div></div>
    </div>
    </Transition>
    <div v-if="shown && slides.length > 1" class="controls">
      <button v-for="(s,i) in slides" :key="s.to" class="dash" :class="{ active: i === index }" :aria-label="s.title" :aria-pressed="i === index" @click="index = i"></button>
      <button class="arrow hide-sm" aria-label="上一部" @click="move(-1)"><ChevronLeft /></button>
      <button class="arrow hide-sm" aria-label="下一部" @click="move(1)"><ChevronRight /></button>
    </div>
  </section>
</template>

<style scoped>
.spot{position:relative;isolation:isolate;display:flex;align-items:center;min-height:clamp(425px,36vw,670px);padding:50px var(--gutter) 70px;background:var(--hero-base);overflow:hidden;color:var(--media-ink);touch-action:pan-y}
.still,.wash{position:absolute;inset:0;width:100%;height:100%;z-index:-2;object-fit:cover;object-position:60% 34%}
.still[hidden]{display:none}.still{opacity:0;transition:opacity var(--dur-slow) var(--ease-out),transform 9s linear;transform:scale(1.04)}.still.on{opacity:1;transform:scale(1)}
.spot.ready{background:var(--hero-base) url('/web/horizon.svg') 70% 51% / cover}
.skel.title{height:clamp(42px,4vw,78px);width:70%;margin:16px 0}.skel.pill{height:46px;width:132px;border-radius:24px}
.wash{z-index:-1;background:linear-gradient(0deg,var(--bg-0),transparent 22%),var(--hero-wash)}
.copy{width:min(48vw,620px)}
.copy-leave-active{transition:opacity var(--dur-out) var(--ease-out)}
.copy-enter-active{transition:opacity var(--dur-in) var(--ease-out),transform var(--dur-in) var(--ease-out)}
.copy-leave-to{opacity:0}.copy-enter-from{opacity:0;transform:translateY(var(--enter-shift))}
.kicker,.actions,.details,.details strong,.controls{display:flex;align-items:center;gap:10px}
.kicker{color:var(--hero-kicker);font-size:14px;font-weight:750;letter-spacing:3px}
h1,p{display:-webkit-box;-webkit-line-clamp:2;-webkit-box-orient:vertical;overflow:hidden;overflow-wrap:anywhere}
h1{margin:16px 0;font-size:clamp(42px,4vw,78px);line-height:1.14;font-weight:850;letter-spacing:-.035em;text-shadow:var(--media-text-shadow)}
.details{font-size:15px;flex-wrap:wrap;gap:8px 14px;font-weight:550}
.details strong{color:var(--hero-highlight);gap:5px}
.details span+span::before{content:'·';margin-right:14px;color:var(--media-ink-3)}
p{line-height:1.85;font-size:16px;max-width:36em;color:var(--hero-copy);margin:16px 0;-webkit-line-clamp:3}
.actions{margin-top:26px;gap:14px}
.btn.lg{padding:0 23px;height:46px;border-radius: 24px;font-size:15px;gap:8px;font-weight:650}
.secondary,.arrow{color:var(--media-ink);background:var(--media-glass);backdrop-filter:blur(18px);border:1px solid var(--media-line)}
.controls{position:absolute;bottom:12%;right:var(--gutter);gap:2px}
.controls button{display:grid;place-items:center;cursor:pointer}
.dash{background:none;border:0;height:36px;padding:0 3px}
.dash::before{content:'';height:4px;background:var(--media-ink-3);width:12px;border-radius: var(--radius-xs);transition:width .2s}
.active::before{width:32px;background:var(--hero-kicker)}
.arrow{width:42px;height:42px;border-radius:50%;margin-left:12px}
.arrow:hover,.secondary:hover{background:var(--media-glass-hover)}
@media(max-width:900px){
 .copy{width:100%}.spot{align-items:flex-end;min-height:clamp(420px,58svh,580px);padding:160px var(--gutter) 56px}
 .wash{background:linear-gradient(0deg,var(--bg-0),transparent 11%),var(--hero-wash-sm)}
 .still{object-position:60% 25%}.controls{right:auto;bottom:10px;left:50%;transform:translateX(-50%)}
 h1{font-size:clamp(31px,8vw,46px);margin:10px 0}p{font-size:14px;line-height:1.6;-webkit-line-clamp:2;margin:10px 0}
 .details,.kicker{font-size:13px}.actions{margin-top:18px;gap:10px}.btn.lg{padding:0 18px;height:42px;font-size:14px}
}
</style>
