<script setup lang="ts">
import { offsetText } from '../../player/subOffset'

/** 字幕时间偏移 in the 音频和字幕 panel: ±0.5 s and ±0.1 s, the current value, 重置. Keys Z / X (Shift: 0.5 s). */
defineProps<{ offset: number }>()
const emit = defineEmits<{ nudge: [number]; reset: [] }>()
const STEPS = [-0.5, -0.1, 0.1, 0.5]
</script>

<template>
  <div class="tm">
    <div class="tl">
      <span>时间偏移</span>
      <b :class="{ on: offset }" class="tnum">{{ offsetText(offset) }}</b>
      <button v-if="offset" class="rs" @click="emit('reset')">重置</button>
    </div>
    <div class="tb">
      <button v-for="d in STEPS" :key="d" class="tnum" :title="`${d < 0 ? '提前' : '延后'} ${Math.abs(d)} 秒（${Math.abs(d) === 0.5 ? 'Shift+' : ''}${d < 0 ? 'Z' : 'X'}）`" @click="emit('nudge', d)">{{ d < 0 ? '−' : '+' }}{{ Math.abs(d) }}</button>
    </div>
  </div>
</template>

<style scoped>
.tm { flex: none; display: grid; gap: 6px; margin: 8px 0 0; padding: 8px 10px 0; border-top: 1px solid var(--media-line); font-size: var(--fs-sm); color: var(--media-ink-2); }
.tl { display: flex; align-items: center; gap: 8px; min-width: 0; white-space: nowrap; }
.tl b { font-weight: 600; color: var(--media-ink-3); overflow: hidden; text-overflow: ellipsis; }
.tl b.on { color: var(--media-ink); }
.rs { margin-left: auto; border: 0; background: none; padding: 0; color: var(--accent); font: inherit; font-weight: 600; cursor: pointer; }
.rs:hover { text-decoration: underline; }
.tb { display: flex; gap: 6px; }
.tb button { flex: 1 1 0; min-width: 0; padding: 4px 0; border-radius: var(--radius-pill); border: 1px solid var(--media-line); background: none; color: var(--media-ink-2); font: inherit; cursor: pointer; transition: background var(--dur-fast), color var(--dur-fast), border-color var(--dur-fast); }
.tb button:hover { color: var(--media-ink); border-color: var(--media-ink-3); }
.tb button:active { background: var(--media-glass-hover); }
</style>
