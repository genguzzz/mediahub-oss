<script setup lang="ts">
import { ref, watch } from 'vue'
import { Search } from 'lucide-vue-next'
import Modal from './ui/Modal.vue'
import Img from './ui/Img.vue'
import Loading from './ui/Loading.vue'
import Empty from './ui/Empty.vue'
import ErrorBox from './ui/ErrorBox.vue'
import { api, post, errText } from '../api'
import { attempt, confirm, toast } from '../store'

/** 识别: name, year and provider ids → Emby remote search → pick one → confirm → apply. */
const props = defineProps<{ item: { id: string; name: string } | null }>()
const emit = defineEmits<{ close: []; done: [] }>()
const info = ref<any>(null)
const loadErr = ref('')
const name = ref('')
const year = ref<number | ''>('')
const ids = ref<Record<string, string>>({})
const fields = ref<{ key: string; name: string }[]>([])
const results = ref<any[] | null>(null)
const searching = ref(false)
const searchErr = ref('')
const replaceImages = ref(true)
const applying = ref('')

async function load() {
  if (!props.item) return
  info.value = null; loadErr.value = ''; results.value = null; searchErr.value = ''
  try {
    const r = await api(`/v1/embyadmin/items/${props.item.id}/identify`)
    info.value = r
    name.value = r.item?.name || ''
    year.value = r.item?.year || ''
    fields.value = (r.fields || []).map((f: any) => ({ key: f.Key || f.Name, name: f.Name }))
    ids.value = Object.fromEntries(fields.value.map(f => [f.key, (r.item?.providers || {})[f.key] || '']))
  } catch (e) { loadErr.value = errText(e) }
}
watch(() => props.item, load)

async function search() {
  if (!props.item) return
  searching.value = true; searchErr.value = ''
  const providers: Record<string, string> = {}
  for (const [k, v] of Object.entries(ids.value)) if (v.trim()) providers[k] = v.trim()
  try {
    const r = await post(`/v1/embyadmin/items/${props.item.id}/identify/search`, { name: name.value.trim(), year: Number(year.value) || 0, providers }, { timeoutMs: 90000 })
    results.value = r.results || []
  } catch (e) { searchErr.value = errText(e) } finally { searching.value = false }
}
// Remote-search results carry the provider's own image URL; load it directly (no-referrer), not through /emby.
const thumb = (x: any) => (typeof x.ImageUrl === 'string' && /^https?:\/\//.test(x.ImageUrl) ? x.ImageUrl : '')
async function apply(x: any) {
  if (!props.item) return
  if (!(await confirm('应用识别结果', `把「${info.value?.item?.name}」识别为「${x.Name}${x.ProductionYear ? ` (${x.ProductionYear})` : ''}」？\n现有元数据会被替换。`, '应用', false))) return
  applying.value = x.Name
  const r = await attempt('未能应用', () => post(`/v1/embyadmin/items/${props.item!.id}/identify/apply`, { result: x, replaceImages: replaceImages.value }, { timeoutMs: 90000 }))
  applying.value = ''
  if (r === undefined) return
  toast('已应用，Emby 正在刷新')
  emit('done')
  emit('close')
}
</script>

<template>
  <Modal :open="!!item" :title="`识别：${item?.name || ''}`" wide @close="emit('close')">
    <ErrorBox v-if="loadErr" :text="loadErr" @retry="load" />
    <Loading v-else-if="!info" text="正在读取" />
    <template v-else>
      <form class="form" @submit.prevent="search">
        <label class="field"><span>名称</span><input v-model="name" /></label>
        <label class="field"><span>年份</span><input v-model.number="year" type="number" /></label>
        <label v-for="f in fields" :key="f.key" class="field"><span>{{ f.name }} 编号</span><input v-model="ids[f.key]" /></label>
      </form>
      <div class="row wrap" style="margin: 14px 0 6px">
        <button class="btn primary" :disabled="searching" @click="search"><Search :size="14" />{{ searching ? '正在搜索…' : '搜索' }}</button>
        <label class="check small"><input v-model="replaceImages" type="checkbox" />替换现有图片</label>
      </div>
      <ErrorBox v-if="searchErr" :text="searchErr" @retry="search" />
      <Loading v-else-if="searching" text="正在搜索" />
      <Empty v-else-if="results && !results.length" text="没有结果" hint="换个名称或填编号再试" compact />
      <div v-else-if="results" class="list">
        <div v-for="(x, i) in results" :key="i" class="li">
          <Img :src="thumb(x)" ratio="2 / 3" style="width: 54px; flex: none; border-radius: var(--radius-sm)" />
          <div class="grow">
            <div>{{ x.Name }}<span v-if="x.ProductionYear" class="muted"> ({{ x.ProductionYear }})</span></div>
            <div class="xs muted">{{ [x.SearchProviderName, Object.entries(x.ProviderIds || {}).map(([k, v]) => `${k}:${v}`).join(' ')].filter(Boolean).join(' · ') }}</div>
            <div v-if="x.Overview" class="xs muted clamp2">{{ x.Overview }}</div>
          </div>
          <button class="btn sm" :disabled="!!applying" @click="apply(x)">{{ applying === x.Name ? '正在应用…' : '选择' }}</button>
        </div>
      </div>
    </template>
  </Modal>
</template>
