<script setup lang="ts">
import SlideRow from './ui/SlideRow.vue'
import PosterCard from './PosterCard.vue'
import MediaCard from './MediaCard.vue'
import Empty from './ui/Empty.vue'
import ErrorBox from './ui/ErrorBox.vue'
import { api, type MediaBrief } from '../api'
import { useLoad } from '../composables/load'

/** One /v1/discover section as a slide row; loads and fails on its own. */
const props = defineProps<{ id: string; title: string; ranked?: boolean }>()
const d = useLoad(() => api<{ items: MediaBrief[] }>(`/v1/discover/${props.id}?page=1`, { timeoutMs: 45000 }))
</script>

<template>
  <SlideRow :title="title" :more="`/discover/${id}`" :item-width="150">
    <template v-if="d.error.value"><ErrorBox :text="d.error.value" style="flex: 1 1 auto" @retry="d.reload" /></template>
    <template v-else-if="!d.data.value"><PosterCard v-for="i in 8" :key="i" skeleton /></template>
    <template v-else-if="!d.data.value.items?.length"><Empty text="没有内容" compact style="flex: 1 1 auto" /></template>
    <template v-else><MediaCard v-for="(m, i) in d.data.value.items" :key="`${m.type}${m.tmdbid}${m.title}`" :m="m" :rank="ranked ? i + 1 : undefined" /></template>
  </SlideRow>
</template>
