<script setup lang="ts" generic="T extends string">
/** Underline tabs for switching views inside a page (single choice, keyboard focusable). */
export interface TabItem<V> { value: V; label: string; count?: number }
defineProps<{ items: TabItem<T>[] }>()
const model = defineModel<T>({ required: true })
</script>

<template>
  <div class="tabs hscroll" role="tablist">
    <button v-for="t in items" :key="t.value" role="tab" class="tab" :class="{ on: model === t.value }" :aria-selected="model === t.value" @click="model = t.value">
      {{ t.label }}<span v-if="t.count != null" class="n tnum">{{ t.count }}</span>
    </button>
  </div>
</template>

<style scoped>
.tabs { gap: 2px; border-bottom: 1px solid var(--line); }
.tab { all: unset; position: relative; display: inline-flex; align-items: center; gap: 6px; padding: 9px 12px 10px; color: var(--text-3); font-weight: 500; cursor: pointer; white-space: nowrap; transition: color .12s; }
@media (hover: hover) { .tab:hover { color: var(--text-1); } }
.tab.on { color: var(--text-1); }
.tab.on::after { content: ''; position: absolute; left: 10px; right: 10px; bottom: -1px; height: 2px; border-radius: 2px; background: var(--accent); }
.tab:focus-visible { outline: 2px solid var(--accent); outline-offset: -2px; border-radius: var(--radius-sm); }
.n { font-size: var(--fs-xs); color: var(--text-3); background: var(--bg-3); border-radius: var(--radius-pill); padding: 0 6px; line-height: 16px; }
</style>
