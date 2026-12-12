<script setup lang="ts">
import type { Component } from 'vue'
import { Inbox } from 'lucide-vue-next'
/** Empty state: icon, one line, optional hint and action slot. */
withDefaults(defineProps<{ text: string; hint?: string; icon?: Component; compact?: boolean }>(), { icon: () => Inbox })
</script>

<template>
  <div class="empty" :class="{ compact }">
    <span class="ic"><component :is="icon" :size="compact ? 18 : 22" /></span>
    <div class="t">{{ text }}</div>
    <div v-if="hint" class="h">{{ hint }}</div>
    <div v-if="$slots.default" class="a"><slot /></div>
  </div>
</template>

<style scoped>
.empty { display: grid; justify-items: center; gap: 6px; padding: 36px 16px; text-align: center; color: var(--text-3); }
.empty.compact { padding: 16px 8px; gap: 4px; }
.ic { display: inline-flex; align-items: center; justify-content: center; width: 44px; height: 44px; border-radius: var(--radius-lg); background: var(--bg-2); color: var(--text-3); margin-bottom: 4px; }
.compact .ic { width: 32px; height: 32px; border-radius: 9px; margin-bottom: 2px; }
.t { color: var(--text-2); font-size: var(--fs-md); }
.h { font-size: var(--fs-sm); max-width: 420px; }
.a { margin-top: 8px; display: flex; gap: 8px; }
</style>
