<script setup lang="ts">
import type { Component } from 'vue'
import { RotateCw } from 'lucide-vue-next'
import ErrorBox from './ui/ErrorBox.vue'

/** Dashboard card: loads on its own, shows a skeleton first, an error with retry, or "刷新失败，显示上次数据". */
/** `minH`: the card's usual loaded height in px; reserved on narrow screens so arriving data does not push the cards below. */
defineProps<{ title: string; icon?: Component; loading?: boolean; error?: string; stale?: string; hasData?: boolean; to?: string; toLabel?: string; span?: number; minH?: number }>()
const emit = defineEmits<{ retry: [] }>()
</script>

<template>
  <section class="w panel" :style="{ gridColumn: span ? `span ${span}` : undefined, '--wmin': minH ? `${minH}px` : undefined }" :class="{ full: span === 99 }">
    <header class="panel-h">
      <component :is="icon" v-if="icon" :size="16" class="ic" />
      <span>{{ title }}</span>
      <div class="aside">
        <slot name="aside" />
        <RouterLink v-if="to" :to="to" class="go">{{ toLabel || '全部' }}</RouterLink>
        <button class="btn ghost icon sm" :aria-label="`刷新${title}`" :disabled="loading" @click="emit('retry')"><RotateCw :size="13" :class="{ 'spin-ic': loading }" /></button>
      </div>
    </header>
    <ErrorBox v-if="error && !hasData" :text="error" @retry="emit('retry')" />
    <template v-else-if="!hasData"><slot name="skeleton"><div class="sk"><div class="skel" style="height: 18px; width: 60%"></div><div class="skel" style="height: 64px"></div></div></slot></template>
    <template v-else>
      <ErrorBox v-if="stale" :text="stale" stale style="margin-bottom: 10px" />
      <slot />
    </template>
  </section>
</template>

<style scoped>
.w { display: flex; flex-direction: column; min-width: 0; }
.w.full { grid-column: 1 / -1 !important; }
.ic { color: var(--text-3); }
.go { color: var(--text-3); }
@media (hover: hover) { .go:hover { color: var(--accent-ink); } }
.sk { display: grid; gap: 10px; }
@media (max-width: 900px) { .w { grid-column: auto !important; min-height: var(--wmin, 0); } .w.full { grid-column: 1 / -1 !important; } }
</style>
