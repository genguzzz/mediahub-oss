<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { ChevronDown, RotateCw, Ban, Trash2, Replace, RefreshCw, FolderOpen, ArrowDown, Clock, Timer } from 'lucide-vue-next'
import StepBar from './ui/StepBar.vue'
import Meter from './ui/Meter.vue'
import Select from './ui/Select.vue'
import Loading from './ui/Loading.vue'
import ErrorBox from './ui/ErrorBox.vue'
import Empty from './ui/Empty.vue'
import Modal from './ui/Modal.vue'
import Tabs from './ui/Tabs.vue'
import { api, post, errText, type Candidate, type Task, type TaskEvent } from '../api'
import { attempt, confirm, toast } from '../store'
import { size, speed, secs, ago, date } from '../fmt'

/** One ingest task: step bar, progress; expanded: actions, files, event timeline, other releases (reselect). */
const props = defineProps<{ t: Task; open: boolean }>()
const emit = defineEmits<{ toggle: []; changed: [] }>()
const isDone = computed(() => props.t.status === 'done' && !props.t.failed)
const pct = computed(() => (props.t.percent != null ? Math.round(props.t.percent) : null))

const tab = ref<'files' | 'events' | 'cands'>('files')
const events = ref<TaskEvent[] | null>(null)
const evErr = ref('')
const files = ref<any>(null)
const fErr = ref('')
const cands = ref<any>(null)
const cErr = ref('')
const cBusy = ref(false)
async function loadEvents() {
  evErr.value = ''
  try { events.value = ((await api(`/v1/pipeline/${props.t.hash}/events`)).events || []).slice(-120).reverse() } catch (e) { evErr.value = errText(e) }
}
async function loadFiles() {
  fErr.value = ''
  try { files.value = await api(`/v1/pipeline/${props.t.hash}/files`, { timeoutMs: 45000 }) } catch (e) { fErr.value = errText(e) }
}
async function loadCands() {
  cBusy.value = true; cErr.value = ''
  try { cands.value = await api(`/v1/pipeline/${props.t.hash}/candidates`, { timeoutMs: 95000 }) } catch (e) { cErr.value = errText(e) } finally { cBusy.value = false }
}
const refreshDetail = () => { loadEvents(); loadFiles() }
watch(() => props.open, o => { if (o && !events.value && !files.value) refreshDetail() }, { immediate: true })
watch(tab, t => { if (t === 'cands' && !cands.value && !cBusy.value) loadCands() })

const retryMode = ref('strm')
const busy = ref('')
async function retry() {
  busy.value = 'retry'
  const r = await attempt('未能重试', () => post(`/v1/pipeline/${props.t.hash}/retry`, { mode: retryMode.value }))
  busy.value = ''
  if (r) { toast(r.ok === false ? `未能重试：${r.error || ''}` : '已重试', r.ok === false); emit('changed') }
}
async function cancel() {
  if (!(await confirm('取消任务', `取消「${props.t.title || props.t.name}」的下载？`, '取消任务'))) return
  busy.value = 'cancel'
  const r = await attempt('未能取消', () => post(`/v1/pipeline/${props.t.hash}/cancel`, {}, { timeoutMs: 65000 }))
  busy.value = ''
  if (r !== undefined) { toast('已取消'); emit('changed') }
}
const delOpen = ref(false)
async function del(withFiles: boolean) {
  busy.value = withFiles ? 'delf' : 'del'
  const r = await attempt('未能删除', async () => {
    const x = await post(`/v1/pipeline/${props.t.hash}/delete`, { files: withFiles }, { timeoutMs: 130000 })
    if (x.ok === false) throw new Error(x.error || '原因不明')
    return x
  })
  busy.value = ''
  if (r) { toast('已删除'); delOpen.value = false; emit('changed') }
}

const swap = ref<Candidate | null>(null)
const swapBuffer = ref(false)
async function reselect() {
  const c = swap.value
  if (!c) return
  busy.value = 'swap'
  const r = await attempt('未能换资源', async () => {
    const x = await post(`/v1/pipeline/${props.t.hash}/reselect`, { magnet: c.magnet, title: c.title, buffer: swapBuffer.value }, { timeoutMs: 125000 })
    if (!x.ok) throw new Error(x.error || '原因不明')
    return x
  })
  busy.value = ''
  if (r) { toast(r.warning ? `已换资源：${r.warning}` : '已换资源'); swap.value = null; emit('changed') }
}
const lvl = (l: string) => (l === 'error' ? 'bad' : l === 'warn' ? 'warn' : l === 'notice' ? 'info' : '')
</script>

