<script setup lang="ts">
import { computed, onUnmounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { Server, MonitorPlay, Activity, ScrollText, ScanLine, RefreshCw, FolderTree, Play, Square, ChevronLeft, ChevronRight, Film, Tv, Library } from 'lucide-vue-next'
import Widget from '../components/Widget.vue'
import SessionRow from '../components/SessionRow.vue'
import RefreshDialog from '../components/RefreshDialog.vue'
import UserAdmin from '../components/UserAdmin.vue'
import InviteAdmin from '../components/InviteAdmin.vue'
import Tabs from '../components/ui/Tabs.vue'
import Meter from '../components/ui/Meter.vue'
import Empty from '../components/ui/Empty.vue'
import ErrorBox from '../components/ui/ErrorBox.vue'
import { api, post, errText, type Session } from '../api'
import { useLoad } from '../composables/load'
import { attempt, toast } from '../store'
import { ago, date } from '../fmt'

/** Emby 管理 (/v1/embyadmin/...): 概览 / 媒体库 / 用户 / 邀请码 / 计划任务 / 日志. */
const props = defineProps<{ tab?: string }>()
const router = useRouter()
type T = 'overview' | 'libraries' | 'users' | 'invites' | 'tasks' | 'log'
const tab = computed<T>({ get: () => (props.tab as T) || 'overview', set: v => router.replace(`/admin/${v}`) })

// overview
const info = useLoad(() => api('/v1/embyadmin/info'), { immediate: tab.value === 'overview' })
const sessions = useLoad(() => api<{ sessions: Session[] }>('/v1/embyadmin/sessions'), { every: tab.value === 'overview' ? 10000 : undefined, immediate: tab.value === 'overview' })
const activity = useLoad(() => api('/v1/embyadmin/activity?limit=15'), { immediate: tab.value === 'overview' })

// libraries
const libs = useLoad(() => api('/v1/embyadmin/libraries', { timeoutMs: 60000 }), { immediate: tab.value === 'libraries' })
const TYPE: Record<string, string> = { movies: '电影', tvshows: '剧集', music: '音乐', homevideos: '视频', boxsets: '合集', mixed: '混合' }
const refreshing = ref<{ id: string; name: string } | null>(null)
async function scan(id?: string, name?: string) {
  const r = await attempt('未能扫描', () => post('/v1/embyadmin/libraries/scan', id ? { id } : {}))
  if (r !== undefined) { toast(id ? `已开始扫描「${name}」` : '已开始扫描全部媒体库'); libs.reload() }
}

// scheduled tasks (poll every 2 s only while one runs)
const tasks = ref<any>(null)
const tErr = ref('')
let tTimer: number | undefined
let alive = true
async function loadTasks() {
  try { tasks.value = await api('/v1/embyadmin/tasks'); tErr.value = '' } catch (e) { tErr.value = errText(e); return }
  clearTimeout(tTimer)
  if (alive && (tasks.value.tasks || []).some((t: any) => t.state !== 'Idle')) tTimer = window.setTimeout(loadTasks, 2000)
}
if (tab.value === 'tasks') loadTasks()
onUnmounted(() => { alive = false; clearTimeout(tTimer) })
const byCat = computed(() => {
  const m = new Map<string, any[]>()
  for (const t of tasks.value?.tasks || []) m.set(t.category || '其他', [...(m.get(t.category || '其他') || []), t])
  return [...m]
})
const LAST: Record<string, string> = { Completed: '完成', Failed: '失败', Cancelled: '已取消', Aborted: '中止' }
async function runTask(t: any) {
  const running = t.state !== 'Idle'
  const r = await attempt(running ? '未能停止' : '未能运行', () => post(`/v1/embyadmin/tasks/${t.id}/${running ? 'stop' : 'run'}`, {}))
  if (r !== undefined) { toast(running ? `已停止「${t.name}」` : `已开始「${t.name}」`); loadTasks() }
}

// log
const LIMIT = 50
const start = ref(0)
const log = useLoad(() => api(`/v1/embyadmin/activity?start=${start.value}&limit=${LIMIT}`), { immediate: tab.value === 'log' })
const page = (d: number) => { start.value = Math.max(0, start.value + d * LIMIT); log.reload() }
const sevTone = (s: string) => (s === 'Error' ? 'bad' : s === 'Warn' ? 'warn' : '')
const sevName = (s: string) => (s === 'Error' ? '错误' : s === 'Warn' ? '警告' : '信息')
</script>

<template>
  <div class="page">
    <div class="page-head"><h1>Emby 管理</h1></div>
    <Tabs v-model="tab" :items="[{ value: 'overview', label: '概览' }, { value: 'libraries', label: '媒体库' }, { value: 'users', label: '用户' }, { value: 'invites', label: '邀请码' }, { value: 'tasks', label: '计划任务' }, { value: 'log', label: '日志' }]" />

    <!-- 概览 -->
    <div v-if="tab === 'overview'" class="ov">
      <Widget title="服务器" :icon="Server" :loading="info.loading.value" :error="info.error.value" :has-data="!!info.data.value" @retry="info.reload">
        <template v-if="info.data.value">
          <div class="srv"><b>{{ info.data.value.ServerName }}</b><span class="tag">Emby {{ info.data.value.Version }}</span></div>
          <div class="xs muted" style="margin: 4px 0 10px">{{ info.data.value.OperatingSystemDisplayName }}</div>
          <div class="tags">
            <span v-if="info.data.value.HasPendingRestart" class="tag warn">需要重启 Emby</span>
            <span v-if="info.data.value.HasUpdateAvailable" class="tag info">有可用更新</span>
            <span class="tag" :class="info.data.value.userConfigured ? 'good' : ''">{{ info.data.value.userConfigured ? '服务端已登录 Emby 用户，播放进度会记录' : '服务端未登录 Emby 用户，不记录播放进度' }}</span>
          </div>
        </template>
      </Widget>
      <Widget title="正在播放" :icon="MonitorPlay" :loading="sessions.loading.value" :error="sessions.error.value" :stale="sessions.stale.value" :has-data="!!sessions.data.value" @retry="sessions.reload">
        <div v-if="sessions.data.value?.sessions?.length" class="list"><SessionRow v-for="(s, i) in sessions.data.value.sessions" :key="i" :s="s" /></div>
        <Empty v-else text="没有人在播放" compact />
      </Widget>
      <Widget title="最近活动" :icon="Activity" :span="99" :loading="activity.loading.value" :error="activity.error.value" :has-data="!!activity.data.value" to="/admin/log" toLabel="日志" @retry="activity.reload">
        <div v-if="activity.data.value?.items?.length" class="list">
          <div v-for="(e, i) in activity.data.value.items" :key="i" class="li">
            <span class="tag" :class="sevTone(e.severity)">{{ sevName(e.severity) }}</span>
            <div class="grow"><div class="ellipsis">{{ e.name }}</div><div v-if="e.overview" class="xs muted ellipsis">{{ e.overview }}</div></div>
            <span class="xs muted" :title="date(e.date)">{{ ago(e.date) }}</span>
          </div>
        </div>
        <Empty v-else text="没有记录" compact />
      </Widget>
    </div>

    <!-- 媒体库 -->
    <template v-else-if="tab === 'libraries'">
      <div class="row"><button class="btn primary" @click="scan()"><ScanLine :size="14" />扫描全部媒体库</button></div>
      <ErrorBox v-if="libs.error.value" :text="libs.error.value" @retry="libs.reload" />
      <div v-else-if="!libs.data.value" class="cards"><div v-for="i in 3" :key="i" class="skel" style="height: 170px"></div></div>
      <Empty v-else-if="!libs.data.value.libraries?.length" :icon="Library" text="没有媒体库" />
      <div v-else class="cards">
        <article v-for="l in libs.data.value.libraries" :key="l.id" class="panel lib">
          <div class="panel-h">
            <component :is="l.type === 'movies' ? Film : l.type === 'tvshows' ? Tv : Library" :size="16" class="muted" />
            <span class="ellipsis">{{ l.name }}</span>
            <div class="aside"><span class="tag">{{ TYPE[l.type] || l.type || '混合' }}</span></div>
          </div>
          <div class="stats">
            <div v-if="l.movies" class="stat"><div class="l">电影</div><div class="v">{{ l.movies }}</div></div>
            <div v-if="l.series" class="stat"><div class="l">剧集</div><div class="v">{{ l.series }}</div></div>
            <div v-if="l.episodes" class="stat"><div class="l">集</div><div class="v">{{ l.episodes }}</div></div>
          </div>
          <div v-if="l.refreshProgress != null" class="stack" style="gap: 4px"><div class="xs">正在扫描 {{ Math.round(l.refreshProgress) }}%</div><Meter :value="l.refreshProgress" :max="100" :height="4" /></div>
          <div class="paths"><div v-for="p in l.paths || []" :key="p" class="mono xs muted row"><FolderTree :size="12" style="flex: none" />{{ p }}</div></div>
          <div class="row wrap">
            <button class="btn sm" @click="scan(l.id, l.name)"><ScanLine :size="13" />扫描</button>
            <button class="btn sm" @click="refreshing = { id: l.id, name: l.name }"><RefreshCw :size="13" />刷新元数据</button>
            <RouterLink :to="`/library/${l.id}`" class="btn sm ghost">浏览</RouterLink>
          </div>
        </article>
      </div>
    </template>

    <!-- 用户 -->
    <UserAdmin v-else-if="tab === 'users'" />

    <!-- 邀请码 -->
    <InviteAdmin v-else-if="tab === 'invites'" />

    <!-- 计划任务 -->
    <template v-else-if="tab === 'tasks'">
      <ErrorBox v-if="tErr && !tasks" :text="tErr" @retry="loadTasks" />
      <div v-else-if="!tasks" class="stack"><div v-for="i in 3" :key="i" class="skel" style="height: 140px"></div></div>
      <template v-else>
        <ErrorBox v-if="tErr" :text="tErr" stale />
        <section v-for="[cat, list] in byCat" :key="cat" class="panel">
          <h3>{{ cat }}</h3>
          <div class="list">
            <div v-for="t in list" :key="t.id" class="li task">
              <div class="grow">
                <div>{{ t.name }}</div>
                <div class="xs muted">{{ t.description }}</div>
                <template v-if="t.state !== 'Idle'">
                  <div class="xs" style="margin-top: 4px">{{ t.state === 'Cancelling' ? '正在停止' : '运行中' }} {{ t.progress != null ? `${Math.round(t.progress)}%` : '' }}</div>
                  <Meter :value="t.progress || 0" :max="100" :height="4" />
                </template>
                <div v-else-if="t.last" class="xs" :class="t.last.status === 'Completed' ? 'muted' : 'warn-t'">上次 {{ ago(t.last.end) }}：{{ LAST[t.last.status] || t.last.status }}{{ t.last.error ? `，${t.last.error}` : '' }}</div>
              </div>
              <button class="btn sm" :class="{ danger: t.state !== 'Idle' }" @click="runTask(t)">
                <component :is="t.state !== 'Idle' ? Square : Play" :size="12" />{{ t.state !== 'Idle' ? '停止' : '运行' }}
              </button>
            </div>
          </div>
        </section>
        <Empty v-if="!byCat.length" text="没有计划任务" />
      </template>
    </template>

    <!-- 日志 -->
    <template v-else>
      <ErrorBox v-if="log.error.value" :text="log.error.value" @retry="log.reload" />
      <div v-else-if="!log.data.value" class="skel" style="height: 300px"></div>
      <template v-else>
        <div class="panel" style="padding: 4px 16px">
          <div v-if="log.data.value.items?.length" class="list">
            <div v-for="(e, i) in log.data.value.items" :key="i" class="li">
              <span class="tag" :class="sevTone(e.severity)">{{ sevName(e.severity) }}</span>
              <div class="grow"><div>{{ e.name }}</div><div v-if="e.overview" class="xs muted">{{ e.overview }}</div></div>
              <span class="xs muted tnum" :title="date(e.date)">{{ date(e.date) }}</span>
            </div>
          </div>
          <Empty v-else :icon="ScrollText" text="没有记录" compact />
        </div>
        <div class="pager">
          <button class="btn" :disabled="start === 0" @click="page(-1)"><ChevronLeft :size="14" />上一页</button>
          <span class="small muted tnum">{{ start + 1 }}–{{ start + (log.data.value.items || []).length }} / {{ log.data.value.total }}</span>
          <button class="btn" :disabled="start + LIMIT >= log.data.value.total" @click="page(1)">下一页<ChevronRight :size="14" /></button>
        </div>
      </template>
    </template>

    <RefreshDialog :item="refreshing" @close="refreshing = null" />
  </div>
</template>

<style scoped>
.ov { display: grid; gap: 14px; grid-template-columns: repeat(auto-fill, minmax(min(100%, 380px), 1fr)); align-items: start; }
.srv { display: flex; align-items: center; gap: 8px; font-size: var(--fs-xl); }
.lib { display: grid; gap: 12px; align-content: start; }
.lib .panel-h { margin: 0; }
.paths { display: grid; gap: 2px; }
.task { align-items: flex-start; }
.pager { display: flex; align-items: center; justify-content: center; gap: 14px; }
</style>
