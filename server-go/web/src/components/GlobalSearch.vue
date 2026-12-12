<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { Search, X, Film, Tv, User, ArrowRight, Magnet } from 'lucide-vue-next'
import Img from './ui/Img.vue'
import { api, errText, type MediaBrief, type Person } from '../api'
import { useScrollLock } from '../composables/scrollLock'
import { isAdmin } from '../store'

/**
 * Global search (top bar): a command-palette dialog. Works and people from TMDb as you type; the last
 * rows open the full results page or the keyword resource search. "/" opens it, arrows + Enter pick.
 */
const router = useRouter()
const open = ref(false)
const q = ref('')
const input = ref<HTMLInputElement>()
const items = ref<MediaBrief[]>([])
const people = ref<Person[]>([])
const busy = ref(false)
const err = ref('')
const sel = ref(-1)
let timer: number | undefined
let seq = 0
useScrollLock(open)

watch(q, v => {
  clearTimeout(timer)
  const my = ++seq
  const s = v.trim()
  sel.value = -1
  if (!s) { items.value = []; people.value = []; err.value = ''; busy.value = false; return }
  busy.value = true
  timer = window.setTimeout(async () => {
    try {
      const r = await api(`/v1/media/search?q=${encodeURIComponent(s)}`)
      if (my !== seq) return
      items.value = (r.items || []).slice(0, 8)
      people.value = (r.people || []).slice(0, 6)
      err.value = ''
    } catch (e) {
      if (my === seq) { items.value = []; people.value = []; err.value = errText(e) }
    } finally { if (my === seq) busy.value = false }
  }, 300)
})

interface Row { key: string; go: () => void }
const rows = computed<Row[]>(() => {
  const s = q.value.trim()
  const out: Row[] = items.value.map(m => ({ key: `m${m.type}${m.tmdbid}`, go: () => nav(m.tmdbid ? `/media/${m.type}/${m.tmdbid}` : `/search?q=${encodeURIComponent(m.title)}`) }))
  if (s) {
    out.push({ key: 'library', go: () => nav(`/library?q=${encodeURIComponent(s)}`) })
    out.push({ key: 'all', go: () => nav(`/search?q=${encodeURIComponent(s)}`) })
    if (isAdmin()) out.push({ key: 'res', go: () => nav(`/resources?kw=${encodeURIComponent(s)}`) })
  }
  return out
})
const idx = (key: string) => rows.value.findIndex(r => r.key === key)

function nav(to: string) { open.value = false; router.push(to) }
function show() { open.value = true; nextTick(() => input.value?.focus()) }
function onKey(e: KeyboardEvent) {
  if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
    if (!rows.value.length) return
    e.preventDefault()
    sel.value = (sel.value + (e.key === 'ArrowDown' ? 1 : -1) + rows.value.length) % rows.value.length
  } else if (e.key === 'Enter') {
    const s = q.value.trim()
    if (sel.value >= 0) rows.value[sel.value]?.go()
    else if (s) nav(`/search?q=${encodeURIComponent(s)}`)
  } else if (e.key === 'Escape') open.value = false
}
const onGlobal = (e: KeyboardEvent) => {
  const t = e.target as HTMLElement
  if (e.key === '/' && !open.value && !/INPUT|TEXTAREA|SELECT/.test(t.tagName) && !t.isContentEditable) { e.preventDefault(); show() }
}
onMounted(() => window.addEventListener('keydown', onGlobal))
onUnmounted(() => { clearTimeout(timer); seq++; window.removeEventListener('keydown', onGlobal) })
defineExpose({ show })
</script>

