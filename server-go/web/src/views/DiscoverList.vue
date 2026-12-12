<script setup lang="ts">
import { onMounted, ref } from 'vue'
import PosterCard from '../components/PosterCard.vue'
import { useRouter } from 'vue-router'
import { ArrowLeft } from 'lucide-vue-next'
import MediaCard from '../components/MediaCard.vue'
import Empty from '../components/ui/Empty.vue'
import ErrorBox from '../components/ui/ErrorBox.vue'
import { api, errText, type MediaBrief } from '../api'

/** One discover section as a grid, 加载更多 up to 20 pages. */
const props = defineProps<{ id: string }>()
const router = useRouter()
const title = ref('榜单')
const ranked = ref(false)
const items = ref<MediaBrief[]>([])
const page = ref(0)
const busy = ref(false)
const err = ref('')
const done = ref(false)
async function more() {
  busy.value = true; err.value = ''
  try {
    const r = await api(`/v1/discover/${encodeURIComponent(props.id)}?page=${page.value + 1}`, { timeoutMs: 45000 })
    page.value++
    title.value = r.title || '榜单'
    ranked.value = !!r.ranked
    items.value.push(...(r.items || []))
    done.value = !(r.items || []).length || page.value >= 20
  } catch (e) { err.value = errText(e) } finally { busy.value = false }
}
onMounted(more)
</script>

<template>
  <div class="page">
    <div class="page-head">
      <button class="btn ghost icon" aria-label="返回" @click="router.back()"><ArrowLeft :size="16" /></button>
      <h1>{{ title }}</h1>
    </div>
    <div v-if="items.length" class="posters"><MediaCard v-for="(m, i) in items" :key="`${i}${m.tmdbid}`" :m="m" :rank="ranked ? i + 1 : undefined" /></div>
    <ErrorBox v-if="err" :text="err" @retry="more" />
    <div v-else-if="busy" class="posters"><PosterCard v-for="i in 12" :key="i" skeleton /></div>
    <Empty v-else-if="!items.length" text="没有内容" />
    <div v-if="items.length && !done && !busy && !err" style="text-align: center"><button class="btn" @click="more">加载更多</button></div>
  </div>
</template>