<template>
  <article class="tk panel" :class="{ open, failed: t.failed }">
    <button class="tk-h" :aria-expanded="open" @click="emit('toggle')">
      <div class="grow">
        <div class="row t">
          <b class="ellipsis">{{ t.title || t.name }}</b>
          <span v-if="t.year" class="muted">({{ t.year }})</span>
          <span v-if="t.season != null" class="tag">第 {{ t.season }} 季</span>
          <span v-if="t.episodes?.length" class="tag">第 {{ t.episodes.join(',') }} 集</span>
        </div>
        <div class="meta">
          <span v-if="t.stage" class="sub">{{ t.stage }}</span>
          <span v-if="t.source" class="tag">{{ t.source }}</span>
          <span v-if="t.size"><FolderOpen :size="12" />{{ size(t.size) }}</span>
          <span v-if="t.rate" class="ok-t"><ArrowDown :size="12" />{{ speed(t.rate) }}</span>
          <span v-if="t.eta"><Timer :size="12" />剩余 {{ secs(t.eta) }}</span>
          <span><Clock :size="12" />{{ ago(t.added) }}</span>
        </div>
      </div>
      <span v-if="t.failed" class="tag bad">失败</span>
      <span v-else-if="isDone" class="tag good">已完成</span>
      <span v-else-if="pct != null" class="tag info tnum">{{ pct }}%</span>
      <span v-else class="tag">{{ t.status }}</span>
      <ChevronDown :size="16" class="chev" />
    </button>
    <StepBar :steps="t.steps" />
    <Meter v-if="pct != null && !isDone" :value="pct" :max="100" :height="4" :tone="t.failed ? 'bad' : ''" />
    <div v-if="t.stalled" class="xs warn-t">下载停滞（{{ ago(t.stalled) }}标记）{{ t.bufferAt ? `，${date(t.bufferAt)} 后改用 NAS 缓冲` : '' }}</div>

    <div v-if="open" class="detail">
      <div class="acts">
        <Select v-model="retryMode" size="sm" :options="[{ value: 'strm', label: '重新生成 strm' }, { value: 'buffer', label: '改用 NAS 缓冲' }, { value: 'offline', label: '重新提交 115 离线' }]" aria-label="重试方式" />
        <button class="btn sm" :disabled="!!busy" @click="retry"><RotateCw :size="13" />重试</button>
        <button class="btn sm" @click="tab = 'cands'"><Replace :size="13" />换资源</button>
        <button v-if="!isDone && !t.failed" class="btn sm danger" :disabled="!!busy" @click="cancel"><Ban :size="13" />取消</button>
        <button class="btn sm danger" @click="delOpen = true"><Trash2 :size="13" />删除</button>
        <span class="spacer" style="flex: 1"></span>
        <button class="btn sm ghost" @click="refreshDetail"><RefreshCw :size="13" />刷新详情</button>
      </div>
      <div v-if="t.dir" class="mono muted">{{ t.dir }}</div>
      <Tabs v-model="tab" :items="[{ value: 'files', label: '文件' }, { value: 'events', label: '日志', count: events?.length }, { value: 'cands', label: '其他资源' }]" />

      <template v-if="tab === 'files'">
        <ErrorBox v-if="fErr" :text="fErr" @retry="loadFiles" />
        <Loading v-else-if="!files" text="正在读取文件" />
        <template v-else>
          <div v-if="files.error" class="err-t small">{{ files.error }}</div>
          <div v-if="files.note" class="xs muted">{{ files.note }}</div>
          <div v-if="files.offline" class="small">115 离线：{{ files.offline.percent }}%，{{ size(files.offline.size) }}，{{ files.offline.peers }} 个来源，{{ speed(files.offline.rate) }}</div>
          <div v-if="files.qb" class="small">qBittorrent：{{ files.qb.state }}，做种 {{ files.qb.seeds }}/{{ files.qb.swarmSeeds }}，{{ speed(files.qb.rate) }}</div>
          <div v-if="files.files?.length" class="list">
            <div v-for="f in files.files" :key="f.name" class="li small">
              <span class="grow ellipsis" :title="f.name">{{ f.name }}</span>
              <span class="muted tnum">{{ size(f.size) }}</span>
              <span class="tnum" style="width: 44px; text-align: right">{{ Math.round((f.progress || 0) * 100) }}%</span>
              <span v-if="f.uploaded" class="tag good">已上传</span>
            </div>
          </div>
          <Empty v-else-if="!files.error" text="没有文件信息" compact />
        </template>
      </template>

      <template v-else-if="tab === 'events'">
        <ErrorBox v-if="evErr" :text="evErr" @retry="loadEvents" />
        <Loading v-else-if="!events" text="正在读取日志" />
        <ol v-else-if="events.length" class="tl">
          <li v-for="(e, i) in events" :key="i" :class="lvl(e.level)">
            <span class="tdot"></span>
            <div class="grow">
              <div class="xs muted"><span class="tnum">{{ date(e.at).slice(5) }}</span> · {{ e.step }}<span v-if="e.level !== 'info'" class="tag" :class="lvl(e.level)" style="margin-left: 6px">{{ e.level }}</span></div>
              <div class="small msg">{{ e.msg }}</div>
            </div>
          </li>
        </ol>
        <Empty v-else text="没有日志" compact />
      </template>

      <template v-else>
        <ErrorBox v-if="cErr" :text="cErr" @retry="loadCands" />
        <Loading v-else-if="cBusy" text="正在搜索其他资源" />
        <template v-else-if="cands">
          <div v-if="cands.ok === false" class="err-t small">{{ cands.error || '未能读取' }}</div>
          <Empty v-else-if="!(cands.results || []).length" text="没有其他资源" compact />
          <div v-else class="table-scroll">
            <table>
              <thead><tr><th>标题</th><th class="num">大小</th><th class="num">做种</th><th class="num">评分</th><th></th></tr></thead>
              <tbody>
                <tr v-for="c in cands.results" :key="c.id || c.title" :class="{ dim: c.blacklisted }">
                  <td style="white-space: normal; min-width: 280px; word-break: break-all">
                    <span v-if="c.recommended" class="tag solid" style="margin-right: 4px">推荐</span><span v-if="c.current" class="tag info" style="margin-right: 4px">当前</span>{{ c.title }}
                    <div v-if="c.blacklisted" class="xs err-t">已拉黑：{{ c.blacklisted }}</div>
                  </td>
                  <td class="num">{{ size(c.size) }}</td><td class="num">{{ c.seeders }}</td><td class="num">{{ c.score ?? '' }}</td>
                  <td><button v-if="!c.current && !c.blacklisted" class="btn sm" @click="swap = c; swapBuffer = false">换成这个</button></td>
                </tr>
              </tbody>
            </table>
          </div>
        </template>
      </template>
    </div>

    <Modal :open="delOpen" :title="`删除任务「${t.title || t.name}」`" narrow @close="delOpen = false">
      <p class="sub" style="margin: 0; line-height: 1.7">仅删除记录会保留已下载的文件；连同文件会删除 115 上的文件、strm 和缓冲。正在下载的任务会先停止。</p>
      <template #foot>
        <button class="btn" @click="delOpen = false">取消</button>
        <button class="btn danger" :disabled="!!busy" @click="del(false)">仅删除记录</button>
        <button class="btn danger solid" :disabled="!!busy" @click="del(true)">连同文件删除</button>
      </template>
    </Modal>
    <Modal :open="!!swap" title="换资源" narrow @close="swap = null">
      <div class="stack" style="gap: 10px">
        <div class="sub small">取消并拉黑当前资源，改为下载：</div>
        <div style="word-break: break-all; font-weight: 500">{{ swap?.title }}</div>
        <label class="check small"><input v-model="swapBuffer" type="checkbox" />直接用 NAS 缓冲下载</label>
      </div>
      <template #foot>
        <button class="btn" @click="swap = null">取消</button>
        <button class="btn danger solid" :disabled="busy === 'swap'" @click="reselect">{{ busy === 'swap' ? '正在换…' : '换资源' }}</button>
      </template>
    </Modal>
  </article>
