<script setup lang="ts">
import { appLinks, appUrl } from '../appLink'

/**
 * Opens an item in the 影库 app on iOS; renders nothing elsewhere (appLink.ts). `corner` is the small round button on
 * artwork, which may sit inside a link: it is a button there and keeps the tap to itself. `at` = seconds to start from.
 */
const props = defineProps<{ id: string; type?: string; corner?: boolean; at?: () => number }>()
const emit = defineEmits<{ open: [] }>()
function open(e: Event) {
  e.preventDefault()
  e.stopPropagation()
  emit('open')
  // the outermost page, when another site shows this one in a frame: a frame may not start apps everywhere
  ;(window.top ?? window).location.href = appUrl(props.id, props.type, props.at?.())
}
</script>

<template>
  <button v-if="appLinks()" type="button" :class="corner ? 'corner' : 'btn lg'" :aria-label="corner ? '在影库 App 中打开' : undefined" @click="open">
    <img src="/web/icon.svg" alt="" :width="corner ? 17 : 18" :height="corner ? 17 : 18" /><slot v-if="!corner">App 播放</slot>
  </button>
</template>

<style scoped>
.corner { position: relative; display: grid; place-items: center; width: 34px; height: 34px; padding: 0; border: 0; border-radius: 50%; background: var(--media-chip); box-shadow: var(--media-shadow); backdrop-filter: blur(8px); cursor: pointer; }
.corner::after { content: ''; position: absolute; inset: -5px; } /* 44 pt to tap */
.corner:active { transform: scale(.92); }
</style>
