<script setup lang="ts">
import { Check, X, Loader } from 'lucide-vue-next'
import type { Step } from '../../api'
/** Pipeline steps as a connected stepper: done = filled, active = spinning ring, error = red. */
defineProps<{ steps?: Step[] | null; compact?: boolean }>()
const LABEL: Record<string, string> = { done: '已完成', active: '进行中', pending: '等待', error: '失败', skipped: '跳过' }
</script>

<template>
  <ol v-if="steps?.length" class="sb" :class="{ compact }">
    <li v-for="(s, i) in steps" :key="s.key || i" :class="s.state" :title="`${s.label}：${LABEL[s.state] || s.state}${s.last ? `\n${s.last}` : ''}`">
      <span class="node">
        <Check v-if="s.state === 'done'" :size="11" :stroke-width="3" />
        <X v-else-if="s.state === 'error'" :size="11" :stroke-width="3" />
        <Loader v-else-if="s.state === 'active'" :size="11" class="spin-ic" />
      </span>
      <span class="lb">{{ s.label }}</span>
    </li>
  </ol>
</template>

<style scoped>
.sb { list-style: none; margin: 0; padding: 0; display: grid; grid-auto-flow: column; grid-auto-columns: minmax(0, 1fr); }
li { position: relative; display: grid; justify-items: center; gap: 4px; min-width: 0; }
li:not(:first-child)::before { content: ''; position: absolute; top: 9px; right: calc(50% + 12px); left: calc(-50% + 12px); height: 2px; border-radius: 1px; background: var(--line-2); }
li.done::before, li.active::before, li.error::before { background: var(--up); }
.node { position: relative; z-index: 1; width: 20px; height: 20px; border-radius: 50%; display: inline-flex; align-items: center; justify-content: center; background: var(--bg-3); border: 2px solid var(--line-2); color: var(--text-3); }
.done .node { background: var(--up); border-color: var(--up); color: var(--on-solid); }
.active .node { border-color: var(--accent); color: var(--accent-ink); background: var(--accent-bg); }
.error .node { background: var(--down); border-color: var(--down); color: var(--on-solid); }
.skipped .node { opacity: .45; }
.lb { font-size: var(--fs-xs); color: var(--text-3); max-width: 100%; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.done .lb { color: var(--text-2); } .active .lb { color: var(--text-1); font-weight: 600; } .error .lb { color: var(--down); }
.compact .node { width: 14px; height: 14px; border-width: 2px; }
.compact .node svg { display: none; }
.compact li:not(:first-child)::before { top: 6px; right: calc(50% + 9px); left: calc(-50% + 9px); }
.compact .lb { font-size: 10px; }
</style>
