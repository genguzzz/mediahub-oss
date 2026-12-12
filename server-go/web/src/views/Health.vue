<script setup lang="ts">
import { ref } from 'vue'
import { Stethoscope, Boxes, ListChecks, Library, Wrench, ShieldCheck } from 'lucide-vue-next'
import Widget from '../components/Widget.vue'
import Empty from '../components/ui/Empty.vue'
import ErrorBox from '../components/ui/ErrorBox.vue'
import { api, post, errText, type Health } from '../api'
import { useLoad } from '../composables/load'
import { confirm, toast } from '../store'
import { date } from '../fmt'

/** 健康检查: dependency status (/v1/system/status) and the findings of /v1/health, with 立即检查 and per-item fixes. */
const deps = useLoad(() => api('/v1/system/status').catch(e => { if (e.status === 404) return { deps: [], note: '服务端还没有提供依赖状态' }; throw e }))
const health = useLoad(() => api<Health>('/v1/health'))
const running = ref(false)
async function run() {
  running.value = true
  try {
    const r = await post<Health>('/v1/health/run', {}, { timeoutMs: 150000 })
    if (r.ok === false) throw new Error(r.error || '检查失败')
    health.data.value = r
    toast('已完成检查')
  } catch (e) { toast(`未能检查：${errText(e)}`, true) } finally { running.value = false }
}
const fixed = ref(new Set<string>())
const fixing = ref('')
async function fix(key: string, it: { id: string; title: string; action?: string }) {
  if (!(await confirm(it.action || '处理', `对「${it.title}」执行：${it.action}？`, it.action || '确定', false))) return
  fixing.value = key + it.id
  try {
    const r = await post('/v1/health/fix', { key, id: it.id }, { timeoutMs: 65000 })
    if (!r.ok) throw new Error(r.error || '原因不明')
    toast('已处理')
    fixed.value = new Set([...fixed.value, key + it.id])
  } catch (e) { toast(`未能处理：${errText(e)}`, true) } finally { fixing.value = '' }
}
const SEV: Record<string, [string, string]> = { error: ['bad', '错误'], warn: ['warn', '警告'], info: ['', '提示'] }
</script>

<template>
  <div class="page">
    <div class="page-head">
      <h1>健康检查</h1>
      <span class="spacer"></span>
      <button class="btn primary" :disabled="running" @click="run"><Stethoscope :size="14" />{{ running ? '正在检查…' : '立即检查' }}</button>
    </div>

    <div class="hgrid">
      <div class="stack checks">
        <ErrorBox v-if="health.error.value" :text="health.error.value" @retry="health.reload" />
        <div v-else-if="!health.data.value" class="stack"><div v-for="i in 5" :key="i" class="skel" style="height: 90px"></div></div>
        <Empty v-else-if="!health.data.value.checks" :icon="ShieldCheck" :text="health.data.value.error || '还没有检查结果'" hint="点「立即检查」运行一次；服务端每 6 小时自动检查。" />
        <template v-else>
          <div class="xs muted">检查于 {{ date(health.data.value.at) }}{{ health.data.value.refreshing ? '，正在后台更新' : '' }}，共 {{ health.data.value.total ?? 0 }} 项需要处理</div>
          <div v-for="e in health.data.value.errors || []" :key="e" class="small warn-t">{{ e }}</div>
          <section v-for="c in health.data.value.checks" :key="c.key" class="panel">
            <div class="panel-h">
              <span class="dot" :class="c.count ? (c.severity === 'error' ? 'bad' : c.severity === 'warn' ? 'warn' : '') : 'ok'"></span>
              <span>{{ c.title }}</span>
              <div class="aside"><span class="tag" :class="c.count ? SEV[c.severity]?.[0] : 'good'">{{ c.count ? `${SEV[c.severity]?.[1]} ${c.count}` : '正常' }}</span></div>
            </div>
            <div v-if="c.hint" class="xs muted">{{ c.hint }}</div>
            <div v-if="(c.items || []).length" class="list" style="margin-top: 6px">
              <div v-for="it in (c.items || []).slice(0, 50)" :key="it.id" class="li">
                <div class="grow"><div class="small">{{ it.title }}</div><div v-if="it.detail" class="xs muted">{{ it.detail }}</div></div>
                <RouterLink v-if="it.task" :to="`/tasks?hash=${it.task}`" class="btn sm ghost"><ListChecks :size="13" />任务</RouterLink>
                <RouterLink v-if="it.emby" :to="`/item/${it.emby}`" class="btn sm ghost"><Library :size="13" />条目</RouterLink>
                <button v-if="it.action" class="btn sm primary" :disabled="fixed.has(c.key + it.id) || fixing === c.key + it.id" @click="fix(c.key, it)"><Wrench :size="13" />{{ fixed.has(c.key + it.id) ? '已处理' : it.action }}</button>
              </div>
            </div>
          </section>
        </template>
      </div>
      <aside class="deps-col">
        <Widget title="依赖状态" :icon="Boxes" :loading="deps.loading.value" :error="deps.error.value" :has-data="!!deps.data.value" @retry="deps.reload">
          <template v-if="deps.data.value">
            <div v-if="deps.data.value.note" class="xs muted">{{ deps.data.value.note }}</div>
            <div v-if="deps.data.value.version" class="xs muted" style="margin-bottom: 8px">版本 {{ deps.data.value.version }}</div>
            <div v-if="(deps.data.value.deps || []).length" class="deps">
              <div v-for="d in deps.data.value.deps" :key="d.name" class="dep">
                <span class="dot" :class="d.ok ? 'ok' : 'bad'"></span>
                <div class="grow"><div class="ellipsis">{{ d.name }}</div><div v-if="d.error" class="xs err-t clamp2">{{ d.error }}</div></div>
                <span v-if="d.ms != null" class="xs muted tnum">{{ d.ms }} ms</span>
              </div>
            </div>
            <Empty v-else-if="!deps.data.value.note" text="没有依赖信息" compact />
            <div v-if="(deps.data.value.missing || []).length" class="xs warn-t" style="margin-top: 10px">未配置：{{ deps.data.value.missing.join('，') }}（相关功能不可用）</div>
          </template>
        </Widget>
      </aside>
    </div>
  </div>
</template>

<style scoped>
/* checks in the main column; dependencies beside them on desktop, so neither moves the other while loading */
.hgrid { display: grid; gap: 16px; grid-template-columns: minmax(0, 1fr) 320px; align-items: start; }
.deps-col { position: sticky; top: calc(var(--header-h) + 16px); }
@media (max-width: 1100px) { .hgrid { grid-template-columns: minmax(0, 1fr); } .deps-col { position: static; } }
.deps { display: grid; gap: 8px; grid-template-columns: repeat(auto-fill, minmax(min(100%, 240px), 1fr)); }
.dep { display: flex; align-items: center; gap: 10px; padding: 10px 12px; border-radius: var(--radius-md); background: var(--bg-2); min-width: 0; }
</style>
