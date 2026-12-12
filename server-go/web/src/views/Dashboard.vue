<script setup lang="ts">
import { computed } from 'vue'
import PosterCard from '../components/PosterCard.vue'
import {
  Film, HardDrive, ArrowDownUp, HeartPulse, PlayCircle, Clapperboard, ListChecks, MonitorPlay, BarChart3, ArrowDown, ArrowUp, RotateCw,
} from 'lucide-vue-next'
import Widget from '../components/Widget.vue'
import EmbyCard from '../components/EmbyCard.vue'
import SessionRow from '../components/SessionRow.vue'
import Empty from '../components/ui/Empty.vue'
import Meter from '../components/ui/Meter.vue'
import StepBar from '../components/ui/StepBar.vue'
import SlideRow from '../components/ui/SlideRow.vue'
import { api, type EmbyBrief, type Health, type Overview, type Pipeline, type Session, type Stats } from '../api'
import { useLoad } from '../composables/load'
import { store } from '../store'
import { speed, tb, ago } from '../fmt'

const adult = () => (store.adult ? '&adult=1' : '')
const resume = useLoad(() => api<{ items: EmbyBrief[] }>(`/v1/emby/played?kind=resume&limit=20${adult()}`))
const latest = useLoad(() => api<{ items: EmbyBrief[] }>(`/v1/emby/latest?limit=24${adult()}`))
const stats = useLoad(() => api<Stats>('/v1/stats', { timeoutMs: 30000 }))
const days = useLoad(() => api<{ days: (Stats & { day: string })[] }>('/v1/stats/days'))
const ov = useLoad(() => api<Overview>('/v1/overview', { timeoutMs: 45000 }), { every: 30000 })
const pipe = useLoad(() => api<Pipeline>('/v1/pipeline?limit=40', { timeoutMs: 45000 }), { every: 30000 })
const sessions = useLoad(() => api<{ sessions: Session[] }>('/v1/embyadmin/sessions'), { every: 30000 })
const health = useLoad(() => api<Health>('/v1/health'))

const libs = computed(() => (stats.data.value?.libraries || []).filter(l => store.adult || !l.adult))
const sum = (k: 'movies' | 'series' | 'episodes' | 'new7d') => libs.value.reduce((a, l) => a + (l[k] || 0), 0)
const statErr = computed(() => (stats.data.value && stats.data.value.ok === false ? stats.data.value.error || '' : ''))
const st = computed(() => stats.data.value?.storage || {})

const running = computed(() => (pipe.data.value?.tasks || []).filter(t => !t.failed && t.status !== 'done').slice(0, 5))

// 入库统计: titles added per day, from the daily snapshots (difference of movies + episodes)
const bars = computed(() => {
  const list = (days.data.value?.days || []).slice(-15)
  const tot = (d: Stats) => (d.libraries || []).filter(l => store.adult || !l.adult).reduce((a, l) => a + (l.movies || 0) + (l.episodes || 0), 0)
  const out: { day: string; n: number }[] = []
  for (let i = 1; i < list.length; i++) out.push({ day: list[i].day, n: Math.max(0, tot(list[i]) - tot(list[i - 1])) })
  const max = Math.max(1, ...out.map(b => b.n))
  return out.map(b => ({ ...b, h: (b.n / max) * 100 }))
})

const sev = computed(() => {
  const by = { error: 0, warn: 0, info: 0 }
  for (const c of health.data.value?.checks || []) if (c.count) by[c.severity] = (by[c.severity] || 0) + c.count
  return by
})
const refreshAll = () => [resume, latest, stats, days, ov, pipe, sessions, health].forEach(l => l.reload())
</script>

