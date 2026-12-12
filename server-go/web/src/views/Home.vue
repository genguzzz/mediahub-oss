<script setup lang="ts">
import { computed } from 'vue'
import { ChevronRight, Film, Tv, Library } from 'lucide-vue-next'
import { services, type EmbyBrief, type MediaBrief } from '../api'
import { store, isAdmin } from '../store'
import { useGet } from '../composables/load'
import Spotlight from '../components/Spotlight.vue'
import SlideRow from '../components/ui/SlideRow.vue'
import Empty from '../components/ui/Empty.vue'
import ErrorBox from '../components/ui/ErrorBox.vue'
import EmbyCard from '../components/EmbyCard.vue'
import MediaCard from '../components/MediaCard.vue'
import PosterCard from '../components/PosterCard.vue'

interface Row { id: string; name: string; items: EmbyBrief[]; error?: string }
const { data, loading, error, reload } = useGet<{ libraries: Row[]; resume: Row; next: Row }>(() => `/v1/emby/home?adult=${+store.adult}`, {}, { immediate: services?.emby })
const trends = useGet<{ items: MediaBrief[] }>(() => '/v1/discover/trending', {}, { immediate: services?.tmdb })
const fresh = computed(() => (data.value?.libraries || []).flatMap(row => row.items).sort((a,b) => (b.added || '').localeCompare(a.added || '')))
const warnings = computed(() => [data.value?.resume, data.value?.next, ...(data.value?.libraries || [])].map(row => row?.error).filter(Boolean))
</script>
<template>
  <div class="home">
  <Spotlight :library="fresh" :trends="trends.data.value?.items" :loading="loading && !data || trends.loading.value && !trends.data.value" />
  <div class="page shelves">
    <ErrorBox v-if="error || warnings.length" :text="error || warnings.join('、')" @retry="reload" />
    <SlideRow v-if="data?.resume.items.length" title="继续观看" more="/watch" :item-width="294">
      <EmbyCard v-for="it in data.resume.items" :key="it.id" :it="it" wide resume />
    </SlideRow>
    <SlideRow v-if="data?.next.items.length" title="接着追剧" :item-width="294">
      <EmbyCard v-for="it in data.next.items" :key="it.id" :it="it" wide resume />
    </SlideRow>
    <div v-if="data?.libraries.length" class="hscroll collections">
      <RouterLink v-for="l in data.libraries" :key="l.id" :to="'/library/' + l.id">
        <component :is="l.name.includes('电影') ? Film : Tv" :size="20" />{{ l.name }}<ChevronRight :size="16" />
      </RouterLink>
    </div>
    <template v-if="loading && !data">
      <SlideRow :item-width="294" skeleton><PosterCard v-for="i in 5" :key="i" skeleton wide /></SlideRow>
      <div class="hscroll collections" aria-hidden="true"><span v-for="i in 3" :key="i" class="skel"><Film :size="20" />&nbsp;</span></div>
      <SlideRow :item-width="182" skeleton><PosterCard v-for="i in 10" :key="i" skeleton /></SlideRow>
    </template>
    <div v-else-if="!services?.emby" class="panel start">
      <Library :size="28" /><div class="grow"><h2>连接 Emby</h2><p>服务器尚未配置 Emby。连接后，这里会显示最近入库和继续观看。</p></div>
      <RouterLink v-if="isAdmin()" to="/health" class="btn">检查连接</RouterLink>
    </div>
    <Empty v-else-if="data && !fresh.length && !warnings.length" text="还没有影片" hint="添加影片后，在 Emby 管理中扫描媒体库。"><RouterLink v-if="isAdmin()" to="/admin/libraries" class="btn">管理媒体库</RouterLink></Empty>
    <template v-for="row in data?.libraries" :key="row.id">
      <SlideRow v-if="row.items.length" :title="'最新入库 · ' + row.name" :more="'/library/' + row.id" :item-width="182">
        <EmbyCard v-for="it in row.items" :key="it.id" :it="it" />
      </SlideRow>
    </template>
    <SlideRow :class="{ lead: fresh.length < 4 }" v-if="trends.data.value?.items.length && (data || error || !services?.emby)" title="本周趋势" more="/discover/trending" :item-width="178">
      <MediaCard v-for="(m,i) in trends.data.value.items" :key="m.type + String(m.tmdbid)" :m="m" :rank="i+1" />
    </SlideRow>
    <ErrorBox v-if="trends.error.value" :text="trends.error.value" @retry="trends.reload" />
  </div>
  </div>
</template>
<style scoped>
.shelves{padding-top:12px;gap:28px}.lead{order:-1}
.collections{gap:14px}
.collections a,.start{display:flex;align-items:center;gap:14px}
.collections a{flex:0 0 auto;min-width:160px;border-radius: var(--radius-card);padding:16px 18px;color:var(--text-1);font-weight:650;background:linear-gradient(108deg,var(--bg-2),var(--bg-1));border:1px solid var(--line)}
.collections .skel{display:flex;flex:0 0 auto;min-width:160px;border-radius:var(--radius-card);padding:16px 18px;border:1px solid transparent}.collections .skel{color:transparent}.collections .skel svg{visibility:hidden}
.collections svg:first-child,.start svg{color:var(--accent-ink)}
.collections svg:last-child{margin-left:auto;color:var(--text-3)}
.collections a:hover{border-color:var(--accent)}
.start{padding:24px;flex-wrap:wrap}.start p{margin:5px 0 0;color:var(--text-2)}.start h2{font-size:17px}
@media(max-width:600px){.collections{gap:8px}.collections a,.collections .skel{min-width:106px;padding:11px;gap:7px}.shelves{gap:18px}.start{padding:16px}.start .grow{min-width:65%}}
</style>
