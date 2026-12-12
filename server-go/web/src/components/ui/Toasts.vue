<script setup lang="ts">
import { CircleCheck, CircleAlert } from 'lucide-vue-next'
import { toasts } from '../../store'
</script>

<template>
  <div class="toasts" aria-live="polite">
    <TransitionGroup name="toast">
      <div v-for="t in toasts" :key="t.id" class="toast" :class="{ error: t.error }">
        <component :is="t.error ? CircleAlert : CircleCheck" :size="15" class="ic" />
        <span>{{ t.text }}</span>
      </div>
    </TransitionGroup>
  </div>
</template>

<style scoped>
.toasts { position: fixed; z-index: 200; left: 50%; transform: translateX(-50%); bottom: 24px; display: grid; gap: 8px; justify-items: center; width: min(520px, calc(100vw - 24px)); pointer-events: none; }
.toast { display: flex; align-items: flex-start; gap: 8px; padding: 10px 14px; border-radius: 10px; background: var(--bg-2); border: 1px solid var(--line-2); box-shadow: var(--shadow); color: var(--text-1); font-size: var(--fs-md); white-space: pre-wrap; pointer-events: auto; max-width: 100%; }
.ic { flex: none; margin-top: 2px; color: var(--up); }
.toast.error .ic { color: var(--down); }
.toast.error { border-color: var(--down); }
.toast-enter-active, .toast-leave-active { transition: opacity .2s, transform .2s; }
.toast-enter-from, .toast-leave-to { opacity: 0; transform: translateY(8px); }
@media (max-width: 900px) { .toasts { bottom: calc(76px + env(safe-area-inset-bottom)); } }
</style>
