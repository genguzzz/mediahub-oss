<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Trash2 } from 'lucide-vue-next'
import Modal from './ui/Modal.vue'
import Loading from './ui/Loading.vue'
import { post, errText } from '../api'
import { toast } from '../store'

/** Delete from the library: choose the scope → dry-run plan → confirm → delete. */
const props = defineProps<{ item: { id: string; name: string } | null }>()
const emit = defineEmits<{ close: []; done: [] }>()
const files = ref<boolean | null>(null)
const plan = ref<any>(null)
const err = ref('')
const busy = ref(false)
watch(() => props.item, () => { files.value = null; plan.value = null; err.value = ''; busy.value = false })
const short = (p: string) => String(p).split('/').slice(-2).join('/')
const lib = computed(() => (plan.value ? [...(plan.value.libDirs || []).map((d: string) => `目录 ${short(d)}`), ...(plan.value.libFiles || []).filter((f: string) => f.endsWith('.strm')).map(short)] : []))

async function makePlan(withFiles: boolean) {
  if (!props.item) return
  files.value = withFiles; busy.value = true; err.value = ''
  try {
    const r = await post(`/v1/emby/item/${props.item.id}/delete`, { files: withFiles, dryRun: true }, { timeoutMs: 120000 })
    if (!r.ok) throw new Error(r.error || '未能生成删除计划')
    plan.value = r
  } catch (e) { err.value = errText(e); files.value = null } finally { busy.value = false }
}
async function run() {
  if (!props.item) return
  busy.value = true
  try {
    const r = await post(`/v1/emby/item/${props.item.id}/delete`, { files: files.value, dryRun: false }, { timeoutMs: 180000 })
    if (!r.ok) toast(`部分未能删除：${(r.errors || []).slice(0, 3).join('；')}`, true)
    else toast(files.value ? `已删除，含 115 上的 ${(r.remotes || []).length} 个文件` : '已从媒体库删除，115 原文件保留')
    emit('done')
    emit('close')
  } catch (e) { toast(`未能删除：${errText(e)}`, true) } finally { busy.value = false }
}
</script>

<template>
  <Modal :open="!!item" :title="`删除「${item?.name || ''}」`" @close="emit('close')">
    <template v-if="!plan">
      <p class="sub" style="margin-top: 0">先生成删除计划，确认后才会真正删除。</p>
      <div v-if="err" class="err-t small">未能生成删除计划：{{ err }}</div>
      <Loading v-if="busy" text="正在生成删除计划" />
    </template>
    <template v-else>
      <div>「{{ plan.item?.name || item?.name }}」，{{ plan.videos ?? 0 }} 个视频</div>
      <h4>媒体库</h4>
      <pre class="box">{{ lib.length ? lib.join('\n') : '（无文件）' }}</pre>
      <template v-if="files">
        <h4>115 原文件 {{ (plan.remotes || []).length }} 个</h4>
        <pre class="box">{{ (plan.remotes || []).map(short).join('\n') || '（无）' }}</pre>
      </template>
      <div v-else class="muted small" style="margin-top: 8px">115 原文件保留。</div>
      <div v-if="(plan.skipped || []).length" class="warn-t small" style="margin-top: 8px">{{ plan.skipped.length }} 个不在媒体目录下，不会删除</div>
    </template>
    <template #foot>
      <button class="btn" @click="emit('close')">取消</button>
      <template v-if="!plan">
        <button class="btn danger" :disabled="busy" @click="makePlan(false)">仅删媒体库条目</button>
        <button class="btn danger" :disabled="busy" @click="makePlan(true)">连同 115 原文件</button>
      </template>
      <button v-else class="btn danger solid" :disabled="busy" @click="run"><Trash2 :size="14" />{{ busy ? '正在删除…' : files ? '全部删除' : '删除' }}</button>
    </template>
  </Modal>
</template>

<style scoped>h4 { margin: 14px 0 6px; font-size: var(--fs-sm); color: var(--text-3); font-weight: 500; }</style>