<template>
  <div class="page">
    <div class="page-head">
      <h1>仪表盘</h1>
      <span class="spacer"></span>
      <button class="btn" @click="refreshAll"><RotateCw :size="14" />全部刷新</button>
    </div>

    <div class="dash">
      <Widget title="媒体统计" :min-h="240" :icon="Film" :loading="stats.loading.value" :error="stats.error.value" :stale="stats.stale.value" :has-data="!!stats.data.value" to="/library" toLabel="媒体库" @retry="stats.reload">
        <div v-if="statErr" class="err-t small">{{ statErr }}</div>
        <div class="stats">
          <div class="stat"><div class="l">电影</div><div class="v">{{ sum('movies') }}</div></div>
          <div class="stat"><div class="l">剧集</div><div class="v">{{ sum('series') }}</div></div>
          <div class="stat"><div class="l">集</div><div class="v">{{ sum('episodes') }}</div></div>
          <div class="stat"><div class="l">7 天新增</div><div class="v ok-t">{{ sum('new7d') }}</div></div>
        </div>
        <div v-if="stats.data.value?.at" class="xs muted foot">统计于 {{ ago(stats.data.value.at) }}{{ stats.data.value.refreshing ? '，正在更新' : '' }}</div>
      </Widget>

      <Widget title="存储空间" :min-h="190" :icon="HardDrive" :loading="stats.loading.value" :error="stats.error.value" :has-data="!!stats.data.value" @retry="stats.reload">
        <div v-if="st.c115" class="store">
          <div class="row"><span class="grow">115 网盘</span><span class="tnum small"><b>{{ tb(st.c115.used) }}</b><span class="muted"> / {{ tb(st.c115.total) }}</span></span></div>
          <Meter :value="st.c115.used" :max="st.c115.total" :height="8" />
          <div class="xs muted">剩余 {{ tb(st.c115.remain ?? (st.c115.total - st.c115.used)) }}</div>
        </div>
        <div v-if="st.nas" class="store">
          <div class="row"><span class="grow">NAS 缓冲盘</span><span class="tnum small">可用 <b>{{ tb(st.nas.free) }}</b></span></div>
        </div>
        <Empty v-if="!st.c115 && !st.nas" text="没有存储信息" hint="服务端没有配置 115 或 NAS" compact />
        <div v-for="e in stats.data.value?.errors || []" :key="e" class="xs warn-t">{{ e }}</div>
      </Widget>

      <Widget title="实时速率" :min-h="165" :icon="ArrowDownUp" :loading="ov.loading.value" :error="ov.error.value" :stale="ov.stale.value" :has-data="!!ov.data.value" to="/downloads" toLabel="下载器" @retry="ov.reload">
        <template v-if="ov.data.value?.qb">
          <div class="speed">
            <div><ArrowDown :size="16" class="ok-t" /><b class="tnum">{{ speed(ov.data.value.qb.dl) }}</b><span class="xs muted">下行</span></div>
            <div><ArrowUp :size="16" class="warn-t" /><b class="tnum">{{ speed(ov.data.value.qb.up) }}</b><span class="xs muted">上行</span></div>
          </div>
          <div class="xs muted foot">qBittorrent 活动任务 {{ ov.data.value.qb.active }} 个</div>
        </template>
        <Empty v-else text="没有 qBittorrent 数据" compact />
      </Widget>

      <Widget title="健康摘要" :min-h="180" :icon="HeartPulse" :loading="health.loading.value" :error="health.error.value" :has-data="!!health.data.value" to="/health" toLabel="详情" @retry="health.reload">
        <template v-if="health.data.value?.checks">
          <div class="stats">
            <div class="stat"><div class="l">错误</div><div class="v" :class="{ 'err-t': sev.error }">{{ sev.error }}</div></div>
            <div class="stat"><div class="l">警告</div><div class="v" :class="{ 'warn-t': sev.warn }">{{ sev.warn }}</div></div>
            <div class="stat"><div class="l">提示</div><div class="v">{{ sev.info }}</div></div>
          </div>
          <div class="list" style="margin-top: 8px">
            <RouterLink v-for="c in health.data.value.checks.filter(c => c.count).slice(0, 4)" :key="c.key" to="/health" class="li small">
              <span class="dot" :class="c.severity === 'error' ? 'bad' : c.severity === 'warn' ? 'warn' : ''"></span>
              <span class="grow ellipsis">{{ c.title }}</span><span class="tnum muted">{{ c.count }}</span>
            </RouterLink>
          </div>
        </template>
        <Empty v-else :text="health.data.value?.error || '还没有检查结果'" compact />
      </Widget>

      <Widget title="进行中任务" :min-h="240" :icon="ListChecks" :loading="pipe.loading.value" :error="pipe.error.value && ov.error.value" :stale="pipe.stale.value" :has-data="!!(pipe.data.value || ov.data.value)" to="/tasks" @retry="() => { pipe.reload(); ov.reload() }">
        <div v-if="ov.data.value?.pipeline" class="stats" style="margin-bottom: 10px">
          <div class="stat"><div class="l">下载中</div><div class="v">{{ ov.data.value.pipeline.downloading }}</div></div>
          <div class="stat"><div class="l">等待入库</div><div class="v">{{ ov.data.value.pipeline.waiting }}</div></div>
          <div class="stat"><div class="l">失败</div><div class="v" :class="{ 'err-t': ov.data.value.pipeline.failed }">{{ ov.data.value.pipeline.failed }}</div></div>
          <div v-if="ov.data.value.subscriptions != null" class="stat"><div class="l">订阅</div><div class="v">{{ ov.data.value.subscriptions }}</div></div>
        </div>
        <div v-if="ov.data.value?.emby?.running?.length" class="xs muted" style="margin-bottom: 6px">Emby：{{ ov.data.value.emby.running.map(r => `${r.name}${r.progress != null ? ` ${Math.round(r.progress)}%` : ''}`).join('，') }}</div>
        <div v-if="running.length" class="list">
          <RouterLink v-for="t in running" :key="t.hash" :to="`/tasks?hash=${t.hash}`" class="li task">
            <div class="row"><span class="grow ellipsis">{{ t.title || t.name }}</span><span v-if="t.percent != null" class="tnum xs muted">{{ Math.round(t.percent) }}%</span></div>
            <StepBar :steps="t.steps" compact />
          </RouterLink>
        </div>
        <Empty v-else-if="pipe.data.value" text="没有进行中的任务" compact />
        <div v-for="e in ov.data.value?.errors || []" :key="e" class="xs warn-t">{{ e }}</div>
      </Widget>

      <Widget title="正在播放" :span="2" :min-h="165" :icon="MonitorPlay" :loading="sessions.loading.value" :error="sessions.error.value" :stale="sessions.stale.value" :has-data="!!sessions.data.value" to="/admin" toLabel="Emby" @retry="sessions.reload">
        <div v-if="sessions.data.value?.sessions?.length" class="list"><SessionRow v-for="(s, i) in sessions.data.value.sessions" :key="i" :s="s" /></div>
        <Empty v-else text="没有人在播放" compact />
      </Widget>

      <Widget title="入库统计" :min-h="247" :icon="BarChart3" :loading="days.loading.value || stats.loading.value" :error="days.error.value && stats.error.value" :has-data="!!(days.data.value || stats.data.value)" @retry="() => { days.reload(); stats.reload() }">
        <div class="stats">
          <div class="stat"><div class="l">7 天完成入库</div><div class="v">{{ stats.data.value?.ingest?.done7d ?? '—' }}</div></div>
          <div class="stat"><div class="l">已拉黑资源</div><div class="v">{{ stats.data.value?.ingest?.blacklisted ?? '—' }}</div></div>
        </div>
        <div v-if="bars.length" class="bars" role="img" :aria-label="`最近 ${bars.length} 天每天新增`">
          <div v-for="b in bars" :key="b.day" class="bar" :title="`${b.day}：新增 ${b.n}`"><i :style="{ height: Math.max(2, b.h) + '%' }"></i><span>{{ b.day.slice(-2) }}</span></div>
        </div>
        <div v-else class="xs muted foot">还没有每日快照。快照在统计刷新时记录。</div>
      </Widget>
      <!-- full-width rows last: their height depends on the data, so nothing sits below them -->
      <Widget class="full" title="继续观看" :icon="PlayCircle" :span="99" :loading="resume.loading.value" :error="resume.error.value" :has-data="!!resume.data.value" @retry="resume.reload">
        <template #skeleton><SlideRow :item-width="260"><PosterCard v-for="i in 5" :key="i" skeleton wide /></SlideRow></template>
        <SlideRow v-if="resume.data.value?.items?.length" :item-width="260">
          <EmbyCard v-for="it in resume.data.value.items" :key="it.id" :it="it" wide resume />
        </SlideRow>
        <Empty v-else text="没有看到一半的内容" compact class="row-h wide" />
      </Widget>

      <Widget class="full" title="最新入库" :icon="Clapperboard" :span="99" :loading="latest.loading.value" :error="latest.error.value" :has-data="!!latest.data.value" to="/library" @retry="latest.reload">
        <template #skeleton><SlideRow :item-width="140"><PosterCard v-for="i in 8" :key="i" skeleton /></SlideRow></template>
        <SlideRow v-if="latest.data.value?.items?.length" :item-width="140">
          <EmbyCard v-for="it in latest.data.value.items" :key="it.id" :it="it" />
        </SlideRow>
        <Empty v-else text="没有新内容" compact class="row-h" />
      </Widget>
    </div>
    <div class="xs muted" style="text-align: center">每个卡片单独加载；任务与播放每 30 秒刷新</div>
  </div>
