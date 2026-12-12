<script setup lang="ts">
import type { Component } from 'vue'
import { Toggle } from 'reka-ui'

/** On/off filter pill (Reka Toggle): icon + label + optional count; pressed = accent fill. */
defineProps<{ label: string; icon?: Component; count?: number | string; title?: string; disabled?: boolean }>()
const model = defineModel<boolean>({ required: true })
</script>

<template>
  <Toggle v-model="model" class="fchip" :title="title" :disabled="disabled">
    <component :is="icon" v-if="icon" :size="13" class="fc-ic" />
    <span>{{ label }}</span>
    <span v-if="count !== undefined" class="fc-n">{{ count }}</span>
  </Toggle>
</template>
