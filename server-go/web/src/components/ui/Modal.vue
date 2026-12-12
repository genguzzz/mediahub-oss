<script setup lang="ts">
import { onMounted, onUnmounted, ref } from 'vue'
import { X } from 'lucide-vue-next'
import { confirmState } from '../../store'
import { useScrollLock } from '../../composables/scrollLock'

/**
 * PC: dialog anchored near the top, so content of a different height never makes it jump.
 * Phone: bottom sheet that slides up; drag the header down to dismiss. Slot `foot` is a sticky footer.
 */
const props = defineProps<{ open: boolean; title: string; wide?: boolean; narrow?: boolean; confirmation?: boolean }>()
const emit = defineEmits<{ close: [] }>()
useScrollLock(() => props.open)
const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape' && !e.defaultPrevented && props.open && (props.confirmation || !confirmState.open)) {
  e.preventDefault()
  emit('close')
} }
onMounted(() => window.addEventListener('keydown', onKey))
onUnmounted(() => window.removeEventListener('keydown', onKey))

const drag = ref(0)
let startY = 0
let dragging = false
function onDown(e: PointerEvent) {
  if (e.pointerType === 'mouse') return
  dragging = true
  startY = e.clientY
  ;(e.currentTarget as HTMLElement).setPointerCapture(e.pointerId)
}
function onMove(e: PointerEvent) { if (dragging) drag.value = Math.max(0, e.clientY - startY) }
function onUp() {
  if (!dragging) return
  dragging = false
  if (drag.value > 90) emit('close')
  drag.value = 0
}
</script>

<template>
  <Teleport to="body">
    <Transition name="sheet">
      <div v-if="open" class="backdrop" :class="{ confirmation }" @click.self="emit('close')">
        <div class="dialog" :class="{ wide, narrow, dragging: drag > 0 }" role="dialog" :aria-label="title" :style="drag ? { transform: `translateY(${drag}px)` } : undefined">
          <div class="dh" @pointerdown="onDown" @pointermove="onMove" @pointerup="onUp" @pointercancel="onUp">
            <span class="grab" aria-hidden="true"></span>
            <span class="dt ellipsis">{{ title }}</span>
            <button class="btn ghost icon sm x" aria-label="关闭" @pointerdown.stop @click="emit('close')"><X :size="16" /></button>
          </div>
          <div class="db"><slot /></div>
          <div v-if="$slots.foot" class="df"><slot name="foot" /></div>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<style scoped>
.backdrop { position: fixed; inset: 0; z-index: 100; overscroll-behavior: contain; background: var(--scrim); backdrop-filter: blur(2px); display: flex; align-items: flex-start; justify-content: center; padding: 8vh 16px 16px; }
.backdrop.confirmation { z-index: 150 }
.dialog { width: min(640px, 100%); max-height: min(84vh, 900px); display: flex; flex-direction: column; background: var(--bg-1); border: 1px solid var(--line-2); border-radius: var(--radius); box-shadow: var(--shadow); }
.dialog.wide { width: min(920px, 100%); }
.dialog.narrow { width: min(460px, 100%); }
.dh { position: relative; display: flex; align-items: center; gap: 12px; padding: 14px 14px 14px 20px; border-bottom: 1px solid var(--line); }
.grab { display: none; }
.dt { flex: 1; font-size: var(--fs-xl); font-weight: 600; }
.x { color: var(--text-3); }
.db { padding: 16px 20px 20px; overflow: auto; overscroll-behavior: contain; -webkit-overflow-scrolling: touch; }
.df { display: flex; justify-content: flex-end; gap: 8px; flex-wrap: wrap; padding: 12px 20px; border-top: 1px solid var(--line); }
.sheet-enter-active, .sheet-leave-active { transition: opacity var(--dur-in) var(--ease-out); }
.sheet-enter-active .dialog, .sheet-leave-active .dialog { transition: transform var(--dur-in) var(--ease-out); }
.sheet-enter-from, .sheet-leave-to { opacity: 0; }
.sheet-enter-from .dialog, .sheet-leave-to .dialog { transform: translateY(var(--enter-shift)) scale(.98); }
@media (max-width: 900px) {
  .backdrop { align-items: flex-end; padding: 0; }
  .dialog, .dialog.wide, .dialog.narrow { width: 100%; max-height: 90vh; max-height: 90dvh; border-radius: 16px 16px 0 0; border-bottom: none;
    padding-bottom: env(safe-area-inset-bottom); transition: transform .25s cubic-bezier(.2, .8, .2, 1); }
  .dialog.wide { height: 90vh; height: 90dvh; }
  .dialog.dragging { transition: none; }
  .dh { padding: 18px 12px 12px 16px; touch-action: none; }
  .grab { display: block; position: absolute; top: 6px; left: 50%; width: 36px; height: 4px; margin-left: -18px; border-radius: 2px; background: var(--line-2); }
  .db { flex: 1; padding: 14px 16px 18px; }
  .df { padding: 10px 16px; }
  .sheet-enter-active, .sheet-leave-active { transition: opacity .25s; }
  .sheet-enter-from .dialog, .sheet-leave-to .dialog { transform: translateY(100%); }
}
</style>
