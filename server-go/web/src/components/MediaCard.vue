<script setup lang="ts">
import { computed } from 'vue'
import { useRouter } from 'vue-router'
import { Star, BookmarkPlus, BookmarkCheck, Search } from 'lucide-vue-next'
import PosterCard from './PosterCard.vue'
import CardAction from './CardAction.vue'
import type { MediaBrief } from '../api'
import { store, isAdmin } from '../store'
import { openMedia, resourcesLink, subscribe } from '../actions'
import { vote } from '../fmt'

/** A TMDb / Douban work: rating, 已入库 / 已订阅 badges, and subscribe / search on hover. */
const props = defineProps<{ m: MediaBrief; rank?: number; sub?: string }>()
const router = useRouter()
const subscribed = computed(() => (props.m.tmdbid ? store.subs.get(`${props.m.type}:${props.m.tmdbid}`) : undefined))
const subline = computed(() => props.sub ?? [props.m.type === 'tv' ? '剧集' : '电影', props.m.year].filter(Boolean).join(' · '))
const search = () => (props.m.tmdbid ? router.push(resourcesLink(props.m)) : router.push(`/resources?kw=${encodeURIComponent(props.m.title)}`))
</script>

<template>
  <PosterCard :src="m.poster" :title="m.title" :sub="subline" :rank="rank" @click="openMedia(router, m)">
    <template #tl><span v-if="m.vote" class="tag rate"><Star :size="10" fill="currentColor" />{{ vote(m.vote) }}</span></template>
    <template #tr>
      <span v-if="m.library" class="tag good solid-ok">已入库</span>
      <span v-else-if="subscribed" class="tag blue solid-blue">已订阅</span>
    </template>
    <template v-if="isAdmin()" #actions>
      <CardAction :icon="subscribed ? BookmarkCheck : BookmarkPlus" :on="!!subscribed" :label="subscribed ? '已订阅' : '订阅'" @click="subscribed ? router.push(`/subscribe?id=${subscribed.id}`) : subscribe(m)" />
      <CardAction :icon="Search" label="搜索资源" @click="search" />
    </template>
  </PosterCard>
</template>

<style scoped>
.rate { background: var(--media-chip); color: var(--gold); }
.solid-ok { background: var(--up); color: var(--on-solid); }
.solid-blue { background: var(--info); color: var(--on-solid); }
</style>
