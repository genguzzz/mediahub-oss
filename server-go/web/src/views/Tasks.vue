<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { Zap, ListChecks, ShieldBan, Undo2 } from 'lucide-vue-next'
import TaskCard from '../components/TaskCard.vue'
import StepBar from '../components/ui/StepBar.vue'
import Tabs from '../components/ui/Tabs.vue'
import Empty from '../components/ui/Empty.vue'
import ErrorBox from '../components/ui/ErrorBox.vue'
import { api, post, type AdultRow, type Pipeline, type Task } from '../api'
import { useLoad } from '../composables/load'
import { attempt, confirm, store, toast } from '../store'
import { ago, date } from '../fmt'

/** 入库任务: /v1/pipeline every 5 s while visible; filters 进行中/失败/已完成/全部 and the 黑名单. */
const route = useRoute()
const router = useRouter()
type F = 'active' | 'failed' | 'done' | 'all' | 'blacklist'
const filter = computed<F>({
  get: () => (route.query.f as F) || (route.query.hash ? 'all' : 'active'),
  set: v => router.replace({ query: { f: v } }),
})
const openSet = ref(new Set<string>(route.query.hash ? [String(route.query.hash)] : []))
const toggle = (h: string) => { const s = new Set(openSet.value); s.has(h) ? s.delete(h) : s.add(h); openSet.value = s }

const pipe = useLoad(() => api<Pipeline>('/v1/pipeline?limit=80', { timeoutMs: 45000 }), { every: 5000 })
const updated = ref('')
watch(pipe.data, () => (updated.value = new Date().toLocaleTimeString()))
const isDone = (t: Task) => t.status === 'done' && !t.failed
const match: Record<string, (t: Task) => boolean> = { active: t => !t.failed && !isDone(t), failed: t => t.failed, done: isDone, all: () => true }
const tasks = computed(() => (pipe.data.value?.tasks || []).filter(match[filter.value] || (() => false)))
const adult = computed(() => (store.adult ? pipe.data.value?.adult || [] : []).filter((a: AdultRow) => filter.value === 'all' || (filter.value === 'failed' ? a.failed : filter.value === 'done' ? a.done && !a.failed : filter.value === 'active' && !a.done && !a.failed)))
const n = (f: string) => (pipe.data.value?.tasks || []).filter(match[f]).length

async function runNow() {
  const r = await attempt('未能触发', () => post('/v1/pipeline/run', {}))
  if (r !== undefined) { toast('已触发一次处理'); pipe.reload() }
}

// blacklist
const bl = ref<{ items: { hash: string; at: number; reason: string; title: string; dir: string }[] } | null>(null)
const blErr = ref('')
async function loadBl() { blErr.value = ''; try { bl.value = await api('/v1/blacklist') } catch (e: any) { blErr.value = e.message } }
watch(filter, f => { if (f === 'blacklist') loadBl() }, { immediate: true })
async function unblock(h: string, title: string) {
  if (!(await confirm('移出黑名单', `把「${title || h.slice(0, 8)}」移出黑名单？之后自动选片可能再次选中它。`, '移出', false))) return
  const r = await attempt('未能移出', () => post('/v1/blacklist/remove', { hashes: [h] }))
  if (r) { toast('已移出黑名单'); loadBl() }
}
</script>

<template>
  <div class="page">
    <div class="page-head">
      <h1>入库任务</h1>
      <span v-if="updated" class="sub-t">更新于 {{ updated }}</span>
      <span class="spacer"></span>
      <button class="btn" @click="runNow"><Zap :size="14" />立即处理</button>
    </div>
    <Tabs v-model="filter" :items="[
      { value: 'active', label: '进行中', count: pipe.data.value ? n('active') : undefined },
      { value: 'failed', label: '失败', count: pipe.data.value ? n('failed') : undefined },
      { value: 'done', label: '已完成', count: pipe.data.value ? n('done') : undefined },
      { value: 'all', label: '全部' },
      { value: 'blacklist', label: '黑名单' },
    ]" />

    <template v-if="filter === 'blacklist'">
      <ErrorBox v-if="blErr" :text="blErr" @retry="loadBl" />
      <div v-else-if="!bl" class="stack"><div v-for="i in 3" :key="i" class="skel" style="height: 60px"></div></div>
      <Empty v-else-if="!bl.items.length" :icon="ShieldBan" text="黑名单是空的" hint="下不动、没有可入库视频或被手动换掉的资源会进入黑名单，自动选片不再选它们。" />
      <div v-else class="panel" style="padding: 4px 16px">
        <div class="list">
          <div v-for="b in bl.items" :key="b.hash" class="li">
            <div class="grow">
              <div class="ellipsis">{{ b.title || b.hash }}</div>
              <div class="xs muted">{{ b.reason }} · {{ ago(b.at) }}</div>
              <div v-if="b.dir" class="xs muted mono ellipsis">{{ b.dir }}</div>
            </div>
            <button class="btn sm" @click="unblock(b.hash, b.title)"><Undo2 :size="13" />移出</button>
          </div>
        </div>
      </div>
    </template>
    <template v-else>
      <ErrorBox v-if="pipe.error.value" :text="pipe.error.value" @retry="pipe.reload" />
      <ErrorBox v-if="pipe.stale.value" :text="pipe.stale.value" stale />
      <div v-if="!pipe.data.value && !pipe.error.value" class="stack"><div v-for="i in 3" :key="i" class="skel" style="height: 120px"></div></div>
      <template v-else-if="pipe.data.value">
        <Empty v-if="!tasks.length && !adult.length" :icon="ListChecks" text="没有任务" :hint="filter === 'active' ? '在资源搜索或作品页提交入库后，任务会出现在这里。' : undefined" />
        <div class="stack">
          <TaskCard v-for="t in tasks" :key="t.hash" :t="t" :open="openSet.has(t.hash)" @toggle="toggle(t.hash)" @changed="pipe.reload" />
          <article v-for="a in adult" :key="a.code + a.at" class="panel stack" style="gap: 10px">
            <div class="row">
              <b class="grow ellipsis">{{ a.code || a.name }}<span v-if="a.name !== a.code" class="muted" style="font-weight: 400"> {{ a.name }}</span></b>
              <span v-if="a.failed" class="tag bad">失败</span><span v-else-if="a.done" class="tag good">已完成</span><span v-else class="tag info">{{ a.percent != null ? `${Math.round(a.percent)}%` : a.stage }}</span>
            </div>
            <StepBar :steps="a.steps" />
            <div class="xs muted">{{ [a.stage, date(a.at)].filter(Boolean).join(' · ') }}</div>
            <div v-if="a.error" class="xs err-t">{{ a.error }}</div>
          </article>
        </div>
      </template>
    </template>
  </div>
</template>
