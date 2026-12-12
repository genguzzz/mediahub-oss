<script setup lang="ts">
import { ref, watch } from 'vue'
import PosterCard from '../components/PosterCard.vue'
import { History } from 'lucide-vue-next'
import { api, type EmbyBrief } from '../api'
import { useLoad } from '../composables/load'
import { store } from '../store'
import EmbyCard from '../components/EmbyCard.vue'
import Empty from '../components/ui/Empty.vue'
import ErrorBox from '../components/ui/ErrorBox.vue'
import Tabs from '../components/ui/Tabs.vue'

const mode = ref('recent')
const { data, loading, error, reload } = useLoad(() => api<{ items: EmbyBrief[] }>(`/v1/emby/played?kind=${mode.value}&limit=100&adult=${+store.adult}`))
watch(mode, () => { data.value = null; reload() })
</script>
<template>
  <div class="page">
    <div class="page-head"><h1>观看记录</h1></div>
    <Tabs v-model="mode" :items="[{ value: 'recent', label: '最近观看' }, { value: 'resume', label: '继续观看' }, { value: 'played', label: '已看完' }]" />
    <div v-if="loading" class="posters wide"><PosterCard v-for="i in 8" :key="i" skeleton wide /></div>
    <ErrorBox v-else-if="error" :text="error" @retry="reload" />
    <div v-else-if="data?.items.length" class="posters wide">
      <EmbyCard v-for="it in data.items" :key="it.id" :it="it" wide resume />
    </div>
    <Empty v-else :icon="History" text="还没有观看记录" hint="使用 Emby 账号播放后，观看进度会显示在这里。"><RouterLink class="btn" to="/library">浏览媒体库</RouterLink></Empty>
  </div>
</template>
