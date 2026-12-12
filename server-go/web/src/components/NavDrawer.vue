<script setup lang="ts">
import type { Component } from 'vue'
import { DialogRoot, DialogPortal, DialogOverlay, DialogContent, DialogTitle, DialogClose } from 'reka-ui'
import { X } from 'lucide-vue-next'

/** Mobile navigation: a sheet sliding in from the right with every page that is not in the bottom bar. */
export interface NavItem { to: string; label: string; icon: Component }
defineProps<{ groups: { title: string; items: NavItem[] }[]; isOn: (to: string) => boolean; badge?: Record<string, number> }>()
const open = defineModel<boolean>('open', { default: false })
</script>

<template>
  <DialogRoot v-model:open="open">
    <DialogPortal>
      <DialogOverlay class="nd-scrim" />
      <DialogContent class="nd" aria-describedby="">
        <div class="nd-h">
          <DialogTitle class="nd-t">菜单</DialogTitle>
          <DialogClose class="btn ghost icon" aria-label="关闭菜单"><X :size="19" /></DialogClose>
        </div>
        <nav class="nd-b" aria-label="全部页面">
          <section v-for="g in groups" :key="g.title">
            <div class="nd-g">{{ g.title }}</div>
            <RouterLink v-for="n in g.items" :key="n.to" :to="n.to" class="nd-i" :class="{ on: isOn(n.to) }" @click="open = false">
              <component :is="n.icon" :size="19" /><span class="grow">{{ n.label }}</span>
              <span v-if="badge?.[n.to]" class="tag solid">{{ badge[n.to] }}</span>
            </RouterLink>
          </section>
        </nav>
      </DialogContent>
    </DialogPortal>
  </DialogRoot>
</template>

<style>
/* not scoped: reka teleports these to <body> */
.nd-scrim { position: fixed; inset: 0; z-index: 120; background: var(--scrim); backdrop-filter: blur(2px); }
.nd { position: fixed; z-index: 121; top: 0; right: 0; bottom: 0; width: min(320px, 86vw); display: flex; flex-direction: column;
  background: var(--bg-1); border-left: 1px solid var(--line); box-shadow: var(--shadow); outline: none;
  padding: env(safe-area-inset-top) env(safe-area-inset-right) env(safe-area-inset-bottom) 0; }
.nd-h { display: flex; align-items: center; justify-content: space-between; min-height: var(--header-h); padding: 0 12px 0 20px; border-bottom: 1px solid var(--line); }
.nd-t { font-size: var(--fs-xl); font-weight: 700; margin: 0; }
.nd-b { flex: 1; overflow: auto; overscroll-behavior: contain; padding: 8px 10px 16px; }
.nd-g { padding: 14px 12px 6px; font-size: var(--fs-xs); color: var(--text-3); }
.nd-i { display: flex; align-items: center; gap: 12px; padding: 12px; border-radius: var(--radius-md); color: var(--text-1); font-size: var(--fs-lg); }
.nd-i svg { color: var(--text-3); }
.nd-i.on { background: var(--accent-bg); color: var(--accent-ink); }
.nd-i.on svg { color: var(--accent-ink); }
@media (hover: hover) { .nd-i:hover { background: var(--hover); } }
.nd-scrim[data-state="open"] { animation: nd-fade var(--dur-in) var(--ease-out); }
.nd-scrim[data-state="closed"] { animation: nd-fade var(--dur-out) var(--ease-out) reverse; }
.nd[data-state="open"] { animation: nd-in var(--dur-in) var(--ease-out); }
.nd[data-state="closed"] { animation: nd-in var(--dur-out) var(--ease-out) reverse; }
@keyframes nd-fade { from { opacity: 0; } }
@keyframes nd-in { from { transform: translateX(100%); } }
</style>
