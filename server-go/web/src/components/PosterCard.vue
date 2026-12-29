<script setup lang="ts">
import { Play } from 'lucide-vue-next'
import Img from './ui/Img.vue'

/**
 * Poster (2:3) or thumb (16:9, `wide`) card. Corner slots: `tl` / `tr` badges, `br` a button on artwork; `actions` appear in a
 * gradient at the bottom on hover (always visible on touch). Emits click; `to` makes it a link.
 * `skeleton` renders the same boxes (artwork, title line, subtitle line) as placeholders, so content
 * replaces it without moving anything.
 */
defineProps<{ src?: string | null; title?: string; sub?: string; to?: string; wide?: boolean; progress?: number | null; rank?: number; play?: boolean; skeleton?: boolean }>()
const emit = defineEmits<{ click: [] }>()
</script>

<template>
  <div v-if="skeleton" class="pc sk" :class="{ wide }" aria-hidden="true">
    <div class="art skel" :style="{ aspectRatio: wide ? '16 / 9' : '2 / 3' }"></div>
    <div class="t"><span class="line skel" style="width: 72%"></span></div>
    <div class="s"><span class="line skel" style="width: 42%"></span></div>
  </div>
  <component v-else :is="to ? 'RouterLink' : 'div'" :to="to" class="pc" :class="{ wide }" role="link" tabindex="0" @click="!to && emit('click')" @keydown.enter="!to && emit('click')">
    <div class="art">
      <Img :src="src" :alt="title" :ratio="wide ? '16 / 9' : '2 / 3'" />
      <span v-if="rank" class="rank tnum">{{ rank }}</span>
      <div class="tl"><slot name="tl" /></div>
      <div class="tr"><slot name="tr" /></div>
      <div class="shade"></div>
      <div v-if="$slots.br" class="br"><slot name="br" /></div>
      <div v-if="play" class="playbtn"><Play :size="18" fill="currentColor" /></div>
      <div v-if="$slots.actions" class="acts" @click.stop.prevent><slot name="actions" /></div>
      <div v-if="progress != null && progress > 0" class="prog"><i :style="{ width: Math.min(100, progress) + '%' }"></i></div>
    </div>
    <div class="t ellipsis" :title="title">{{ title }}</div>
    <!-- always present (non-breaking space when empty) so every card in a row has the same height -->
    <div class="s ellipsis"><slot name="sub">{{ sub || '\u00a0' }}</slot></div>
  </component>
</template>

<style scoped>
.pc { display: block; min-width: 0; color: inherit; cursor: pointer; text-decoration: none !important; outline: none; }
.art { position: relative; border-radius: var(--radius-card); overflow: hidden; background: var(--bg-2); box-shadow: 0 0 0 1px var(--line) inset; transition: transform .18s ease, box-shadow .18s ease; }
.art :deep(.img) { border-radius: inherit; }
@media (hover: hover) {
  .pc:hover .art { transform: var(--lift); box-shadow: var(--card-shadow), 0 0 0 1px var(--line-2); }
  .pc:hover .shade, .pc:hover .acts, .pc:hover .playbtn { opacity: 1; }
  .pc:hover .t { color: var(--accent-ink); }
}
.pc:focus-within .acts {opacity:1}
.pc:focus-visible .art { box-shadow: 0 0 0 2px var(--accent); }
.shade { position: absolute; inset: 0; background: linear-gradient(180deg, var(--media-scrim) 0%, transparent 30%, transparent 50%, var(--media-scrim-strong) 100%); opacity: 0; transition: opacity .18s; pointer-events: none; }
.tl, .tr { position: absolute; top: 6px; display: flex; flex-direction: column; gap: 4px; z-index: 2; }
.br { position: absolute; right: 6px; bottom: 12px; z-index: 3; }
.tl { left: 6px; align-items: flex-start; } .tr { right: 6px; align-items: flex-end; }
.tl :deep(.tag), .tr :deep(.tag) { box-shadow: var(--media-shadow); backdrop-filter: blur(6px); }
.rank { position: absolute; left: 0; bottom: 0; z-index: 2; padding: 2px 10px 2px 8px; font-size: var(--fs-2xl); font-weight: 800; font-style: italic; color: var(--media-ink); text-shadow: var(--media-text-shadow); }
.acts { position: absolute; left: 0; right: 0; bottom: 0; z-index: 3; display: flex; justify-content: flex-end; gap: 6px; padding: 8px; opacity: 0; transition: opacity .18s; }
.playbtn { position: absolute; left: 50%; top: 50%; transform: translate(-50%, -50%); width: 42px; height: 42px; border-radius: 50%; display: grid; place-items: center; background: var(--accent); color: var(--on-accent); opacity: 0; transition: opacity .18s; box-shadow: var(--media-shadow); }
.prog { position: absolute; left: 8px; right: 8px; bottom: 6px; height: 3px; border-radius: 2px; background: var(--media-track); overflow: hidden; z-index: 2; }
.prog i { display: block; height: 100%; background: var(--accent); }
.sk { cursor: default; }
.sk .art { box-shadow: none; }
.line { display: inline-block; height: .8em; vertical-align: middle; border-radius: var(--radius-xs); }
.t { margin-top: 8px; font-size: var(--fs-md); font-weight: 600; color: var(--text-1); transition: color .12s; }
.s { margin-top: 1px; font-size: var(--fs-xs); color: var(--text-3); }
@media (hover: none) { .acts { opacity: 1; } .shade { opacity: .6; } }
</style>
