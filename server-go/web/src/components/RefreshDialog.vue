<script setup lang="ts">
import { ref, watch } from 'vue'
import Modal from './ui/Modal.vue'
import { post } from '../api'
import { attempt, toast } from '../store'

/** 刷新元数据 with Emby's three modes (and 替换图片 for the two full ones). */
const props = defineProps<{ item: { id: string; name: string } | null }>()
const emit = defineEmits<{ close: []; done: [] }>()
const MODES = [
  { id: 'scan', label: '扫描新文件', note: '只找新增或删除的文件，不改已有元数据' },
  { id: 'missing', label: '补全缺失元数据', note: '重新抓取缺失的元数据和图片' },
  { id: 'replace', label: '替换全部元数据', note: '丢弃现有元数据，全部重新抓取' },
]
const mode = ref('scan')
const images = ref(false)
const busy = ref(false)
watch(() => props.item, () => { mode.value = 'scan'; images.value = false })
watch(mode, m => { if (m === 'scan') images.value = false })
async function go() {
  if (!props.item) return
  busy.value = true
  const r = await attempt('未能刷新', () => post(`/v1/embyadmin/items/${props.item!.id}/refresh`, { mode: mode.value, images: images.value }))
  busy.value = false
  if (r === undefined) return
  toast('已开始刷新，Emby 在后台处理')
  emit('done')
  emit('close')
}
</script>

<template>
  <Modal :open="!!item" :title="`刷新元数据：${item?.name || ''}`" narrow @close="emit('close')">
    <div class="stack" style="gap: 8px">
      <label v-for="m in MODES" :key="m.id" class="radio-card" :class="{ on: mode === m.id }">
        <input v-model="mode" type="radio" name="mode" :value="m.id" />
        <div><div>{{ m.label }}</div><div class="xs muted">{{ m.note }}</div></div>
      </label>
      <label class="check small" :class="{ muted: mode === 'scan' }" style="margin-top: 6px">
        <input v-model="images" type="checkbox" :disabled="mode === 'scan'" />同时替换现有图片（仅补全或替换时可用）
      </label>
    </div>
    <template #foot>
      <button class="btn" @click="emit('close')">取消</button>
      <button class="btn primary" :disabled="busy" @click="go">{{ busy ? '正在提交…' : '开始刷新' }}</button>
    </template>
  </Modal>
</template>
