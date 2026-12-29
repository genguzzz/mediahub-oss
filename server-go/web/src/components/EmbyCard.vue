<script setup lang="ts">
import { computed } from 'vue'
import PosterCard from './PosterCard.vue'
import AppPlay from './AppPlay.vue'
import { embyImg, type EmbyBrief } from '../api'

/** An Emby item: series name for episodes, progress for resume, 未刮削 badge. Thumb (16:9) with `wide`. */
const props = defineProps<{ it: EmbyBrief; wide?: boolean; resume?: boolean; sub?: string }>()
const ep = computed(() => props.it.type === 'Episode')
const title = computed(() => (ep.value && props.it.series ? props.it.series : props.it.name))
const subline = computed(() => props.sub ?? (ep.value ? `${props.it.season != null ? `S${props.it.season}E${props.it.episode ?? '?'} ` : ''}${props.it.name}` : String(props.it.year || '')))
const to = computed(() => (props.resume ? `/play/${props.it.id}` : `/item/${ep.value && props.it.seriesId ? props.it.seriesId : props.it.id}`))
const src = computed(() => props.wide && props.it.backdrop ? embyImg(props.it.backdrop, 600, 'Backdrop') : embyImg(props.it.image, props.wide ? 560 : 360))
</script>

<template>
  <PosterCard :src="src" :title="title" :sub="subline" :to="to" :wide="wide" :progress="it.progress" :play="resume">
    <template #tl><span v-if="it.watched" class="tag solid">已看</span></template>
    <template #tr><span v-if="!it.scraped && it.type !== 'Episode'" class="tag warn">未刮削</span></template>
    <template #br><AppPlay corner :id="it.id" :type="it.type" /></template>
  </PosterCard>
</template>
