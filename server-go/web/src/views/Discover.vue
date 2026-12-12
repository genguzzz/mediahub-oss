<script setup lang="ts">
import { computed } from 'vue'
import PosterCard from '../components/PosterCard.vue'
import SlideRow from '../components/ui/SlideRow.vue'
import { useRoute, useRouter } from 'vue-router'
import { Compass } from 'lucide-vue-next'
import DiscoverRow from '../components/DiscoverRow.vue'
import ErrorBox from '../components/ui/ErrorBox.vue'
import Tabs from '../components/ui/Tabs.vue'
import Empty from '../components/ui/Empty.vue'
import { services } from '../api'
import { useGet } from '../composables/load'
import { pageKey } from '../nav'

/** 推荐: /v1/discover sections grouped into tabs, one slide row per section. */
const route = useRoute()
const router = useRouter()
const GROUP_NAME: Record<string, string> = { tmdb: 'TMDb', douban: '豆瓣', bangumi: 'Bangumi' }
const d = useGet<{ sections: { id: string; title: string; group?: string; ranked?: boolean }[] }>(() => '/v1/discover')
const qg = pageKey(() => String(route.query.g || '')) // the tab, kept while the page is hidden
const groups = computed(() => [...new Set((d.data.value?.sections || []).map(s => s.group || '其他'))])
const g = computed({
  get: () => qg.value || groups.value[0] || '',
  set: v => router.replace({ query: { g: v } }),
})
const sections = computed(() => (d.data.value?.sections || []).filter(s => (s.group || '其他') === g.value))
</script>

<template>
  <div class="page">
    <div class="page-head">
      <h1>发现</h1>
      <span class="spacer"></span>
      <RouterLink to="/explore" class="btn"><Compass :size="14" />按类型探索</RouterLink>
    </div>
    <Empty v-if="!services?.tmdb" :icon="Compass" text="尚未连接 TMDb" hint="服务器配置 TMDb 后，可浏览趋势、电影、剧集和动画榜单。">
      <RouterLink to="/health" class="btn">检查连接</RouterLink>
    </Empty>
    <ErrorBox v-else-if="d.error.value"  :text="d.error.value" @retry="d.reload" />
    <template v-else-if="d.data.value">
      <Tabs v-if="groups.length > 1" v-model="g" :items="groups.map(x => ({ value: x, label: GROUP_NAME[x] || x }))" />
      <div class="rows">
        <DiscoverRow v-for="s in sections" :key="s.id" :id="s.id" :title="s.title" :ranked="s.ranked" />
      </div>
    </template>
    <div v-else class="rows"><SlideRow v-for="i in 3" :key="i" :item-width="150" skeleton><PosterCard v-for="j in 8" :key="j" skeleton /></SlideRow></div>
  </div>
</template>

<style scoped>.rows { display: grid; gap: 28px; grid-template-columns: minmax(0, 1fr); }</style>