</template>

<style scoped>
.tk { display: grid; gap: 12px; }
.tk.failed { border-color: color-mix(in srgb, var(--down) 35%, var(--line)); }
.tk-h { all: unset; display: flex; align-items: center; gap: 10px; cursor: pointer; min-width: 0; }
.t { gap: 6px; }
.t b { font-weight: 600; font-size: var(--fs-lg); }
.meta { display: flex; flex-wrap: wrap; align-items: center; gap: 4px 12px; margin-top: 4px; font-size: var(--fs-xs); color: var(--text-3); }
.meta > span { display: inline-flex; align-items: center; gap: 4px; }
.chev { color: var(--text-3); transition: transform .15s; flex: none; }
.open .chev { transform: rotate(180deg); }
.detail { display: grid; gap: 12px; padding-top: 12px; border-top: 1px solid var(--line); }
.acts { display: flex; flex-wrap: wrap; gap: 6px; align-items: center; }
.tl { list-style: none; margin: 0; padding: 0; max-height: 420px; overflow: auto; }
.tl li { position: relative; display: flex; gap: 12px; padding: 0 0 12px 2px; }
.tl li:not(:last-child)::before { content: ''; position: absolute; left: 6px; top: 14px; bottom: 0; width: 1px; background: var(--line-2); }
.tdot { width: 9px; height: 9px; border-radius: 50%; background: var(--text-4); margin-top: 5px; flex: none; }
.tl li.bad .tdot { background: var(--down); } .tl li.warn .tdot { background: var(--warn); } .tl li.info .tdot { background: var(--accent); }
.msg { word-break: break-all; white-space: pre-wrap; }
.tl li.bad .msg { color: var(--down); }
</style>
