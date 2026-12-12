<script setup lang="ts">
import { computed, onActivated, onDeactivated, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { DropdownMenuRoot, DropdownMenuTrigger, DropdownMenuPortal, DropdownMenuContent, DropdownMenuItem } from 'reka-ui'
import { Cloud, HardDriveDownload, ArrowLeftRight, MoreVertical, Pause, Play, Trash2, CheckCheck, Megaphone, ArrowDown, ArrowUp, ListChecks } from 'lucide-vue-next'
import Segmented from '../components/ui/Segmented.vue'
import Meter from '../components/ui/Meter.vue'
import Empty from '../components/ui/Empty.vue'
import ErrorBox from '../components/ui/ErrorBox.vue'
import { api, post, errText, services, type OfflineTask, type OlTask, type QbTorrent } from '../api'
import { attempt, confirm, toast } from '../store'
import { ago, pct, secs, size, speed } from '../fmt'

/** 下载器: 115 offline (every 15 s), NAS qBittorrent (5 s) and OpenList tasks (10 s); only the visible tab refreshes. */
const route = useRoute()
const router = useRouter()
type Tab = '115' | 'qb' | 'openlist'
const ready: Record<Tab, boolean> = { '115': !!services?.offline, qb: !!services?.qb, openlist: !!services?.openlist }
const NAME: Record<Tab, string> = { '115': '115', qb: 'qBittorrent', openlist: 'OpenList' }
// Without ?t= open the first downloader the server has configured.
const firstReady: Tab = (['115', 'qb', 'openlist'] as Tab[]).find(t => ready[t]) || '115'
const tab = computed<Tab>({ get: () => (['115', 'qb', 'openlist'].includes(String(route.query.t)) ? route.query.t as Tab : firstReady), set: v => router.replace({ query: { t: v } }) })

// generic loader for the visible tab
const data = ref<any>(null)
const err = ref('')
const stale = ref('')
const qbFilter = ref('all')
let alive = true
let timer: number | undefined
let seq = 0
const every: Record<Tab, number> = { '115': 15000, qb: 5000, openlist: 10000 }
const url = () => (tab.value === '115' ? '/v1/offline' : tab.value === 'qb' ? `/v1/qb?filter=${qbFilter.value}` : '/v1/openlist')
async function load() {
  if (!ready[tab.value]) return
  const my = ++seq
  try {
    const r = await api(url(), { timeoutMs: 45000 })
    if (my !== seq) return
    data.value = r; err.value = ''; stale.value = ''
  } catch (e) { if (my !== seq) return; if (data.value) stale.value = errText(e); else err.value = errText(e) }
}
function schedule() {
  if (!alive) return
  clearTimeout(timer)
  timer = window.setTimeout(async () => { if (!document.hidden) await load(); schedule() }, every[tab.value])
}
function reset() { data.value = null; err.value = ''; stale.value = ''; load(); schedule() }
watch([tab, qbFilter], reset)
onMounted(reset)
onUnmounted(() => { alive = false; clearTimeout(timer); seq++ })
// kept alive inside 管理: stop polling while another tab shows, refresh quietly (no skeleton) on return
let shown = true
onDeactivated(() => { shown = false; clearTimeout(timer) })
onActivated(() => { if (shown) return; shown = true; load(); schedule() })

// 115
const C115: Record<number, [string, string]> = { 0: ['等待中', ''], 1: ['下载中', 'info'], 2: ['已完成', 'good'], [-1]: ['失败', 'bad'] }
const offFilter = ref<'active' | 'done' | 'failed' | 'all'>('active')
const offMatch = (t: OfflineTask, f: string) => (f === 'all' ? true : f === 'active' ? t.status === 0 || t.status === 1 : f === 'done' ? t.status === 2 : t.status === -1)
const offList = computed<OfflineTask[]>(() => (tab.value === '115' ? (data.value?.tasks || []).filter((t: OfflineTask) => offMatch(t, offFilter.value)) : []))
const offCount = (f: string) => (data.value?.tasks || []).filter((t: OfflineTask) => offMatch(t, f)).length
async function delOffline(t: OfflineTask) {
  if (!(await confirm('删除 115 离线任务', `${t.name}\n\n只删任务记录，已下到 115 的文件保留。要连文件一起删，请在入库任务里取消对应任务。`, '删除'))) return
  const r = await attempt('未能删除', () => post('/v1/offline/delete', { hashes: [t.hash] }))
  if (r !== undefined) { toast('已删除任务'); load() }
}

// qB
const QB_STATE: Record<string, string> = {
  downloading: '下载中', stalledDL: '等待做种者', metaDL: '获取元数据', forcedDL: '强制下载', queuedDL: '排队',
  uploading: '做种', stalledUP: '做种（空闲）', queuedUP: '排队做种', forcedUP: '强制做种',
  pausedDL: '已暂停', stoppedDL: '已暂停', pausedUP: '已完成', stoppedUP: '已完成',
  checkingDL: '校验中', checkingUP: '校验中', checkingResumeData: '校验中', moving: '移动中', missingFiles: '文件丢失', error: '出错',
}
const qbTone = (t: QbTorrent) => (t.state === 'error' || t.state === 'missingFiles' ? 'bad' : t.progress >= 1 ? 'good' : /paused|stopped/.test(t.state) ? '' : 'info')
async function qbAction(t: QbTorrent, action: string, label: string, deleteFiles = false) {
  if (action === 'delete' && !(await confirm(deleteFiles ? '删除任务和文件' : '删除任务', deleteFiles ? 'NAS 上已下载的文件会一起删除，无法恢复。' : '文件保留在 NAS 上。', '删除'))) return
  const r = await attempt('操作失败', async () => {
    const x = await post('/v1/qb/action', { hashes: [t.hash], action, deleteFiles })
    if (!x.ok) throw new Error('qBittorrent 拒绝了操作')
    return x
  })
  if (r) { toast(label); setTimeout(load, 1200) }
}

// OpenList
const OL_KIND: Record<string, string> = { copy: '复制（NAS 缓冲 → 115 等）', upload: '上传', offline_download: '离线下载', offline_download_transfer: '离线下载转存' }
const olDone = ref(false)
const olKinds = computed(() => (tab.value === 'openlist' && data.value ? Object.keys(OL_KIND).filter(k => data.value[k]) : []))
const olList = (k: string): OlTask[] => [...((olDone.value ? data.value?.[k]?.done : data.value?.[k]?.undone) || [])].reverse()
const olEmpty = computed(() => olKinds.value.every(k => !olList(k).length))
</script>

<template>
  <div class="page">
    <div class="page-head">
      <h1>下载器</h1>
      <span class="spacer"></span>
      <Segmented v-model="tab" :options="[{ value: '115', label: '115 离线', icon: Cloud }, { value: 'qb', label: 'qBittorrent', icon: HardDriveDownload }, { value: 'openlist', label: 'OpenList', icon: ArrowLeftRight }]" aria-label="下载器" />
    </div>

    <Empty v-if="!ready[tab]" :icon="HardDriveDownload" :text="`服务器没有配置 ${NAME[tab]}`" hint="配置后重启服务即可在这里查看任务。">
      <RouterLink to="/health" class="btn">查看连接状态</RouterLink>
    </Empty>
    <!-- 115 -->
    <template v-else-if="tab === '115'">
      <div class="fbar">
        <button v-for="f in (['active', 'done', 'failed', 'all'] as const)" :key="f" class="fchip" :data-state="offFilter === f ? 'on' : 'off'" @click="offFilter = f">
          {{ { active: '进行中', done: '已完成', failed: '失败', all: '全部' }[f] }}<span v-if="data" class="fc-n">{{ offCount(f) }}</span>
        </button>
      </div>
      <ErrorBox v-if="err" :text="err" @retry="reset" />
      <ErrorBox v-if="stale" :text="stale" stale />
      <div v-if="!data && !err" class="dgrid"><div v-for="i in 4" :key="i" class="skel" style="height: 110px"></div></div>
      <Empty v-else-if="data && !offList.length" :icon="Cloud" text="没有这类 115 离线任务" />
      <div v-else class="dgrid">
        <article v-for="t in offList" :key="t.hash" class="panel dc">
          <div class="row" style="align-items: flex-start">
            <div class="grow t clamp2" :title="t.name">{{ t.name }}</div>
            <button class="btn ghost icon sm" aria-label="删除任务" @click="delOffline(t)"><Trash2 :size="14" /></button>
          </div>
          <div class="tags">
            <span class="tag" :class="C115[t.status]?.[1]">{{ C115[t.status]?.[0] || t.status }}</span>
            <RouterLink v-if="t.ours" :to="`/tasks?hash=${t.hash}`" class="tag info"><ListChecks :size="10" />入库任务</RouterLink>
          </div>
          <Meter v-if="t.status !== 2" :value="t.percent || 0" :max="100" :height="5" :tone="t.status === -1 ? 'bad' : ''" />
          <div class="meta">
            <span class="tnum">{{ pct(t.percent) }}</span><span>{{ t.size ? size(t.size) : '大小未知' }}</span>
            <span v-if="t.rate" class="ok-t"><ArrowDown :size="11" />{{ speed(t.rate) }}</span>
            <span v-if="t.status === 1">{{ t.peers ?? 0 }} 个 peer</span><span>添加于 {{ ago(t.added) }}</span>
          </div>
          <div v-if="t.dir" class="xs muted mono ellipsis">{{ t.dir }}</div>
        </article>
      </div>
    </template>

    <!-- qB -->
    <template v-else-if="tab === 'qb'">
      <div class="fbar">
        <button v-for="f in (['all', 'downloading', 'completed', 'paused', 'errored'] as const)" :key="f" class="fchip" :data-state="qbFilter === f ? 'on' : 'off'" @click="qbFilter = f">
          {{ { all: '全部', downloading: '下载中', completed: '已完成', paused: '已暂停', errored: '出错' }[f] }}
        </button>
        <span class="spacer" style="flex: 1"></span>
        <span v-if="data?.transfer" class="small sub row"><ArrowDown :size="13" class="ok-t" />{{ speed(data.transfer.dl_info_speed) }}<ArrowUp :size="13" class="warn-t" style="margin-left: 8px" />{{ speed(data.transfer.up_info_speed) }}</span>
      </div>
      <ErrorBox v-if="err" :text="err" @retry="reset" />
      <ErrorBox v-if="stale" :text="stale" stale />
      <div v-if="!data && !err" class="dgrid"><div v-for="i in 4" :key="i" class="skel" style="height: 110px"></div></div>
      <Empty v-else-if="data && !(data.torrents || []).length" :icon="HardDriveDownload" text="没有任务" hint="入库缓冲使用分类 mp115buffer。" />
      <div v-else-if="data" class="dgrid">
        <article v-for="t in data.torrents as QbTorrent[]" :key="t.hash" class="panel dc">
          <div class="row" style="align-items: flex-start">
            <div class="grow t clamp2" :title="t.name">{{ t.name }}</div>
            <DropdownMenuRoot>
              <DropdownMenuTrigger class="btn ghost icon sm" aria-label="操作"><MoreVertical :size="15" /></DropdownMenuTrigger>
              <DropdownMenuPortal>
                <DropdownMenuContent class="pop" align="end" :side-offset="4">
                  <DropdownMenuItem v-if="/^(paused|stopped)/.test(t.state)" class="pop-i" @select="qbAction(t, 'resume', '已继续')"><Play :size="15" />继续</DropdownMenuItem>
                  <DropdownMenuItem v-else class="pop-i" @select="qbAction(t, 'pause', '已暂停')"><Pause :size="15" />暂停</DropdownMenuItem>
                  <DropdownMenuItem class="pop-i" @select="qbAction(t, 'recheck', '已开始校验')"><CheckCheck :size="15" />重新校验</DropdownMenuItem>
                  <DropdownMenuItem class="pop-i" @select="qbAction(t, 'reannounce', '已重新汇报')"><Megaphone :size="15" />重新汇报</DropdownMenuItem>
                  <div class="pop-sep"></div>
                  <DropdownMenuItem class="pop-i danger" @select="qbAction(t, 'delete', '已删除任务')"><Trash2 :size="15" />删除任务（保留文件）</DropdownMenuItem>
                  <DropdownMenuItem class="pop-i danger" @select="qbAction(t, 'delete', '已删除任务和文件', true)"><Trash2 :size="15" />删除任务和文件</DropdownMenuItem>
                </DropdownMenuContent>
              </DropdownMenuPortal>
            </DropdownMenuRoot>
          </div>
          <div class="tags"><span class="tag" :class="qbTone(t)">{{ QB_STATE[t.state] || t.state }}</span><span v-if="t.category" class="tag">{{ t.category }}</span></div>
          <Meter v-if="t.progress < 1" :value="t.progress * 100" :max="100" :height="5" />
          <div class="meta">
            <span class="tnum">{{ pct(t.progress * 100) }}</span><span>{{ size(t.total_size || t.size) }}</span>
            <span v-if="t.dlspeed" class="ok-t"><ArrowDown :size="11" />{{ speed(t.dlspeed) }}</span>
            <span v-if="t.upspeed" class="warn-t"><ArrowUp :size="11" />{{ speed(t.upspeed) }}</span>
            <span v-if="t.eta > 0 && t.eta < 8640000">剩余 {{ secs(t.eta) }}</span>
            <span>{{ t.num_seeds }} 做种</span><span>{{ ago(t.added_on) }}</span>
          </div>
          <div class="xs muted mono ellipsis" :title="t.save_path">{{ t.save_path }}</div>
        </article>
      </div>
    </template>

    <!-- OpenList -->
    <template v-else>
      <div class="fbar">
        <button class="fchip" :data-state="!olDone ? 'on' : 'off'" @click="olDone = false">未完成</button>
        <button class="fchip" :data-state="olDone ? 'on' : 'off'" @click="olDone = true">最近完成</button>
        <span class="xs muted" style="margin-left: 8px">入库流水线用 OpenList 把 NAS 缓冲的文件复制到 115。</span>
      </div>
      <ErrorBox v-if="err" :text="err" @retry="reset" />
      <ErrorBox v-if="stale" :text="stale" stale />
      <div v-if="!data && !err" class="stack"><div v-for="i in 3" :key="i" class="skel" style="height: 80px"></div></div>
      <Empty v-else-if="data && olEmpty" :icon="ArrowLeftRight" :text="olDone ? '最近没有完成的任务' : '没有进行中的任务'" />
      <template v-else-if="data">
        <section v-for="k in olKinds.filter(k => olList(k).length)" :key="k" class="stack" style="gap: 10px">
          <div class="section-t" style="font-size: var(--fs-lg)">{{ OL_KIND[k] }}<span class="aside muted tnum">{{ olList(k).length }}</span></div>
          <div class="dgrid">
            <article v-for="t in olList(k)" :key="t.id" class="panel dc">
              <div class="t clamp3 small" :title="t.name">{{ t.name }}</div>
              <div class="tags"><span class="tag" :class="t.error ? 'bad' : olDone ? 'good' : 'info'">{{ t.error ? '出错' : t.status || t.state }}</span><span v-if="t.total" class="tag">{{ size(t.total) }}</span></div>
              <Meter v-if="!olDone" :value="t.progress || 0" :max="100" :height="5" />
              <div v-if="t.error" class="xs err-t clamp3">{{ t.error }}</div>
            </article>
          </div>
        </section>
      </template>
    </template>
  </div>
</template>

<style scoped>
.fbar { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; }
.dgrid { display: grid; gap: 12px; grid-template-columns: repeat(auto-fill, minmax(min(100%, 360px), 1fr)); }
.dc { display: grid; gap: 8px; align-content: start; }
.t { font-weight: 500; word-break: break-all; line-height: 1.45; }
.meta { display: flex; flex-wrap: wrap; gap: 4px 12px; font-size: var(--fs-xs); color: var(--text-3); }
.meta span { display: inline-flex; align-items: center; gap: 3px; }
</style>
