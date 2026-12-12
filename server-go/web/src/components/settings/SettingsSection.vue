<script setup lang="ts">
import type { Component } from 'vue'
/** Settings group card: icon + title (+ right-aligned `aside`), rows in the default slot. */
defineProps<{ title: string; icon?: Component; id?: string }>()
</script>

<template>
  <section :id="id" class="ss">
    <header>
      <component :is="icon" v-if="icon" :size="16" class="ic" />
      <h2>{{ title }}</h2>
      <div class="aside"><slot name="aside" /></div>
    </header>
    <div class="body"><slot /></div>
  </section>
</template>

<style scoped>
.ss { background: var(--bg-1); border: 1px solid var(--line); border-radius: var(--radius); min-width: 0; }
header { display: flex; align-items: center; gap: 8px; padding: 14px 20px 4px; }
.ic { color: var(--text-3); flex: none; }
h2 { margin: 0; font-size: var(--fs-lg); font-weight: 600; color: var(--text-1); }
.aside { margin-left: auto; display: flex; align-items: center; gap: 8px; font-size: var(--fs-sm); }
.body { padding: 0 20px 4px; }
@media (max-width: 900px) { header { padding: 14px 16px 4px; } .body { padding: 0 16px 4px; } }
</style>
