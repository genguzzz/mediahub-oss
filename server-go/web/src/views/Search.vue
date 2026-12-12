<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import PosterCard from '../components/PosterCard.vue'
import { useRoute, useRouter } from 'vue-router'
import { Magnet, SearchX, Search as SearchIc } from 'lucide-vue-next'
import MediaCard from '../components/MediaCard.vue'
import SlideRow from '../components/ui/SlideRow.vue'
import Img from '../components/ui/Img.vue'
import Empty from '../components/ui/Empty.vue'
import ErrorBox from '../components/ui/ErrorBox.vue'
import SearchInput from '../components/ui/SearchInput.vue'
import { api, errText, type MediaBrief, type Person } from '../api'
import { isAdmin } from '../store'

/** 搜索: TMDb works and people (/v1/media/search), plus the keyword resource search. */
const route = useRoute()
const router = useRouter()
const q = computed(() => String(route.query.q || ''))
const input = ref(q.value)
const data = ref<{ items: MediaBrief[]; people: Person[] } | null>(null)
const err = ref('')
const busy = ref(false)
async function load() {
  if (!q.value) { data.value = null; return }
  busy.value = true; err.value = ''
  try { data.value = await api(`/v1/media/search?q=${encodeURIComponent(q.value)}`) } catch (e) { err.value = errText(e) } finally { busy.value = false }
}
watch(q, v => { input.value = v; load() }, { immediate: true })
const go = () => { if (input.value.trim()) router.push({ query: { q: input.value.trim() } }) }
</script>

<template>
  <div class="page">
    <div class="page-head">
      <h1>搜索</h1>
      <span class="spacer"></span>
      <form class="row" @submit.prevent="go">
        <SearchInput v-model="input" placeholder="片名、演员" :shortcut="false" />
        <button class="btn primary" type="submit"><SearchIc :size="14" />搜索影视</button>
      </form>
      <RouterLink v-if="isAdmin()" class="btn" :to="`/resources${q ? `?kw=${encodeURIComponent(q)}` : ''}`"><Magnet :size="14" />按关键词搜索资源</RouterLink>
    </div>
    <Empty v-if="!q" :icon="SearchIc" text="输入片名后回车" hint="找到作品后，可以在作品页搜索资源、订阅或自动入库。" />
    <ErrorBox v-else-if="err" :text="err" @retry="load" />
    <div v-else-if="busy && !data" class="posters"><PosterCard v-for="i in 12" :key="i" skeleton /></div>
    <template v-else-if="data">
      <div class="section-t">作品<span class="aside muted tnum">{{ data.items?.length || 0 }} 个</span></div>
      <div v-if="data.items?.length" class="posters"><MediaCard v-for="m in data.items" :key="`${m.type}${m.tmdbid}`" :m="m" /></div>
      <Empty v-else :icon="SearchX" text="没有找到作品" compact />
      <SlideRow v-if="data.people?.length" title="人物" :item-width="104">
        <RouterLink v-for="p in data.people" :key="p.id" class="person" :to="`/person/${p.id}`">
          <Img :src="p.photo" ratio="1" class="av" :icon="false" :alt="p.name.slice(0, 1)" />
          <div class="small ellipsis">{{ p.name }}</div>
          <div class="xs muted ellipsis">{{ p.dept }}</div>
        </RouterLink>
      </SlideRow>
    </template>
  </div>
</template>

<style scoped>
.person { color:inherit;text-align: center; }
.av { width: 84px; border-radius: 50%; margin: 0 auto 6px; }
</style>
