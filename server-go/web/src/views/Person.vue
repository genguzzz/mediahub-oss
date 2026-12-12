<script setup lang="ts">
import { api, type Person, type MediaBrief } from '../api'
import PosterCard from '../components/PosterCard.vue'
import { useLoad } from '../composables/load'
import Img from '../components/ui/Img.vue'
import Empty from '../components/ui/Empty.vue'
import ErrorBox from '../components/ui/ErrorBox.vue'
import MediaCard from '../components/MediaCard.vue'

const props = defineProps<{ id: string }>()
const { data, error, reload } = useLoad(() => api<Person & { place: string; birthday: string; bio: string; works: MediaBrief[] }>(`/v1/tmdb/person/${encodeURIComponent(props.id)}`))
</script>
<template>
  <div class="page">
    <ErrorBox v-if="error" :text="error" @retry="reload" />
    <template v-else-if="!data">
      <div class="profile"><div class="skel" style="aspect-ratio: 2 / 3; border-radius: 16px"></div><div class="stack"><div class="skel" style="height: 34px; width: 40%"></div><div class="skel" style="height: 16px; width: 30%"></div><div class="skel" style="height: 80px"></div></div></div>
      <div class="skel" style="height: 24px; width: 120px"></div>
      <div class="posters"><PosterCard v-for="i in 12" :key="i" skeleton /></div>
    </template>
    <template v-else>
      <div class="profile">
        <Img :src="data.photo" ratio="2 / 3" :alt="data.name" />
        <div><h1>{{ data.name }}</h1><p class="muted">{{ [data.dept, data.birthday, data.place].filter(Boolean).join(' · ') }}</p>
          <p class="sub">{{ data.bio }}</p></div>
      </div>
      <h2>参与作品</h2>
      <div v-if="data.works?.length" class="posters">
        <MediaCard v-for="m in data.works" :key="m.type + String(m.tmdbid)" :m="m" />
      </div>
      <Empty v-else text="还没有作品信息" />
    </template>
  </div>
</template>
<style scoped>
.profile{display:grid;grid-template-columns:min(24vw,180px) 1fr;gap:24px;align-items:start;margin-bottom:18px}
.img{border-radius: 16px}
.sub{line-height:1.85;max-width:80ch}
</style>
