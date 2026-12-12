<script setup lang="ts">
import { ref, onMounted, onUnmounted, onActivated, onDeactivated } from 'vue'
import { ChevronLeft, ChevronRight } from 'lucide-vue-next'

/** Horizontal row of cards with a title, an optional "more" link and paging arrows on PC. `skeleton`: a placeholder title of the real heading's height. */
defineProps<{ title?: string; more?: string; itemWidth?: number; skeleton?: boolean }>()
const track = ref<HTMLElement>()
const overflow = ref(false)
const update = () => { if (track.value) overflow.value = track.value.scrollWidth > track.value.clientWidth + 2 }
const changes = new MutationObserver(update)
const resize = new ResizeObserver(update)
onMounted(() => {
  if (!track.value) return
  changes.observe(track.value, { childList: true })
  resize.observe(track.value)
})
onUnmounted(() => { changes.disconnect(); resize.disconnect() })
// A kept-alive page is taken out of the document while hidden, which resets the row's scroll: keep it.
let left = 0
onDeactivated(() => { left = track.value?.scrollLeft || 0 })
onActivated(() => { if (track.value && left) track.value.scrollLeft = left })
const page = (dir: number) => track.value?.scrollBy({ left: dir * track.value.clientWidth * 0.85, behavior: 'smooth' })
</script>

<template>
  <section class="sr">
    <div v-if="title || skeleton" class="sr-h">
      <h2 v-if="skeleton"><span class="skel skel-t" style="width: 180px">&nbsp;</span></h2>
      <h2 v-else>{{ title }}</h2>
      <RouterLink v-if="more" :to="more" class="more">更多</RouterLink>
      <div v-if="overflow" class="arrows hide-sm">
        <button class="btn ghost icon sm" aria-label="向左" @click="page(-1)"><ChevronLeft :size="16" /></button>
        <button class="btn ghost icon sm" aria-label="向右" @click="page(1)"><ChevronRight :size="16" /></button>
      </div>
    </div>
    <div ref="track" class="track hscroll" :style="{ '--iw': (itemWidth || 150) + 'px' }"><slot /></div>
  </section>
</template>

<style scoped>
.sr { min-width: 0; }
.sr-h { display: flex; align-items: center; gap: 10px; margin-bottom: 10px; }
.sr-h h2 { font-size: clamp(18px,1.5vw,24px); font-weight: 700; }
.more { font-size: var(--fs-sm); color: var(--text-3); }
@media (hover: hover) { .more:hover { color: var(--accent-ink); } }
.arrows { margin-left: auto; display: flex; gap: 2px; }
.track { gap: 14px; padding: 6px 2px 8px; scroll-snap-type: x proximity; scroll-padding: 2px; }
.track > :deep(*) { flex: 0 0 var(--iw); scroll-snap-align: start; }
@media (max-width: 600px) { .track { gap: 10px; } .track > :deep(*) { flex-basis: calc(var(--iw) * .78); } }
</style>
