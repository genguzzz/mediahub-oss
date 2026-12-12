<script setup lang="ts">
import Modal from './ui/Modal.vue'
import { picker, answerPicker } from '../actions'
</script>

<template>
  <Modal :open="picker.open" :title="picker.title" narrow @close="answerPicker(false)">
    <div class="sp">
      <label v-for="s in picker.seasons" :key="s.season" class="radio-card" :class="{ on: picker.value === String(s.season) }">
        <input v-model="picker.value" type="radio" name="season" :value="String(s.season)" />
        <div class="grow"><div>{{ s.name || `第 ${s.season} 季` }}</div><div class="xs muted">{{ s.episodes }} 集</div></div>
      </label>
      <label v-if="picker.allowAll" class="radio-card" :class="{ on: picker.value === 'all' }">
        <input v-model="picker.value" type="radio" name="season" value="all" />
        <div class="grow">全部季</div>
      </label>
    </div>
    <template #foot>
      <button class="btn" @click="answerPicker(false)">取消</button>
      <button class="btn primary" @click="answerPicker(true)">确定</button>
    </template>
  </Modal>
</template>

<style scoped>.sp { display: grid; gap: 8px; }</style>
