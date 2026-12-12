<script setup lang="ts">
import { ref, watch } from 'vue'
import { FileSearch, Check, Search } from 'lucide-vue-next'
import Modal from './ui/Modal.vue'
import Img from './ui/Img.vue'
import Loading from './ui/Loading.vue'
import Select from './ui/Select.vue'
import { api, post, errText, type MediaBrief, type Resource, type SearchData } from '../api'
import { store, toast } from '../store'
import { size } from '../fmt'

/** 入库: pick the work (a smart search already knows it), preview the plan (dryRun), then confirm. */
const props = defineProps<{ r: Resource | null; data: SearchData | null; ctx: { tmdbid: number | null; type: string; season: string } }>()
const emit = defineEmits<{ close: [] }>()
const kind = ref('media')
const tmdbid = ref<number | ''>('')
const type = ref('tv')
const season = ref<number | ''>('')
const work = ref('')
const findQ = ref('')
const found = ref<MediaBrief[] | null>(null)
const findBusy = ref(false)
const findErr = ref('')
const plan = ref<any>(null)
const planBusy = ref(false)
const okBusy = ref(false)
const err = ref('')

watch(() => props.r, r => {
  if (!r) return
  const media = props.data?.media
  kind.value = 'media'
  tmdbid.value = media?.tmdbid ?? props.ctx.tmdbid ?? ''
  type.value = media?.type || props.ctx.type || 'tv'
  const s = props.data?.season ?? r.season ?? (props.ctx.season !== '' ? Number(props.ctx.season) : '')
  season.value = s == null ? '' : s
  work.value = media ? `${media.title} (${media.year})` : ''
  findQ.value = ''; found.value = null; plan.value = null; err.value = ''
})

async function find() {
  if (!findQ.value.trim()) return
  findBusy.value = true; findErr.value = ''
  try { found.value = ((await api(`/v1/media/search?q=${encodeURIComponent(findQ.value.trim())}`)).items || []).slice(0, 8) } catch (e) { findErr.value = errText(e) } finally { findBusy.value = false }
}
function pick(m: MediaBrief) {
  tmdbid.value = m.tmdbid ?? ''
  type.value = m.type
  work.value = `${m.title} (${m.year})`
  found.value = null
  plan.value = null
}
const body = (dryRun: boolean) => {
  const b: any = { kind: kind.value, magnet: props.r!.magnet, title: props.r!.title, type: type.value, dryRun }
  if (tmdbid.value !== '') b.tmdbid = Number(tmdbid.value)
  if (type.value === 'tv' && season.value !== '') b.season = Number(season.value)
  return b
}
const snapshot = () => props.r ? JSON.stringify(body(true)) : ''
watch(snapshot, () => { plan.value = null; err.value = '' }, { flush: 'sync' })
async function preview() {
  const requested = snapshot()
  err.value = ''
  if (kind.value === 'media' && tmdbid.value === '') { err.value = '影视入库需要先选定作品'; return }
  planBusy.value = true; plan.value = null
  try {
    const result = await post('/v1/ingest', body(true), { timeoutMs: 95000 })
    if (snapshot() === requested) plan.value = result
  } catch (e) { err.value = errText(e) } finally { planBusy.value = false }
}
async function submit() {
  if (!plan.value?.ok || okBusy.value || planBusy.value) return
  okBusy.value = true; err.value = ''
  try {
    const res = await post('/v1/ingest', body(false), { timeoutMs: 95000 })
    if (!res.ok) { plan.value = res; return }
    toast('已提交入库，可在入库任务里查看进度')
    emit('close')
  } catch (e) { err.value = errText(e) } finally { okBusy.value = false }
}
// Plan fields shown to people, in this order; internal ones (pick, ids used by the pipeline) stay hidden.
const META_LABEL: [string, string][] = [['title', '作品'], ['original_title', '原名'], ['year', '年份'], ['type', '类型'], ['season', '季'], ['ep_count', '集数'], ['tmdbid', 'TMDb'], ['save_path', '保存位置']]
const metaRows = (p: any) => {
  const m = p?.meta
  if (!m || typeof m !== 'object') return []
  return META_LABEL.filter(([k]) => m[k] != null && m[k] !== '' && typeof m[k] !== 'object').map(([k, label]) => [label, String(m[k])])
}
const kinds = () => [{ value: 'media', label: '影视' }, ...(store.adult ? [{ value: 'av', label: 'AV' }, { value: 'hentai', label: '里番' }] : [])]
</script>

