<script setup lang="ts">
import Modal from './Modal.vue'
import { confirmState, answerConfirm } from '../../store'
</script>

<template>
  <Modal :open="confirmState.open" :title="confirmState.title" narrow confirmation @close="answerConfirm(false)">
    <div class="msg">{{ confirmState.message }}</div>
    <template #foot>
      <button class="btn" @click="answerConfirm(false)">取消</button>
      <button class="btn" :class="confirmState.danger ? 'danger solid' : 'primary'" @click="answerConfirm(true)">{{ confirmState.ok }}</button>
    </template>
  </Modal>
</template>

<style scoped>.msg { white-space: pre-wrap; color: var(--text-2); line-height: 1.6; }</style>
