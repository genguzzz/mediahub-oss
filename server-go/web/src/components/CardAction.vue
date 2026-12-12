<script setup lang="ts">
import type { Component } from 'vue'
/** Round icon button used inside a card's hover overlay. */
defineProps<{ icon: Component; label: string; on?: boolean }>()
const emit = defineEmits<{ click: [] }>()
</script>

<template>
  <button class="ca" :class="{ on }" :aria-label="label" :title="label" @click.stop.prevent="emit('click')"><component :is="icon" :size="15" /></button>
</template>

<style scoped>
.ca { all: unset; box-sizing: border-box; width: 30px; height: 30px; border-radius: 50%; display: inline-flex; align-items: center; justify-content: center; cursor: pointer;
  background: var(--media-chip); color: var(--media-ink); backdrop-filter: blur(6px); border: 1px solid var(--media-line); transition: background .12s, color .12s, transform .12s; }
@media (hover: hover) { .ca:hover { background: var(--accent); color: var(--on-accent); border-color: var(--accent); transform: scale(1.06); } }
.ca.on { background: var(--accent); color: var(--on-accent); border-color: var(--accent); }
.ca:focus-visible { outline: 2px solid var(--accent); }
</style>