<template>
  <button class="gs-trigger" type="button" aria-label="搜索影视" @click="show">
    <Search :size="15" />
    <span class="hide-sm">搜索电影、剧集、人物</span>
    <kbd class="hide-sm">/</kbd>
  </button>
  <Teleport to="body">
    <Transition name="gs">
      <div v-if="open" class="gs-back" @click.self="open = false">
        <div class="gs" role="dialog" aria-label="搜索">
          <div class="gs-in">
            <Search :size="18" class="muted" />
            <input ref="input" v-model="q" placeholder="片名、演员，回车查看全部结果" spellcheck="false" autocomplete="off" @keydown="onKey" />
            <button class="btn ghost icon sm" aria-label="关闭" @click="open = false"><X :size="16" /></button>
          </div>
          <div class="gs-body">
            <div v-if="!q.trim()" class="hint">输入片名或演员。找到作品后，可以在作品页订阅、搜索资源或自动入库。</div>
            <template v-else>
              <div v-if="err" class="hint err-t">未能搜索：{{ err }}</div>
              <div v-else-if="busy && !items.length" class="hint">正在搜索…</div>
              <div v-else-if="!items.length && !people.length" class="hint">没有找到作品</div>
              <div v-if="items.length" class="grp">作品</div>
              <button v-for="m in items" :key="`m${m.type}${m.tmdbid}`" class="gs-row" :class="{ sel: sel === idx(`m${m.type}${m.tmdbid}`) }" @click="rows[idx(`m${m.type}${m.tmdbid}`)].go()">
                <Img :src="m.poster" ratio="2 / 3" class="th" />
                <div class="grow">
                  <div class="ellipsis">{{ m.title }}<span v-if="m.year" class="muted"> ({{ m.year }})</span></div>
                  <div class="xs muted row"><component :is="m.type === 'tv' ? Tv : Film" :size="11" />{{ m.type === 'tv' ? '剧集' : '电影' }}<span v-if="m.originalTitle && m.originalTitle !== m.title" class="ellipsis">· {{ m.originalTitle }}</span></div>
                </div>
                <span v-if="m.library" class="tag good">已入库</span>
              </button>
              <template v-if="people.length">
                <div class="grp">人物</div>
                <div class="people hscroll">
                  <RouterLink v-for="p in people" :key="p.id" class="pp" :to="`/person/${p.id}`" @click="open = false">
                    <Img :src="p.photo" ratio="1" class="av" :icon="false" />
                    <div class="xs ellipsis">{{ p.name }}</div>
                    <div class="xs muted ellipsis">{{ p.dept }}</div>
                  </RouterLink>
                </div>
              </template>
              <div class="grp">更多</div>
              <button class="gs-row act" :class="{ sel: sel === idx('library') }" @click="rows[idx('library')].go()"><span class="ai"><Film :size="15" /></span>在媒体库中找「{{ q.trim() }}」</button>
              <button class="gs-row act" :class="{ sel: sel === idx('all') }" @click="rows[idx('all')].go()">
                <span class="ai"><User :size="15" /></span><span class="grow">查看「{{ q.trim() }}」的全部作品和人物</span><ArrowRight :size="14" class="muted" />
              </button>
              <button v-if="isAdmin()" class="gs-row act" :class="{ sel: sel === idx('res') }" @click="rows[idx('res')].go()">
                <span class="ai"><Magnet :size="15" /></span><span class="grow">按关键词搜索资源「{{ q.trim() }}」</span><ArrowRight :size="14" class="muted" />
              </button>
            </template>
          </div>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<style scoped>
.gs-trigger { all: unset; box-sizing: border-box; display: inline-flex; align-items: center; gap: 8px; height: 37px; width: clamp(195px, 21vw, 365px); padding: 0 10px 0 12px;
  background: var(--bg-2); border: 1px solid var(--line-2); border-radius: 30px; color: var(--text-3); cursor: text; font-size: var(--fs-md); transition: border-color .12s; }
@media (hover: hover) { .gs-trigger:hover { border-color: var(--text-3); } }
.gs-trigger:focus-visible { border-color: var(--accent); box-shadow: 0 0 0 3px var(--accent-bg); }
.gs-trigger span { flex: 1; }
kbd { font: 500 11px ui-monospace, "SF Mono", Menlo, monospace; border: 1px solid var(--line-2); border-radius: var(--radius-xs); padding: 0 5px; line-height: 16px; }
.gs-back { position: fixed; inset: 0; z-index: 110; background: var(--scrim); backdrop-filter: blur(2px); display: flex; justify-content: center; align-items: flex-start; padding: 10vh 16px 16px; }
.gs { width: min(640px, 100%); max-height: 76vh; display: flex; flex-direction: column; background: var(--bg-1); border: 1px solid var(--line-2); border-radius: var(--radius); box-shadow: var(--shadow); overflow: hidden; }
.gs-in { display: flex; align-items: center; gap: 10px; padding: 0 10px 0 16px; height: 54px; border-bottom: 1px solid var(--line); }
.gs-in input { all: unset; flex: 1; min-width: 0; font-size: var(--fs-xl); color: var(--text-1); }
.gs-body { overflow: auto; padding: 6px 8px 10px; }
.hint { padding: 22px 12px; color: var(--text-3); text-align: center; font-size: var(--fs-sm); }
.grp { padding: 10px 8px 4px; font-size: var(--fs-xs); color: var(--text-3); }
.gs-row { all: unset; box-sizing: border-box; display: flex; align-items: center; gap: 12px; width: 100%; padding: 7px 8px; border-radius: var(--radius-md); cursor: pointer; }
.gs-row.sel, .gs-row:focus-visible { background: var(--bg-3); }
@media (hover: hover) { .gs-row:hover { background: var(--bg-2); } }
.th { width: 34px; flex: none; border-radius: 5px; }
.ai { width: 34px; height: 37px; flex: none; display: grid; place-items: center; border-radius: var(--radius-md); background: var(--bg-2); color: var(--accent-ink); }
.people { gap: 12px; padding: 4px 8px; }
.pp { width: 68px; flex: none; text-align: center; }
.av { width: 56px; border-radius: 50%; margin: 0 auto 4px; }
.gs-enter-active, .gs-leave-active { transition: opacity .15s; }
.gs-enter-from, .gs-leave-to { opacity: 0; }
@media (max-width: 900px) {
  .gs-trigger { width: 34px; padding: 0; justify-content: center; }
  .gs-back { padding: 0; align-items: stretch; }
  .gs { max-height: none; height: 100%; border-radius: 0; border: none; padding-top: env(safe-area-inset-top); }
}
</style>