</template>

<style scoped>
.dash { display: grid; gap: 14px; grid-template-columns: repeat(auto-fill, minmax(min(100%, 280px), 1fr)); grid-auto-flow: row dense; align-items: stretch; }
/* cards keep a fixed minimum so data arriving does not grow a row (the tallest loaded card is about 300px) */
@media (min-width: 901px) { .dash > :deep(.w:not(.full)) { min-height: 308px; } }
.foot { margin-top: 10px; }
/* an empty card row keeps the height of the skeleton row it replaces (16:9 or 2:3 artwork plus two text lines) */
.row-h { min-height: 268px; } .row-h.wide { min-height: 212px; }
@media (max-width: 600px) { .row-h.wide { min-height: 176px; } }
.store { display: grid; gap: 6px; margin-bottom: 12px; }
.store b { font-weight: 600; }
.speed { display: grid; grid-template-columns: 1fr 1fr; gap: 8px; }
.speed > div { display: grid; grid-template-columns: auto 1fr; align-items: center; column-gap: 8px; background: var(--bg-2); border-radius: var(--radius-md); padding: 10px 12px; }
.speed b { font-size: var(--fs-xl); font-weight: 650; }
.speed span { grid-column: 2; }
.task { display: grid; gap: 8px; color: inherit; }
.bars { display: flex; align-items: flex-end; gap: 4px; height: 96px; margin-top: 12px; }
.bar { flex: 1; height: 100%; display: flex; flex-direction: column; justify-content: flex-end; align-items: center; gap: 4px; min-width: 0; }
.bar i { width: 100%; max-width: 18px; border-radius: 3px 3px 0 0; background: var(--accent); opacity: .85; }
.bar span { font-size: 10px; color: var(--text-3); }
</style>
