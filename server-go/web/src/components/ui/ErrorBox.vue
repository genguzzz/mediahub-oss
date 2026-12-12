<script setup lang="ts">
import { computed } from 'vue'
import { CircleAlert, PlugZap, RotateCw } from 'lucide-vue-next'
import { NOT_CONFIGURED } from '../../api'

/**
 * Load failure with an optional retry. `stale` = a refresh failed while older data is still shown.
 * A service the server has not configured is not a failure: it shows as a neutral notice with a link to 健康检查.
 */
const props = defineProps<{ text: string; stale?: boolean; compact?: boolean }>()
const emit = defineEmits<{ retry: [] }>()
// the client's own check (api.ts) or the server's "没有配置 …" answer
const setup = computed(() => props.text.startsWith(NOT_CONFIGURED) || props.text.startsWith('没有配置'))
</script>

<template>
  <div v-if="setup" class="eb setup" :class="{ compact }" role="status">
    <PlugZap :size="15" class="ic" />
    <span class="grow">{{ text }}</span>
    <RouterLink to="/health" class="btn sm">连接状态</RouterLink>
  </div>
  <div v-else class="eb reveal" :class="{ stale, compact }" role="alert">
    <CircleAlert :size="15" class="ic" />
    <span class="grow">{{ stale ? `刷新失败，当前显示上次数据：${text}` : `未能加载：${text}` }}</span>
    <button v-if="!stale" class="btn sm" @click="emit('retry')"><RotateCw :size="12" />重试</button>
  </div>
</template>

<style scoped>
.eb { display: flex; align-items: center; gap: 8px; padding: 10px 12px; border-radius: var(--radius-md); background: var(--down-bg); color: var(--down); font-size: var(--fs-sm); line-height: 1.45; }
.eb.stale { background: var(--warn-bg); color: var(--warn); padding: 6px 10px; font-size: var(--fs-xs); }
.eb.setup { background: var(--bg-2); color: var(--text-2); }
.ic { flex: none; }
.eb .btn { color: var(--text-1); }
</style>
