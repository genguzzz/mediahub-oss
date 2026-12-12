<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Clapperboard } from 'lucide-vue-next'
import { mediaUrl } from '../../native'

/** Lazy image that fills its box (object-fit: cover); a neutral placeholder when missing or broken. */
const props = defineProps<{ src?: string | null; alt?: string; ratio?: string; icon?: boolean }>()
const failed = ref(false)
const loaded = ref(false)
watch(() => props.src, () => { failed.value = false; loaded.value = false })
const url = computed(() => mediaUrl(props.src))
const external = computed(() => /^https?:\/\//.test(props.src || ''))
</script>

<template>
  <div class="img" :style="ratio ? { aspectRatio: ratio } : undefined">
    <img v-if="url && !failed" :src="url" :alt="alt || ''" loading="lazy" decoding="async" :class="{ on: loaded }"
      :referrerpolicy="external ? 'no-referrer' : undefined" @load="loaded = true" @error="failed = true" />
    <div v-if="!url || failed" class="ph"><Clapperboard v-if="icon !== false" :size="18" /><span v-if="alt" class="ellipsis">{{ alt }}</span></div>
  </div>
</template>

<style scoped>
.img { position: relative; overflow: hidden; background: var(--bg-2); }
img { width: 100%; height: 100%; object-fit: cover; opacity: 0; transition: opacity .25s; }
img.on { opacity: 1; }
.ph { position: absolute; inset: 0; display: grid; place-content: center; justify-items: center; gap: 6px; padding: 8px; background:var(--art-placeholder);color:var(--art-placeholder-ink); font-size: var(--fs-sm); text-align: center; }
.ph span { max-width: 100%;min-width:0; }
</style>