<template>
  <Modal :open="!!r" title="入库" wide @close="emit('close')">
    <template v-if="r">
      <div class="res">
        <div class="t">{{ r.title }}</div>
        <div class="tags" style="margin-top: 6px">
          <span class="tag">{{ size(r.size) }}</span><span class="tag">做种 {{ r.seeders }}</span>
          <span v-if="r.source" class="tag">{{ r.source }}</span><span v-if="r.se" class="tag info">{{ r.se }}</span>
        </div>
      </div>
      <div class="form" style="margin-top: 16px">
        <label class="field"><span>类型</span><Select v-model="kind" :options="kinds()" /></label>
        <label class="field"><span>TMDb 编号</span><input v-model.number="tmdbid" type="number" @input="plan = null" /></label>
        <label class="field"><span>影视类型</span><Select v-model="type" :options="[{ value: 'tv', label: '剧集' }, { value: 'movie', label: '电影' }]" /></label>
        <label v-if="type === 'tv'" class="field"><span>季</span><input v-model.number="season" type="number" min="0" @input="plan = null" /></label>
      </div>
      <div class="work">
        <span v-if="work" class="small">作品：<b>{{ work }}</b></span>
        <span v-else class="small muted">还没有选定作品</span>
        <form class="row grow find" @submit.prevent="find">
          <input v-model="findQ" class="grow" placeholder="按片名查找作品" />
          <button class="btn" type="submit" :disabled="findBusy"><Search :size="14" />查找</button>
        </form>
      </div>
      <div v-if="findErr" class="err-t small">{{ findErr }}</div>
      <Loading v-else-if="findBusy" text="正在查找" />
      <div v-else-if="found" class="list found">
        <button v-for="m in found" :key="`${m.type}${m.tmdbid}`" class="li pick" @click="pick(m)">
          <Img :src="m.poster" ratio="2 / 3" style="width: 32px; flex: none; border-radius: var(--radius-xs)" />
          <span class="grow ellipsis">{{ m.title }} ({{ m.year }}) · {{ m.type === 'tv' ? '剧集' : '电影' }}</span>
        </button>
        <div v-if="!found.length" class="small muted" style="padding: 8px 0">没有找到</div>
      </div>

      <div v-if="err" class="err-t small" style="margin-top: 12px">{{ err }}</div>
      <div v-if="planBusy" class="plan" aria-busy="true"><div class="skel" style="height: 18px; width: 30%"></div><div class="skel" style="height: 120px; margin-top: 10px"></div></div>
      <div v-else-if="plan" class="plan" :class="{ bad: !plan.ok }">
        <div class="ph">{{ plan.ok ? '入库计划' : '未能入库' }}</div>
        <div v-if="plan.error" class="err-t small">{{ plan.error }}</div>
        <dl class="kv">
          <template v-if="plan.dir"><dt>目标目录</dt><dd class="mono">{{ plan.dir }}</dd></template>
          <template v-for="[k, v] in metaRows(plan)" :key="k"><dt>{{ k }}</dt><dd class="mono">{{ v }}</dd></template>
        </dl>
        <div v-for="w in plan.warnings || []" :key="w" class="warn-t small">{{ w }}</div>
      </div>
    </template>
    <template #foot>
      <button class="btn" @click="emit('close')">取消</button>
      <button class="btn" :disabled="planBusy || okBusy" @click="preview"><FileSearch :size="14" />预览入库</button>
      <button class="btn primary" :disabled="!plan?.ok || okBusy" @click="submit"><Check :size="14" />{{ okBusy ? '正在提交…' : '确认入库' }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.res { padding: 12px 14px; border-radius: 10px; background: var(--bg-2); }
.t { font-weight: 600; word-break: break-all; line-height: 1.5; }
.work { display: flex; align-items: center; flex-wrap: wrap; gap: 10px; margin-top: 14px; }
.find { min-width: min(100%, 300px); }
.found { margin-top: 6px; }
.pick { all: unset; box-sizing: border-box; display: flex; align-items: center; gap: 10px; padding: 6px 8px; border-radius: var(--radius-md); cursor: pointer; }
@media (hover: hover) { .pick:hover { background: var(--bg-2); } }
.plan { margin-top: 14px; padding: 12px 14px; border-radius: 10px; border: 1px solid var(--up); background: var(--up-bg); display: grid; gap: 8px; }
.plan.bad { border-color: var(--down); background: var(--down-bg); }
.ph { font-weight: 600; }
</style>
