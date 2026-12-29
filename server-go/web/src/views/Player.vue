<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import {
  ArrowLeft, Play, Pause, RotateCcw, RotateCw, Volume2, Volume1, VolumeX, Maximize, Minimize, PictureInPicture2,
  Captions, Gauge, SlidersHorizontal, SkipForward, Check, LoaderCircle, ListVideo, CircleAlert, Copy, ChevronRight, AudioLines,
} from 'lucide-vue-next'
import type HlsType from 'hls.js'
import type JASSUBType from 'jassub'
import { api, post, getToken, errText, embyImg } from '../api'
import { toast } from '../store'
import { apiUrl, mediaUrl } from '../native'
import { takeLink, warmLink } from '../player/warm'
import Img from '../components/ui/Img.vue'
import { size } from '../fmt'
import { coalesceSeeks, realTime, rawSeek } from '../player/seek'
import { route as pickRoute, dolbyVisionOnly, markInterleaved, SPLIT_WHY, hlsPath, streams, defaultAudio, streamLabel, TEXT_SUBS, type Route, type Source, type Stream } from '../player/plan'
import { addAssEvents, assSupported, pickCjkFont, renderAss, setAssOffset } from '../player/ass'
import { shiftCues, useSubOffset } from '../player/subOffset'
import { assCue, toVtt, vttSeconds } from '../player/subText'
import { openEmbedded, type Embedded } from '../player/embedded'
import OnlineSubs, { type OnlinePick } from '../components/player/OnlineSubs.vue'
import SubTiming from '../components/player/SubTiming.vue'
import AppPlay from '../components/AppPlay.vue'

/**
 * Player. /v1/embyadmin/play/{id} → direct play when the browser can decode the file (the <video> follows the
 * gateway's 307 once and reads the 115 CDN itself), else Emby HLS as narrow as possible (player/plan.ts).
 * Seeks are coalesced on the element (player/seek.ts) so a drag is one CDN request, not dozens.
 * Controls are ours (Netflix layout, project tokens); subtitles are drawn by us (VTT) or JASSUB (ASS).
 */
const props = defineProps<{ id: string }>()
const router = useRouter()
const DEVICE_ID = (() => {
  let d = localStorage.getItem('mh_device')
  if (!d) { d = 'web-' + Math.random().toString(36).slice(2, 12); localStorage.setItem('mh_device', d) }
  return d
})()
const SPEEDS = [0.5, 0.75, 1, 1.25, 1.5, 2, 3]
const SUB_SIZES: Record<number, string> = { 0.8: '小', 1: '中', 1.25: '大', 1.5: '特大' }
const IMAGE_SUBS = new Set(['pgssub', 'pgs', 'dvdsub', 'dvbsub', 'hdmv_pgs_subtitle'])

const root = ref<HTMLElement>()
const video = ref<HTMLVideoElement>()
const info = ref<any>(null)
// A problem shown over the video: a short title, the technical detail (selectable and copyable), and what can
// be done. err: the item couldn't be opened (retry reloads the page); fatal: playback failed (reconnect).
type Problem = { title: string; detail?: string; fix?: 'transcode'; stall?: true }
const err = ref<Problem | null>(null)
const fatal = ref<Problem | null>(null)
// Resume like Netflix: play from the saved position at once and offer 从头播放 in a quiet line above the
// progress bar, which goes away after 8 s or once the user seeks.
const resumed = ref(0)
// The browser refused to start with sound (no click on this page yet, e.g. a /play link opened directly):
// playback starts muted and a line above the bar turns the sound on.
const autoMuted = ref(false)
let resumedTimer = 0
// The series' episodes (for 选集 and the next episode), loaded once the item is known.
type Ep = { id: string; name: string; episode?: number | null; season?: number | null; watched?: boolean; image?: any }
const seasonList = ref<{ season: number; episodes: Ep[] }[]>([])
const epSeason = ref(0)
const allEps = computed(() => seasonList.value.flatMap(x => x.episodes))
const nextId = computed(() => { const i = allEps.value.findIndex(e => e.id === it.value?.id); return i >= 0 ? allEps.value[i + 1]?.id || '' : '' })
const shownEps = computed(() => seasonList.value.find(x => x.season === epSeason.value)?.episodes || [])
const seasonLabel = (n: number) => (n === 0 ? '特别篇' : `第 ${n} 季`)
const epList = ref<HTMLElement | null>(null)
function chooseEp(id: string) { panel.value = ''; if (id !== it.value.id) router.replace(`/play/${id}`) }
const srcIdx = ref(0)
const audioIdx = ref<number | null>(null)
const subIdx = ref<number | null>(null) // Emby stream index, null = off
const forceTranscode = ref(false)
const plan = ref<Route>({ kind: 'direct' })
const vttUrl = ref('')
const subBusy = ref('')
const subNote = ref('')
const subSize = ref(Number(localStorage.getItem('mh_sub_size')) || 1)
const cueHtml = ref<string[]>([])
// 在线字幕 (components/player/OnlineSubs.vue): the panel's second view, and the online file being shown
const subView = ref<'main' | 'online'>('main')
const online = ref<OnlinePick | null>(null)
const onlineBusy = ref('')
let textTrack: TextTrack | null = null
let blobUrl = ''
// an embedded track: the server's reader (player/embedded.ts) and, without the ASS renderer, the element's own
// text track its events go into as cues
let embedded: Embedded | null = null
let ownTrack: TextTrack | null = null
let subGen = 0 // bumped by clearSubs: a reply for an earlier choice is dropped
const fit = ref<'contain' | 'cover'>('contain')

// playback state mirrored from the element
const playing = ref(false)
const waiting = ref(true)
const cur = ref(0)
// Where the element's timeline starts in the film. 0 except for a remux stream, which starts at a keyframe
// before the requested time with its own clock at 0: film time = base + element time.
const base = ref(0)
const filmTime = (el: HTMLVideoElement) => base.value + realTime(el)
const dur = ref(0)
const buffered = ref(0)
const volume = ref(Number(localStorage.getItem('mh_volume') ?? 1))
const muted = ref(false)
const rate = ref(1)
const full = ref(false)
const pipOk = typeof document !== 'undefined' && 'pictureInPictureEnabled' in document && (document as any).pictureInPictureEnabled

// chrome visibility
const idle = ref(false)
const panel = ref<'' | 'eps' | 'subs' | 'speed' | 'more'>('') // type Panel
const scrub = ref<number | null>(null)
// Where a seek is going: the bar shows it from the click until the element reports that time, so the
// playhead never falls back to the old position while the (coalesced) seek is in flight.
const target = ref<number | null>(null)
const hoverX = ref<number | null>(null)
const flash = ref<{ key: number; text: string; icon?: 'play' | 'pause' } | null>(null)
const upNext = ref(0)

let hls: HlsType | null = null
let ass: JASSUBType | null = null
let cjk: { name: string; data: Uint8Array } | null | undefined
let undoSeek: (() => void) | null = null
let hlsSession = ''
let started = false
// Startup checkpoints (ms since the page opened), logged once at the first frame: where the wait goes.
const t0 = performance.now()
const marks: Record<string, number> = {}
const mark = (k: string) => { if (!(k in marks)) marks[k] = Math.round(performance.now() - t0) }
// The default file's 115 link, asked for together with the item (it doesn't depend on it).
let firstLink: Promise<{ url: string }> | null = null
let alive = true
let reportTimer = 0
let idleTimer = 0
let flashTimer = 0
let upNextTimer = 0
let seekAcc = 0
let seekAccTimer = 0

const it = computed(() => info.value?.item || {})
const sources = computed<Source[]>(() => info.value?.sources || [])
const src = computed<Source>(() => sources.value[srcIdx.value] || ({ Id: '' } as Source))
const audios = computed(() => streams(src.value, 'Audio'))
const subtitles = computed(() => streams(src.value, 'Subtitle'))
const curAudio = computed(() => audioIdx.value ?? defaultAudio(src.value)?.Index ?? null)
const title = computed(() => it.value.type === 'Episode' ? it.value.series || '' : it.value.name || '')
const subtitle = computed(() => it.value.type === 'Episode' ? `第 ${it.value.season ?? '?'} 季 第 ${it.value.episode ?? '?'} 集  ${it.value.name || ''}` : it.value.year ? String(it.value.year) : '')
const shown = computed(() => !idle.value || !playing.value || !!panel.value || scrub.value != null || !!resumed.value || autoMuted.value)
const shownTime = computed(() => scrub.value ?? target.value ?? cur.value)
const describe = computed(() => {
  const v = streams(src.value, 'Video')[0]
  const a = audios.value.find(x => x.Index === curAudio.value)
  return [src.value.Container?.toUpperCase(), v && `${v.Codec?.toUpperCase()} ${v.Height ? v.Height + 'p' : ''}`, a && `${a.Codec?.toUpperCase()} ${a.Channels || ''}ch`, src.value.Size && size(src.value.Size)].filter(Boolean).join(' · ')
})
// When the player is not reading the file as it is, a small tag in the top bar says so; hovering it (or focusing
// it) shows why, how and how it is going.
const remuxStartMs = ref(0)
const conv = computed(() => {
  const p = plan.value
  if (p.kind === 'direct') {
    if (!src.value || !dolbyVisionOnly(src.value)) return null
    return { tag: '杜比视界', title: '画面颜色可能不对', why: '这个文件是杜比视界 Profile 5，没有 HDR10 兼容层', how: '浏览器按普通 HEVC 解码，画面会偏绿偏紫；这台服务器没有显卡，无法实时转换颜色', state: 'iPhone 上的影库 App 或支持杜比视界的电视可以正常显示' }
  }
  const ahead = Math.max(0, buffered.value - cur.value)
  const state = waiting.value && !playing.value ? '正在准备' : ahead >= 1 ? `播放中，已缓冲 ${Math.round(ahead)} 秒` : '播放中'
  const took = remuxStartMs.value ? `${state}，本段启动用时 ${(remuxStartMs.value / 1000).toFixed(1)} 秒` : state
  if (p.kind === 'remux' && p.split) {
    return { tag: '重新封装', title: '服务器重新封装', why: p.why === SPLIT_WHY ? `${SPLIT_WHY}，浏览器直接读取时要先下载几分钟后的数据，会一直转圈` : `${p.why}；${SPLIT_WHY}`, how: `服务器分别读取画面和声音，合成一路播放；画面不重新编码${p.why === SPLIT_WHY ? '' : '，声音转为 AAC 立体声'}`, state: took }
  }
  return p.kind === 'remux'
    ? { tag: '音频转换', title: '服务器转换音频', why: p.why, how: '画面直接播放，不重新编码；声音由服务器实时转为 AAC 立体声', state: took }
    : { tag: '转码', title: 'Emby 转码播放', why: p.why, how: p.videoCopy ? '画面直接复制，Emby 转换声音' : 'Emby 重新编码画面和声音', state }
})
const routeText = computed(() => {
  const p = plan.value
  if (p.kind === 'direct') return '当前：直接播放，从 115 读取原文件'
  if (p.kind === 'remux' && p.split) return `当前：服务器重新封装播放（${p.why}）`
  if (p.kind === 'remux') return `当前：直接播放画面，服务器转换音频（${p.why}）`
  return `当前：转码播放，${p.why}${p.videoCopy ? '，仅转换音频' : ''}`
})

const fmt = (s: number) => {
  if (!isFinite(s) || s < 0) s = 0
  const h = Math.floor(s / 3600), m = Math.floor(s / 60) % 60, x = Math.floor(s % 60)
  return h ? `${h}:${String(m).padStart(2, '0')}:${String(x).padStart(2, '0')}` : `${m}:${String(x).padStart(2, '0')}`
}

// ---------- chrome ----------
function poke() {
  idle.value = false
  clearTimeout(idleTimer)
  idleTimer = window.setTimeout(() => { idle.value = true }, 3000)
}
function showFlash(text: string, icon?: 'play' | 'pause') {
  flash.value = { key: Date.now(), text, icon }
  clearTimeout(flashTimer)
  flashTimer = window.setTimeout(() => { flash.value = null }, 650)
}
// The control panels (选集, 音频和字幕, 播放速度, 播放设置) all behave alike: a mouse opens one by resting on its
// button and closes it by leaving (a short grace, plus a bridge in CSS, covers the way up to the panel); touch
// toggles it with a tap.
type Panel = '' | 'eps' | 'subs' | 'speed' | 'more'
let panelTimer = 0
function openPanel(p: Panel) {
  clearTimeout(panelTimer)
  poke()
  if (panel.value === p) return
  panel.value = p
  if (p === 'eps') {
    epSeason.value = it.value.season ?? seasonList.value[0]?.season ?? 0
    nextTick(() => { // the current episode in the middle of the list, without scrolling the page
      const el = epList.value, c = el?.querySelector<HTMLElement>('.cur')
      if (el && c) el.scrollTop = c.offsetTop - (el.clientHeight - c.offsetHeight) / 2
    })
  }
}
function hoverIn(p: Panel, e: PointerEvent) { if (e.pointerType === 'mouse') openPanel(p) }
function hoverOut(e: PointerEvent) {
  if (e.pointerType !== 'mouse') return
  clearTimeout(panelTimer)
  // typing in 在线字幕's search keeps the panel open
  panelTimer = window.setTimeout(() => { if (!(document.activeElement instanceof HTMLInputElement && root.value?.querySelector('.panel')?.contains(document.activeElement))) panel.value = '' }, 300)
}
function tapPanel(p: Panel, e: MouseEvent) { if (panel.value !== p) openPanel(p); else if ((e as PointerEvent).pointerType !== 'mouse') panel.value = '' }

// ---------- progress reporting (as the app's Emby user) ----------
function report(event: string) {
  const v = video.value
  if (!info.value?.report || !v) return
  const body = { event, itemId: it.value.id, mediaSourceId: src.value.Id, positionTicks: Math.round((base.value + v.currentTime) * 1e7), paused: v.paused, playSession: info.value.playSession || '' }
  if (event === 'stop') {
    fetch(apiUrl('/v1/embyadmin/playing'), { method: 'POST', keepalive: true, headers: { authorization: `Bearer ${getToken()}`, 'content-type': 'application/json' }, body: JSON.stringify(body) })
      .catch(e => console.warn('stop report failed', errText(e)))
    return
  }
  post('/v1/embyadmin/playing', body).catch(e => console.warn('progress report failed', errText(e)))
}

// ---------- loading a route ----------
function stopHls() {
  if (hls) { hls.destroy(); hls = null }
  if (hlsSession) {
    fetch(apiUrl(`/emby/Videos/ActiveEncodings?DeviceId=${DEVICE_ID}&PlaySessionId=${encodeURIComponent(hlsSession)}`), { method: 'DELETE', keepalive: true, headers: { authorization: `Bearer ${getToken()}` } })
      .catch(e => console.warn('stop transcode failed', errText(e)))
    hlsSession = ''
  }
}
function teardown() {
  const v = video.value
  if (started) report('stop')
  started = false
  clearInterval(reportTimer)
  stopHls()
  if (v) { v.removeAttribute('src'); v.load() }
}

let loadSeq = 0
async function load(at: number) {
  const seq = ++loadSeq
  teardown()
  base.value = 0
  cur.value = at // the bar stays where playback will resume while the new stream opens
  const v = video.value!
  fatal.value = null
  waiting.value = true
  target.value = null
  const s = src.value
  const sub = subtitles.value.find(m => m.Index === subIdx.value)
  const burn = sub && IMAGE_SUBS.has(String(sub.Codec).toLowerCase()) ? sub.Index : undefined
  const r = forceTranscode.value ? { kind: 'hls' as const, videoCopy: false, audioIndex: curAudio.value ?? undefined, burnSub: burn, why: '已手动选择' } : pickRoute(s, audioIdx.value ?? undefined, burn)
  plan.value = r
  if (r.kind === 'direct') {
    // Resolve the 115 link once and play from the CDN itself, so seeks don't go back through the gateway.
    const ask = srcIdx.value === 0 && firstLink ? firstLink : api<{ url: string }>(`/v1/embyadmin/stream/${encodeURIComponent(it.value.id)}/link?source=${encodeURIComponent(s.Id)}`, { timeoutMs: 30000 })
    firstLink = null
    const link = await ask.catch(e => { fatal.value = { title: '未能获取播放地址', detail: errText(e) }; return null })
    mark('link')
    if (!alive || !link) return
    // #t= makes the element start there: no first read at 0 followed by a seek.
    v.src = (link.url || mediaUrl(`/emby/Videos/${it.value.id}/stream?static=true&MediaSourceId=${encodeURIComponent(s.Id)}`)) + (at > 0 ? `#t=${at.toFixed(2)}` : '')
  } else if (r.kind === 'remux') {
    // A progressive stream that starts at `at` and keeps the file's timestamps: currentTime is the film's
    // position. It has no length of its own, so the duration comes from Emby; a seek outside what has
    // arrived starts a new stream (seekTo).
    if (s.RunTimeTicks) dur.value = s.RunTimeTicks / 1e7
    const q = new URLSearchParams({ source: s.Id, t: at.toFixed(2) })
    if (r.audioIndex != null) q.set('audio', String(r.audioIndex))
    if (r.split) q.set('split', '1')
    const st = await api<{ url: string; start: number; ms?: number }>(`/v1/remux/open/${encodeURIComponent(it.value.id)}?${q}`, { timeoutMs: 45000 })
      .catch(e => { fatal.value = { title: '未能转换音频播放', fix: 'transcode', detail: errText(e) }; return null })
    mark('remux')
    if (!alive || !st || loadSeq !== seq) return
    base.value = st.start
    remuxStartMs.value = st.ms || 0
    v.src = mediaUrl(st.url)
  } else {
    hlsSession = `web${Date.now()}`
    const path = mediaUrl(hlsPath(it.value.id, s, r, hlsSession, DEVICE_ID))
    let Hls: typeof HlsType | null = null
    try { Hls = (await import('hls.js')).default } catch (e) { fatal.value = { title: '未能加载播放组件', detail: errText(e) }; return }
    if (!alive) return
    if (Hls.isSupported()) {
      hls = new Hls({ startPosition: at, maxBufferLength: 30, backBufferLength: 30 })
      hls.on(Hls.Events.ERROR, (_e, d) => {
        if (!d.fatal) return
        console.warn('hls fatal', d.details)
        fatal.value = { title: '转码播放出错', detail: String(d.details) }
        stopHls()
      })
      hls.loadSource(path)
      hls.attachMedia(v)
    } else if (v.canPlayType('application/vnd.apple.mpegurl')) {
      v.src = path
      if (at > 0) v.addEventListener('loadedmetadata', () => rawSeek(v, at), { once: true })
    } else { fatal.value = { title: '这个浏览器不支持转码播放', detail: '需要 HLS 支持（Media Source Extensions）。' }; return }
  }
  v.playbackRate = rate.value
  start(v)
}
function start(v: HTMLVideoElement) {
  v.play().catch(e => {
    if (e.name !== 'NotAllowedError' || v.muted) return // AbortError: a newer load took over
    v.muted = true
    autoMuted.value = true
    v.play().catch(e2 => console.info('autoplay blocked:', e2.name))
  })
}
function unmute() { v().muted = false; autoMuted.value = false; if (v().volume === 0) v().volume = 0.5 }
const reload = () => load(video.value ? base.value + video.value.currentTime : 0)

function fromStart() {
  resumed.value = 0
  seekTo(0)
}
function dismissResumed() { resumed.value = 0; clearTimeout(resumedTimer) }

// ---------- subtitles ----------
function clearSubs() {
  subGen++
  embedded?.close()
  embedded = null
  if (ownTrack) for (const c of Array.from(ownTrack.cues || [])) ownTrack.removeCue(c)
  if (ass) { ass.destroy(); ass = null }
  vttUrl.value = ''
  cueHtml.value = []
  subNote.value = ''
  textTrack = null
  online.value = null
  if (blobUrl) { URL.revokeObjectURL(blobUrl); blobUrl = '' }
}
// 字幕时间偏移 (player/subOffset.ts): applied live to the ASS renderer and the text cues, remembered per item
const { offset: subOffset, nudge: nudgeSubs, reset: resetSubOffset } = useSubOffset(() => props.id, applySubOffset, t => { showFlash(t); poke() })
// Subtitles are in film time; a remux stream's clock starts at `base`, so both shifts go together.
const subShift = () => subOffset.value - base.value
function applySubOffset(_o?: number) {
  if (ass) setAssOffset(ass, subShift(), !!video.value?.paused)
  if (textTrack) { shiftCues(textTrack, subShift()); paintCues() }
}
watch(base, () => applySubOffset())
function paintCues() {
  const t = textTrack, el = video.value
  if (!t || !el) return
  const now = el.currentTime
  cueHtml.value = Array.from(t.cues || []).filter(c => c.startTime <= now && c.endTime > now).map(c => {
    const box = document.createElement('div')
    box.appendChild((c as VTTCue).getCueAsHTML())
    return box.innerHTML
  })
}
const subPath = (m: Stream, ext: string) => mediaUrl(`/emby/Videos/${it.value.id}/${src.value.Id}/Subtitles/${m.Index}/Stream.${ext}`)

async function chooseSub(index: number | null) {
  const prev = subIdx.value
  subIdx.value = index
  clearSubs()
  const m = subtitles.value.find(x => x.Index === index)
  const wasBurn = prev != null && IMAGE_SUBS.has(String(subtitles.value.find(x => x.Index === prev)?.Codec).toLowerCase())
  if (!m) { if (wasBurn) reload(); return }
  const codec = String(m.Codec || '').toLowerCase()
  if (IMAGE_SUBS.has(codec)) { reload(); return } // burned in by Emby
  if (wasBurn) reload()
  if (!TEXT_SUBS.has(codec)) { subNote.value = '这种字幕格式不能在网页里显示'; return }
  if (!m.IsExternal) { chooseEmbedded(m); return }
  if ((codec === 'ass' || codec === 'ssa') && assSupported()) {
    if (cjk === undefined) cjk = await pickCjkFont() // first time: the browser asks for font access (this is a click)
    if (cjk) {
      subBusy.value = '正在加载字幕'
      try {
        const fonts = streams(src.value, 'Attachment').filter(a => a.DeliveryUrl).map(a => mediaUrl('/emby' + a.DeliveryUrl!.replace(/[?&]api_key=[^&]*/i, '')))
        const inst = await renderAss(video.value!, subPath(m, 'ass'), fonts, cjk, subShift())
        if (subIdx.value !== index) { inst.destroy(); return }
        ass = inst
      } catch (e) { console.warn('ASS render failed, using text', e); subNote.value = '特效字幕加载失败，按纯文本显示'; vttUrl.value = subPath(m, 'vtt') }
      finally { subBusy.value = '' }
      return
    }
    subNote.value = '没有字体权限，特效字幕按纯文本显示'
  }
  vttUrl.value = subPath(m, 'vtt')
}
// An embedded track, read by the server from where the player is (player/embedded.ts): the ASS renderer (or the
// text cues) starts with the header and takes the events as they arrive; a seek moves the reading (seekTo).
async function chooseEmbedded(m: Stream) {
  const index = m.Index, codec = String(m.Codec || '').toLowerCase()
  const gen = subGen
  let useAss = (codec === 'ass' || codec === 'ssa') && assSupported()
  if (useAss && cjk === undefined) cjk = await pickCjkFont() // first time: the browser asks for font access (this is a click)
  if (gen !== subGen) return
  if (useAss && !cjk) { useAss = false; subNote.value = '没有字体权限，特效字幕按纯文本显示' }
  subBusy.value = '正在读取字幕'
  const t0 = performance.now()
  const id = it.value.id, source = src.value.Id
  let pending: string[] | null = [] // events that came before the renderer was ready
  let inst: JASSUBType | null = null
  const stale = () => gen !== subGen || !alive
  const take = (lines: string[]) => {
    if (inst) { addAssEvents(inst, lines, !!video.value?.paused).catch(e => console.warn('ASS events not added', e)); return }
    const t = ownTrack!
    for (const l of lines) {
      const c = assCue(l)
      if (c) t.addCue(new VTTCue(vttSeconds(c.a), vttSeconds(c.b), c.text))
    }
    shiftCues(t, subShift()) // the new cues get the offset; the others keep theirs
    paintCues()
  }
  embedded = openEmbedded(id, source, index, base.value + (video.value?.currentTime || 0), {
    async header(text) {
      if (useAss && cjk) {
        const fonts = streams(src.value, 'Attachment').map((_, i) => mediaUrl(`/v1/remux/sub/${encodeURIComponent(id)}/font/${i}?source=${encodeURIComponent(source)}`))
        try { inst = await renderAss(video.value!, { content: text }, fonts, cjk, subShift()) } catch (e) { console.warn('ASS render failed, using text', e); subNote.value = '特效字幕加载失败，按纯文本显示' }
        if (stale()) { inst?.destroy(); inst = null; return }
        ass = inst
      }
      if (!inst) {
        if (!ownTrack) ownTrack = video.value!.addTextTrack('subtitles')
        useTrack(ownTrack)
      }
      const early = pending!
      pending = null
      if (early.length) take(early)
    },
    lines(lines) {
      if (stale()) return
      if (subBusy.value) { subBusy.value = ''; console.info(`embedded subtitle: first events after ${Math.round(performance.now() - t0)} ms`) }
      if (pending) pending.push(...lines)
      else take(lines)
    },
    error(msg) {
      if (stale()) return
      subBusy.value = ''
      subNote.value = `未能读取字幕：${msg}`
    },
  })
}
function onTrackLoad(e: Event) {
  subBusy.value = ''
  useTrack((e.target as HTMLTrackElement).track)
}
function useTrack(t: TextTrack) {
  t.mode = 'hidden'
  textTrack = t
  if (subOffset.value || base.value) { shiftCues(t, subShift()); paintCues() }
  t.oncuechange = () => {
    const out: string[] = []
    for (const c of Array.from(t.activeCues || [])) {
      const box = document.createElement('div')
      box.appendChild((c as VTTCue).getCueAsHTML())
      out.push(box.innerHTML)
    }
    cueHtml.value = out
  }
}
function onTrackError() { subBusy.value = ''; subNote.value = '未能加载字幕'; vttUrl.value = '' }
// An online subtitle (/v1/subs/file?path=<source>): ASS through the ASS renderer when it can, everything else as
// WebVTT for the cue renderer (converted here: the <track> reads only WebVTT).
async function chooseOnline(o: OnlinePick) {
  if (onlineBusy.value) return
  const wasBurn = subIdx.value != null && IMAGE_SUBS.has(String(subtitles.value.find(x => x.Index === subIdx.value)?.Codec).toLowerCase())
  const url = mediaUrl(`/v1/subs/file?path=${encodeURIComponent(o.source)}`)
  const fmt = o.format.toLowerCase()
  onlineBusy.value = o.source
  try {
    let inst: JASSUBType | null = null
    let vtt = ''
    let note = ''
    if ((fmt === 'ass' || fmt === 'ssa') && assSupported()) {
      if (cjk === undefined) cjk = await pickCjkFont()
      if (cjk) {
        try { inst = await renderAss(video.value!, url, [], cjk, subShift()) } catch (e) { console.warn('online ASS render failed, using text', e); note = '特效字幕加载失败，按纯文本显示' }
      } else note = '没有字体权限，特效字幕按纯文本显示'
    }
    if (!inst) {
      const r = await fetch(url)
      if (!r.ok) throw new Error(r.status === 413 ? '字幕文件太大' : `HTTP ${r.status}`)
      vtt = toVtt(await r.text())
    }
    if (!alive) { inst?.destroy(); return }
    subIdx.value = null
    clearSubs()
    if (wasBurn) reload()
    online.value = o
    subNote.value = note
    if (inst) ass = inst
    else { blobUrl = URL.createObjectURL(new Blob([vtt], { type: 'text/vtt' })); vttUrl.value = blobUrl }
    toast(`已加载字幕：${o.name}`)
  } catch (e) {
    console.warn('online subtitle failed', o.source, errText(e))
    toast(`未能加载字幕：${errText(e)}`, true)
  } finally { onlineBusy.value = '' }
}
watch(panel, p => { if (p !== 'subs') subView.value = 'main' })
function pickDefaultSub() {
  // Only external tracks automatically: an embedded track has the server read the whole file from 115.
  const ext = subtitles.value.filter(m => m.IsExternal && TEXT_SUBS.has(String(m.Codec).toLowerCase()))
  const zh = ext.find(m => /^(chi|zho|chs|cht|zh)/i.test(m.Language || '') || /中|简|繁/.test(m.DisplayTitle || ''))
  const def = ext.find(m => m.Index === src.value.DefaultSubtitleStreamIndex) || zh
  if (def) chooseSub(def.Index)
}

// ---------- controls ----------
const v = () => video.value!
function togglePlay() {
  if (!video.value) return
  if (v().paused) { start(v()); showFlash('', 'play') }
  else { v().pause(); showFlash('', 'pause') }
}
function seekTo(t: number) {
  if (!dur.value) return
  if (resumed.value && t !== 0) dismissResumed()
  t = Math.min(Math.max(0, t), dur.value - 1)
  target.value = t
  cur.value = t
  embedded?.at(t)
  if (plan.value.kind === 'remux' && !inBuffer(t - base.value)) {
    // outside what the stream has delivered: a new stream from there, once the seeking settles
    clearTimeout(remuxSeek)
    remuxSeek = window.setTimeout(() => load(t), 300)
    return
  }
  v().currentTime = t - base.value
  if (v().paused && !v().ended) start(v()) // a seek plays from there
}
let remuxSeek = 0
// A remux stream reports only what has arrived so far: its length comes from Emby (set in load).
const onDuration = () => { const d = v().duration; if (plan.value.kind !== 'remux' && d > 0 && isFinite(d)) dur.value = d }
function inBuffer(t: number) {
  const b = v().buffered
  for (let i = 0; i < b.length; i++) if (b.start(i) <= t && t < b.end(i) - 1) return true
  return false
}
function seekBy(d: number) {
  if (!dur.value) return
  seekTo((target.value ?? base.value + v().currentTime) + d)
  seekAcc += d
  clearTimeout(seekAccTimer)
  seekAccTimer = window.setTimeout(() => { seekAcc = 0 }, 800)
  showFlash(`${seekAcc > 0 ? '+' : ''}${seekAcc} 秒`)
  poke()
}
function setVolume(x: number) {
  const el = v()
  el.volume = Math.min(1, Math.max(0, x))
  el.muted = el.volume === 0
}
const toggleMute = () => { autoMuted.value = false; v().muted = !v().muted; if (!v().muted && v().volume === 0) v().volume = 0.5 }
function setRate(r: number) { rate.value = r; v().playbackRate = r; panel.value = '' }
async function toggleFull() {
  if (document.fullscreenElement) await document.exitFullscreen()
  else if (root.value?.requestFullscreen) await root.value.requestFullscreen().catch(e => console.warn('fullscreen', e))
  else (v() as any).webkitEnterFullscreen?.()
}
async function togglePip() {
  try { document.pictureInPictureElement ? await document.exitPictureInPicture() : await v().requestPictureInPicture() } catch (e) { console.warn('pip', e) }
}
function chooseAudio(i: number) { if (i === curAudio.value) return; audioIdx.value = i; panel.value = ''; reload() }
function chooseSource(i: number) { if (i === srcIdx.value) return; srcIdx.value = i; audioIdx.value = null; clearSubs(); subIdx.value = null; panel.value = ''; reload() }
function setTranscode(on: boolean) { if (forceTranscode.value === on) return; forceTranscode.value = on; panel.value = ''; reload() }
function setSubSize(x: number) { subSize.value = x; localStorage.setItem('mh_sub_size', String(x)) }

// progress bar: the bar follows the pointer; the seek happens on release (and is coalesced anyway)
const bar = ref<HTMLElement>()
const at = (e: PointerEvent) => { const r = bar.value!.getBoundingClientRect(); return { x: e.clientX - r.left, t: Math.min(Math.max(0, (e.clientX - r.left) / r.width), 1) * dur.value } }
function barDown(e: PointerEvent) { if (!dur.value) return; bar.value!.setPointerCapture(e.pointerId); scrub.value = at(e).t }
function barMove(e: PointerEvent) { const p = at(e); hoverX.value = p.x; if (scrub.value != null) scrub.value = p.t }
function barUp() { if (scrub.value == null) return; seekTo(scrub.value); scrub.value = null; poke() }
const hoverT = computed(() => hoverX.value == null || !bar.value ? 0 : (hoverX.value / bar.value.clientWidth) * dur.value)

// picture: mouse click = play/pause, double click = fullscreen; touch tap = chrome, double tap a side = ±10 s, hold = 2×
let clickTimer = 0
let lastTap = 0
let holdTimer = 0
let held = false
function stagePointerDown(e: PointerEvent) {
  if (e.pointerType !== 'touch') return
  held = false
  holdTimer = window.setTimeout(() => { held = true; v().playbackRate = 2; showFlash('2× 快进中') }, 500)
}
function stagePointerUp(e: PointerEvent) {
  clearTimeout(holdTimer)
  if (e.pointerType !== 'touch') return
  if (held) { held = false; v().playbackRate = rate.value; return }
  const now = Date.now()
  const w = (e.currentTarget as HTMLElement).clientWidth
  if (now - lastTap < 280) {
    clearTimeout(clickTimer)
    if (e.offsetX < w * 0.35) seekBy(-10)
    else if (e.offsetX > w * 0.65) seekBy(10)
    lastTap = 0
    return
  }
  lastTap = now
  clickTimer = window.setTimeout(() => { if (idle.value || !playing.value) poke(); else idle.value = true }, 280)
}
function stageClick(e: MouseEvent) {
  if ((e as PointerEvent).pointerType === 'touch') return
  if (panel.value) { panel.value = ''; return }
  clearTimeout(clickTimer)
  clickTimer = window.setTimeout(togglePlay, 220)
}
function stageDbl(e: MouseEvent) { if ((e as PointerEvent).pointerType === 'touch') return; clearTimeout(clickTimer); toggleFull() }

function onKey(e: KeyboardEvent) {
  if (!video.value || e.metaKey || e.ctrlKey || e.target instanceof HTMLInputElement) return
  const k = e.key
  if (k === ' ' || k === 'k') { e.preventDefault(); togglePlay() }
  else if (k === 'ArrowLeft') { e.preventDefault(); seekBy(-10) }
  else if (k === 'ArrowRight') { e.preventDefault(); seekBy(10) }
  else if (k === 'ArrowUp') { e.preventDefault(); setVolume(v().volume + 0.1); showFlash(`音量 ${Math.round(v().volume * 100)}%`) }
  else if (k === 'ArrowDown') { e.preventDefault(); setVolume(v().volume - 0.1); showFlash(`音量 ${Math.round(v().volume * 100)}%`) }
  else if (k === 'f') toggleFull()
  else if (k === 'm') toggleMute()
  else if (k === 'Escape' && panel.value) panel.value = ''
  else if (k === ']' || k === '[') { const i = SPEEDS.indexOf(rate.value) + (k === ']' ? 1 : -1); if (SPEEDS[i]) { setRate(SPEEDS[i]); showFlash(`${SPEEDS[i]}×`) } }
  else return
  poke()
}

// ---------- element events ----------
// Stall watchdog: 115 refuses a link that gets too many connections (403), and the element then waits
// forever without an error. After 12 s with no data while it should be playing, say so and offer a new link.
let lastData = Date.now()
const markData = () => { lastData = Date.now() }
// A badly interleaved file (see plan.ts) crawls in direct play: a second of picture now and then while data keeps
// arriving, so neither the waiting state lasts nor the watchdog below fires. What shows it: over 10 s of play,
// under 5 s of progress, almost nothing buffered at the position, and data far past it (30 s+) still growing.
// Then the file is remembered and played through the server's split remux from where it is.
function farEnd(el: HTMLVideoElement) {
  const t = el.currentTime, b = el.buffered
  let here = 0, far = 0
  for (let i = 0; i < b.length; i++) {
    if (b.start(i) <= t + 0.5 && b.end(i) >= t) here = b.end(i) - t
    else if (b.start(i) > t + 30) far = Math.max(far, b.end(i))
  }
  return here < 3 ? far : 0
}
let crawl: { at: number; t: number; far: number }[] = []
function interleaveStall(el: HTMLVideoElement) {
  if (el.paused || el.seeking) { crawl = []; return false }
  crawl.push({ at: Date.now(), t: el.currentTime, far: farEnd(el) })
  while (crawl.length && Date.now() - crawl[0].at > 10500) crawl.shift()
  const a = crawl[0], z = crawl[crawl.length - 1]
  if (!a || z.at - a.at < 9500 || z.t < a.t) return false // not 10 s of play yet, or a seek back
  return z.t - a.t < 5 && a.far > 0 && z.far - a.far > 0.5
}
const stallTimer = window.setInterval(() => {
  const el = video.value
  if (!el || fatal.value || plan.value.kind === 'hls' || !el.getAttribute('src')) return
  if (plan.value.kind === 'direct' && interleaveStall(el)) {
    const t = filmTime(el)
    console.warn('direct play: badly interleaved file, switching to the split remux', { t })
    crawl = []
    markInterleaved(src.value)
    toast('这个文件的声音和画面在文件里相距很远，浏览器读不过来，已改由服务器重新封装播放')
    load(t)
    return
  }
  // the remux of such a file without split stalls too (one reader jumping between the two places)
  if (plan.value.kind === 'remux' && !plan.value.split && waiting.value && !el.paused && Date.now() - lastData > 12000) {
    const t = filmTime(el)
    console.warn('remux stalled, trying the split remux', { t })
    markInterleaved(src.value)
    load(t)
    return
  }
  if (waiting.value && !el.paused && Date.now() - lastData > 12000) {
    console.warn('direct play stalled', { t: filmTime(el), ready: el.readyState, net: el.networkState })
    fatal.value = { title: '115 未返回数据', detail: '12 秒内没有收到视频数据，链接可能已失效或被限流。重新连接将获取新的链接。', stall: true }
  }
}, 2000)
function onTime() {
  markData()
  const el = v()
  if (el.readyState === 0) return // between streams (teardown): keep the bar where playback resumes
  if (target.value != null) {
    // landed when the element plays near the target (not merely reporting the pending value)
    if (el.seeking || Math.abs(filmTime(el) - target.value) > 1.5) return
    target.value = null
  }
  cur.value = filmTime(el)
  const b = el.buffered
  for (let i = 0; i < b.length; i++) if (b.start(i) <= el.currentTime + 0.5 && b.end(i) >= el.currentTime) { buffered.value = base.value + b.end(i); break }
}
function onPlaying() {
  waiting.value = false
  if (fatal.value?.stall) fatal.value = null // the data came after all (a new file's first read waits on Emby's probe)
  playing.value = true
  if (!started) {
    if (!('frame' in marks)) { mark('frame'); console.info('play startup', JSON.stringify(marks)) }
    started = true
    report('start')
    reportTimer = window.setInterval(() => { if (!video.value?.paused) report('progress') }, 10000)
  }
}
function onPause() { playing.value = false; if (started) report('progress') }
function onEnded() {
  playing.value = false
  report('stop'); started = false; clearInterval(reportTimer)
  if (nextId.value) {
    upNext.value = 8
    upNextTimer = window.setInterval(() => { if (--upNext.value <= 0) { clearInterval(upNextTimer); playNext() } }, 1000)
  }
}
let lastDecodeRecover = 0
let lastRemuxRecover = 0
function onError() {
  const el = v()
  if (!el.error || hls) return
  waiting.value = false
  const why = `MediaError ${el.error.code}${el.error.message ? `：${el.error.message}` : ''}`
  if (plan.value.kind === 'remux' && el.error.code === MediaError.MEDIA_ERR_NETWORK && Date.now() - lastRemuxRecover > 60000) {
    // The converted stream broke off (the server restarted, or the connection dropped): open it again where it
    // stopped, once a minute at most, and say so. A second break within the minute stops with the card.
    lastRemuxRecover = Date.now()
    const t = filmTime(el)
    console.warn('remux stream broke off, reopening', { t, why })
    toast(`与服务器的连接中断，已从 ${fmt(t)} 继续播放`)
    load(t)
    return
  }
  if (plan.value.kind === 'remux') { fatal.value = { title: '未能转换音频播放', fix: 'transcode', detail: `${why}\n${describe.value}\n转码播放由 Emby 重新编码画面和声音，启动较慢。` }; return }
  if (plan.value.kind !== 'direct') { fatal.value = { title: '播放失败', detail: why }; return }
  if (el.error.code === MediaError.MEDIA_ERR_DECODE) {
    // The browser's decoder gave up on a frame (seen with 4K HDR HEVC). Picking up just past that point usually
    // plays on; it is said in a toast. A second failure within a minute stops with the card instead.
    const t = el.currentTime
    if (Date.now() - lastDecodeRecover > 60000) {
      lastDecodeRecover = Date.now()
      console.warn('direct play decode error, resuming past it', { t, why })
      toast(`画面解码出错，已从 ${fmt(t + 2)} 继续播放`)
      load(t + 2)
      return
    }
    fatal.value = { title: '浏览器无法解码这段画面', fix: 'transcode', detail: `${why}\n${describe.value}\n一分钟内第二次解码出错。转码播放由服务器重新编码画面，可以避开这个问题。` }
    return
  }
  fatal.value = el.error.code === MediaError.MEDIA_ERR_SRC_NOT_SUPPORTED
    ? { title: '浏览器不支持这个文件', fix: 'transcode', detail: `${why}\n${describe.value}` }
    : { title: '读取视频数据失败', detail: `${why}\n115 链接可能已过期，重新连接将获取新的链接。` }
}
const onVolume = () => { volume.value = v().volume; muted.value = v().muted; localStorage.setItem('mh_volume', String(v().volume)) }
const onFull = () => { full.value = !!document.fullscreenElement }
const onHide = () => { if (started) report('stop') }
function playNext() { clearInterval(upNextTimer); upNext.value = 0; router.replace(`/play/${nextId.value}`) }
const cancelNext = () => { clearInterval(upNextTimer); upNext.value = 0 }

onMounted(async () => {
  document.addEventListener('keydown', onKey)
  document.addEventListener('fullscreenchange', onFull)
  window.addEventListener('pagehide', onHide)
  const el = video.value!
  el.volume = Math.min(1, Math.max(0, volume.value))
  undoSeek = coalesceSeeks(el)
  poke()
  firstLink = takeLink(props.id) // warmed by the detail page when it came from there
  firstLink.catch(() => {}) // reported when load() awaits it
  // Streams come from Emby's analysis of the file, which takes seconds the first time an episode is opened;
  // direct play starts without them and only switches route if they show the browser can't play the file.
  // Asked once the link is in: Emby's probe goes through the same OpenList, which takes 2 requests a second.
  const streamsP = firstLink.catch(() => null).then(() =>
    api<{ sources: Source[]; playSession: string }>(`/v1/embyadmin/play/${encodeURIComponent(props.id)}/sources`, { timeoutMs: 60000 }))
  streamsP.catch(() => {}) // handled below once the item is in
  try { info.value = { ...(await api(`/v1/embyadmin/play/${encodeURIComponent(props.id)}`, { timeoutMs: 30000 })), sources: [] } } catch (e) { err.value = { title: '未能打开这个条目', detail: errText(e) }; return }
  mark('info')
  if (!alive) return
  streamsP.then(async r => {
    mark('streams')
    if (!alive) return
    info.value = { ...info.value, sources: r.sources || [], playSession: r.playSession }
    if (!sources.value.length) { subNote.value = 'Emby 没有返回文件信息，音轨和字幕不能切换'; return }
    await nextTick()
    pickDefaultSub()
    if (plan.value.kind === 'direct' && pickRoute(src.value, audioIdx.value ?? undefined).kind !== 'direct') reload()
  }).catch(e => { console.warn('streams:', errText(e)); subNote.value = `未能读取音轨和字幕：${errText(e)}` })
  const resume = (info.value.position || 0) / 1e7
  if (resume > 30) {
    resumed.value = resume
    resumedTimer = window.setTimeout(dismissResumed, 8000)
  }
  load(resume > 30 ? resume : 0)
  if (it.value.type === 'Episode' && it.value.seriesId) {
    api(`/v1/emby/item/${it.value.seriesId}`).then(r => {
      // Regular seasons first, 特别篇 last: 下一集 doesn't run into specials.
      seasonList.value = (r.seasons || []).filter((x: any) => x.episodes?.length).sort((a: any, b: any) => (a.season || 1e9) - (b.season || 1e9))
    }).catch(e => console.warn('episodes:', errText(e)))
  }
})
onBeforeUnmount(() => {
  alive = false
  clearSubs()
  teardown()
  undoSeek?.()
  for (const t of [idleTimer, flashTimer, clickTimer, holdTimer, seekAccTimer, resumedTimer, panelTimer, remuxSeek]) clearTimeout(t)
  clearInterval(stallTimer)
  clearInterval(upNextTimer)
  document.removeEventListener('keydown', onKey)
  document.removeEventListener('fullscreenchange', onFull)
  window.removeEventListener('pagehide', onHide)
})
// 返回 leads to the title's own page (the series for an episode), wherever the player was opened from. When
// that page is the previous entry, go back to it so it keeps its scroll position; otherwise replace the player.
const home = computed(() => info.value ? `/item/${it.value.type === 'Episode' && it.value.seriesId ? it.value.seriesId : props.id}` : '/library')
const back = () => (history.state?.back === home.value ? router.back() : router.replace(home.value))
const problem = computed(() => err.value || fatal.value)
function copyProblem() {
  const p = problem.value
  if (!p) return
  const where = [`条目 ${props.id}`, info.value ? title.value : '', info.value ? routeText.value : '', new Date().toLocaleString('zh-CN')].filter(Boolean).join(' · ')
  navigator.clipboard?.writeText([p.title, p.detail, where].filter(Boolean).join('\n')).then(() => toast('已复制错误信息'), () => toast('未能复制', true))
}
</script>

<template>
  <div ref="root" class="player" :class="{ idle: !shown }" @mousemove="poke">
    <video
      ref="video" playsinline preload="auto" :style="{ objectFit: fit }"
      @timeupdate="onTime" @loadedmetadata="mark('meta')" @durationchange="onDuration" @playing="onPlaying" @pause="onPause" @ended="onEnded"
      @waiting="waiting = true; markData()" @progress="markData" @canplay="waiting = false" @seeking="waiting = true" @seeked="waiting = false"
      @volumechange="onVolume" @error="onError"
    >
      <track v-if="vttUrl" :key="vttUrl" kind="subtitles" :src="vttUrl" default @load="onTrackLoad" @error="onTrackError" />
    </video>

    <!-- picture layer: gestures, centre feedback, subtitles -->
    <div class="stage" @pointerdown="stagePointerDown" @pointerup="stagePointerUp" @click="stageClick" @dblclick="stageDbl" />
    <div class="cues" :class="{ lift: shown }" :style="{ '--sub-scale': subSize }" aria-live="off">
      <div v-for="(c, i) in cueHtml" :key="i" class="cue" v-html="c" />
    </div>
    <div v-if="waiting && !problem" class="spin"><LoaderCircle :size="54" :stroke-width="1.5" /></div>
    <Transition name="pop">
      <div v-if="flash" :key="flash.key" class="flash">
        <Play v-if="flash.icon === 'play'" :size="40" fill="currentColor" />
        <Pause v-else-if="flash.icon === 'pause'" :size="40" fill="currentColor" />
        <span v-else>{{ flash.text }}</span>
      </div>
    </Transition>

    <!-- top -->
    <header class="top">
      <button class="ib" aria-label="返回" @click="back"><ArrowLeft :size="26" /></button>
      <div class="ttl">
        <div class="t1 ellipsis">{{ title }}</div>
        <div v-if="subtitle" class="t2 ellipsis">{{ subtitle }}</div>
      </div>
      <AppPlay corner :id="id" :at="() => shownTime" @open="video?.pause()" />
      <span v-if="subBusy" class="chip"><LoaderCircle :size="14" class="rot" />{{ subBusy }}</span>
      <span v-else-if="subNote" class="chip">{{ subNote }}</span>
      <div v-if="conv" class="conv" tabindex="0" :aria-label="`${conv.title}：${conv.why}`">
        <span class="chip"><AudioLines :size="14" />{{ conv.tag }}</span>
        <div class="conv-p" role="tooltip">
          <b>{{ conv.title }}</b>
          <dl><dt>原因</dt><dd>{{ conv.why }}</dd><dt>方式</dt><dd>{{ conv.how }}</dd><dt>状态</dt><dd>{{ conv.state }}</dd></dl>
        </div>
      </div>
    </header>

    <!-- bottom -->
    <footer v-if="info && !err" class="bot" @click.stop>
      <Transition name="pop">
        <div v-if="autoMuted" class="resume">浏览器限制自动播放声音，当前为静音<span class="sep">·</span><button @click="unmute">开启声音</button></div>
        <div v-else-if="resumed" class="resume">从 <b class="tnum">{{ fmt(resumed) }}</b> 继续播放<span class="sep">·</span><button @click="fromStart">从头播放</button></div>
      </Transition>
      <div class="seek">
        <div ref="bar" class="bar" @pointerdown="barDown" @pointermove="barMove" @pointerup="barUp" @pointerleave="hoverX = null">
          <div class="rail">
            <div class="buf" :style="{ width: `${dur ? (buffered / dur) * 100 : 0}%` }" />
            <div class="fill" :style="{ width: `${dur ? (shownTime / dur) * 100 : 0}%` }" />
          </div>
          <div class="knob" :style="{ left: `${dur ? (shownTime / dur) * 100 : 0}%` }" />
          <div v-if="hoverX != null && dur" class="tip tnum" :style="{ left: `${hoverX}px` }">{{ fmt(scrub ?? hoverT) }}</div>
        </div>
        <span class="left tnum">{{ dur ? `-${fmt(dur - shownTime)}` : '' }}</span>
      </div>
      <div class="ctl">
        <button class="ib" :aria-label="playing ? '暂停' : '播放'" @click="togglePlay"><Pause v-if="playing" :size="30" fill="currentColor" /><Play v-else :size="30" fill="currentColor" /></button>
        <button class="ib ten" aria-label="后退 10 秒" @click="seekBy(-10)"><RotateCcw :size="28" /><b>10</b></button>
        <button class="ib ten" aria-label="前进 10 秒" @click="seekBy(10)"><RotateCw :size="28" /><b>10</b></button>
        <div class="vol">
          <button class="ib" aria-label="静音" @click="toggleMute"><VolumeX v-if="muted || volume === 0" :size="28" /><Volume1 v-else-if="volume < 0.5" :size="28" /><Volume2 v-else :size="28" /></button>
          <input class="vr" type="range" min="0" max="1" step="0.02" :value="muted ? 0 : volume" aria-label="音量" @input="setVolume(+($event.target as HTMLInputElement).value)">
        </div>
        <span class="time tnum hide-sm">{{ fmt(shownTime) }} / {{ fmt(dur) }}</span>
        <div class="mid ellipsis hide-sm">{{ title }}<span v-if="it.type === 'Episode'" class="dim"> · S{{ it.season }}:E{{ it.episode }}</span></div>
        <button v-if="nextId" class="ib" aria-label="下一集" title="下一集" @click="playNext"><SkipForward :size="28" fill="currentColor" /></button>
        <div v-if="allEps.length > 1" class="pw" @pointerenter="hoverIn('eps', $event)" @pointerleave="hoverOut">
          <button class="ib" :class="{ on: panel === 'eps' }" aria-label="选集" @click="tapPanel('eps', $event)"><ListVideo :size="28" /></button>
          <Transition name="pop">
            <div v-if="panel === 'eps'" class="panel eps"><section class="pc">
              <h4>选集</h4>
              <div v-if="seasonList.length > 1" class="chips">
                <button v-for="x in seasonList" :key="x.season" :class="{ sel: x.season === epSeason }" @click="epSeason = x.season">{{ seasonLabel(x.season) }}</button>
              </div>
              <div ref="epList" class="pl">
              <button v-for="e in shownEps" :key="e.id" class="epi" :class="{ cur: e.id === it.id }" @click="chooseEp(e.id)" @pointerenter="e.id !== it.id && warmLink(e.id)">
                <span class="th"><Img :src="embyImg(e.image, 320)" ratio="16 / 9" /></span>
                <span class="tx">
                  <span class="n tnum">{{ e.episode != null ? `第 ${e.episode} 集` : '特别篇' }}<em v-if="e.id === it.id">正在播放</em><em v-else-if="e.watched" class="w">已看</em></span>
                  <span class="t ellipsis">{{ e.name }}</span>
                </span>
              </button>
              </div>
            </section></div>
          </Transition>
        </div>
        <div class="pw" @pointerenter="hoverIn('subs', $event)" @pointerleave="hoverOut">
          <button class="ib" :class="{ on: panel === 'subs' }" aria-label="音频和字幕" @click="tapPanel('subs', $event)"><Captions :size="28" /></button>
          <Transition name="pop">
            <div v-if="panel === 'subs'" class="panel two" :class="{ online: subView === 'online' }">
              <Transition :name="subView === 'online' ? 'sv-in' : 'sv-out'" mode="out-in">
              <OnlineSubs v-if="subView === 'online'" :item-id="it.id" :item="it" :current="online?.source || ''" :loading="onlineBusy" @pick="chooseOnline" @back="subView = 'main'" />
              <div v-else class="pv">
              <section class="pc">
                <h4>音频</h4>
                <div class="pl">
                  <button v-for="a in audios" :key="a.Index" class="opt" :class="{ sel: a.Index === curAudio }" @click="chooseAudio(a.Index)"><Check :size="16" class="ck" /><span class="ellipsis">{{ streamLabel(a) }}</span></button>
                </div>
                <p v-if="audios.length > 1" class="hint">选择非默认音轨时将转码音频</p>
              </section>
              <section class="pc">
                <h4 class="hh">字幕<button class="hl" @click="subView = 'online'">在线字幕<ChevronRight :size="16" /></button></h4>
                <div class="pl">
                <button class="opt" :class="{ sel: subIdx == null && !online }" @click="chooseSub(null)"><Check :size="16" class="ck" />关闭</button>
                <button v-if="online" class="opt sel" :title="online.name" @click="subView = 'online'"><Check :size="16" class="ck" /><span class="ellipsis">{{ online.name }}</span><em>在线</em></button>
                <button v-for="s in subtitles" :key="s.Index" class="opt" :class="{ sel: s.Index === subIdx }" @click="chooseSub(s.Index)">
                  <Check :size="16" class="ck" /><span class="ellipsis">{{ streamLabel(s) }}</span>
                  <em v-if="IMAGE_SUBS.has(String(s.Codec).toLowerCase())">转码</em><em v-else-if="!s.IsExternal">内嵌</em>
                </button>
                </div>
                <div class="chips sz"><span>大小</span><button v-for="x in [0.8, 1, 1.25, 1.5]" :key="x" :class="{ sel: subSize === x }" @click="setSubSize(x)">{{ SUB_SIZES[x] }}</button></div>
                <SubTiming :offset="subOffset" @nudge="nudgeSubs" @reset="resetSubOffset" />
              </section>
              </div>
              </Transition>
            </div>
          </Transition>
        </div>
        <div class="pw" @pointerenter="hoverIn('speed', $event)" @pointerleave="hoverOut">
          <button class="ib" :class="{ on: panel === 'speed' }" aria-label="播放速度" @click="tapPanel('speed', $event)"><Gauge :size="28" /></button>
          <Transition name="pop">
            <div v-if="panel === 'speed'" class="panel speed"><section class="pc">
              <h4>播放速度</h4>
              <div class="sp">
                <button v-for="s in SPEEDS" :key="s" :class="{ sel: s === rate }" @click="setRate(s)"><i />{{ s }}×</button>
              </div>
            </section></div>
          </Transition>
        </div>
        <div class="pw" @pointerenter="hoverIn('more', $event)" @pointerleave="hoverOut">
          <button class="ib" :class="{ on: panel === 'more' }" aria-label="播放设置" @click="tapPanel('more', $event)"><SlidersHorizontal :size="26" /></button>
          <Transition name="pop">
            <div v-if="panel === 'more'" class="panel more"><section class="pc"><div class="pl">
              <h4>画面</h4>
              <button class="opt" :class="{ sel: fit === 'contain' }" @click="fit = 'contain'"><Check :size="16" class="ck" />完整显示</button>
              <button class="opt" :class="{ sel: fit === 'cover' }" @click="fit = 'cover'"><Check :size="16" class="ck" />铺满屏幕</button>
              <template v-if="sources.length > 1">
                <h4>版本</h4>
                <button v-for="(s, i) in sources" :key="s.Id" class="opt" :class="{ sel: i === srcIdx }" @click="chooseSource(i)"><Check :size="16" class="ck" /><span class="ellipsis">{{ s.Name || `版本 ${i + 1}` }}</span></button>
              </template>
              <h4>播放方式</h4>
              <button class="opt" :class="{ sel: !forceTranscode }" @click="setTranscode(false)"><Check :size="16" class="ck" />自动</button>
              <button class="opt" :class="{ sel: forceTranscode }" @click="setTranscode(true)"><Check :size="16" class="ck" />转码播放</button>
              <p class="hint">{{ routeText }}<br>{{ describe }}</p>
              <p v-if="!info.report" class="hint">服务端没有登录 Emby 用户，不记录播放进度。</p>
            </div></section></div>
          </Transition>
        </div>
        <button v-if="pipOk" class="ib hide-sm" aria-label="画中画" title="画中画" @click="togglePip"><PictureInPicture2 :size="26" /></button>
        <button class="ib" :aria-label="full ? '退出全屏' : '全屏'" @click="toggleFull"><Minimize v-if="full" :size="28" /><Maximize v-else :size="28" /></button>
      </div>
    </footer>

    <!-- cards -->
    <Transition name="fade"><div v-if="problem" class="scrim" /></Transition>
    <Transition name="pop">
      <div v-if="problem" class="card problem" role="alertdialog" aria-live="assertive">
        <div class="ph"><CircleAlert :size="22" class="pi" /><div class="ct">{{ problem.title }}</div></div>
        <p v-if="problem.detail" class="pd">{{ problem.detail }}</p>
        <div class="row">
          <button v-if="err" class="btn primary" @click="router.go(0)">重试</button>
          <template v-else>
            <template v-if="problem.fix === 'transcode' && !forceTranscode">
              <button class="btn primary" @click="setTranscode(true)">改用转码播放</button>
              <button class="btn" @click="reload">重试</button>
            </template>
            <template v-else>
              <button class="btn primary" @click="reload">重新连接</button>
              <button v-if="!forceTranscode" class="btn" @click="setTranscode(true)">改用转码播放</button>
            </template>
          </template>
          <AppPlay :id="id" :at="() => shownTime" />
          <button class="btn" @click="back">返回</button>
          <button class="btn ghost cp" @click="copyProblem"><Copy :size="15" />复制错误信息</button>
        </div>
      </div>
      <div v-else-if="upNext" class="card next">
        <div class="dim">即将播放下一集</div>
        <div class="row"><button class="btn primary" @click="playNext"><SkipForward :size="16" fill="currentColor" />立即播放（{{ upNext }}）</button><button class="btn" @click="cancelNext">取消</button></div>
      </div>
    </Transition>
  </div>
</template>

<style scoped>
.player { position: fixed; inset: 0; background: #000; color: var(--media-ink); overflow: hidden; user-select: none; -webkit-user-select: none; font-family: var(--font-ui); }
.player.idle { cursor: none; }
video { position: absolute; inset: 0; width: 100%; height: 100%; object-fit: contain; background: #000; }
.stage { position: absolute; inset: 0; z-index: 1; }

/* chrome: top and bottom gradients; both fade together */
.top, .bot { position: absolute; left: 0; right: 0; z-index: 3; transition: opacity var(--dur-in) var(--ease-out), transform var(--dur-in) var(--ease-out); }
.idle .top, .idle .bot { opacity: 0; pointer-events: none; }
.idle .top { transform: translateY(-10px); }
.idle .bot { transform: translateY(10px); }
.top { top: 0; display: flex; align-items: center; gap: 14px; padding: calc(18px + env(safe-area-inset-top)) max(28px, env(safe-area-inset-right)) 64px max(20px, env(safe-area-inset-left)); background: linear-gradient(var(--media-scrim-strong), transparent); }
.ttl { min-width: 0; flex: 1; }
.t1 { font-size: var(--fs-xl); font-weight: 700; text-shadow: var(--media-text-shadow); }
.t2 { font-size: var(--fs-sm); color: var(--media-ink-2); margin-top: 2px; }
.conv { position: relative; margin-left: auto; outline: none; }
.conv .chip { cursor: default; opacity: .75; transition: opacity var(--dur-fast); }
.conv:hover .chip, .conv:focus-visible .chip { opacity: 1; }
.conv-p { position: absolute; right: 0; top: calc(100% + 8px); width: 300px; padding: 12px 14px; border-radius: var(--radius-md); background: var(--media-panel); border: 1px solid var(--media-line); box-shadow: var(--media-shadow); backdrop-filter: blur(18px); -webkit-backdrop-filter: blur(18px); font-size: var(--fs-xs); color: var(--media-ink-2); opacity: 0; visibility: hidden; transform: translateY(-4px); transition: opacity var(--dur-fast), transform var(--dur-fast), visibility var(--dur-fast); z-index: 7; }
.conv:hover .conv-p, .conv:focus-visible .conv-p { opacity: 1; visibility: visible; transform: none; }
.conv-p b { display: block; margin-bottom: 8px; font-size: var(--fs-sm); color: var(--media-ink); }
.conv-p dl { display: grid; grid-template-columns: auto 1fr; gap: 6px 10px; margin: 0; }
.conv-p dt { color: var(--media-ink-3); }
.conv-p dd { margin: 0; line-height: 1.5; }
.chip { display: inline-flex; align-items: center; gap: 6px; font-size: var(--fs-xs); padding: 6px 10px; border-radius: var(--radius-pill); background: var(--media-chip); color: var(--media-ink-2); white-space: nowrap; }
.bot { bottom: 0; padding: 80px max(28px, env(safe-area-inset-right)) calc(18px + env(safe-area-inset-bottom)) max(28px, env(safe-area-inset-left)); background: linear-gradient(transparent, var(--media-scrim-strong)); }

/* icon buttons */
.ib { position: relative; display: inline-grid; place-items: center; width: 48px; height: 48px; border-radius: var(--radius-pill); color: var(--media-ink); background: none; border: 0; cursor: pointer; transition: transform var(--dur-fast) var(--ease-out), background var(--dur-fast); }
.ib:hover, .ib.on { transform: scale(1.12); }
.ib:active { transform: scale(0.96); }
.ten b { position: absolute; font-size: 9px; font-weight: 800; top: 50%; left: 50%; transform: translate(-50%, -42%); }

/* resume line: quiet text above the progress bar */
.resume { display: flex; align-items: center; gap: 8px; margin: 0 0 10px 2px; font-size: var(--fs-sm); color: var(--media-ink-2); }
.resume b { color: var(--media-ink); font-weight: 600; }
.resume .sep { color: var(--media-ink-3); }
.resume button { border: 0; background: none; padding: 0; color: var(--accent); font: inherit; font-weight: 600; cursor: pointer; }
.resume button:hover { text-decoration: underline; }

/* progress */
.seek { display: flex; align-items: center; gap: 16px; margin-bottom: 6px; }
.bar { position: relative; flex: 1; height: 24px; display: flex; align-items: center; cursor: pointer; touch-action: none; }
.rail { position: relative; width: 100%; height: 4px; border-radius: var(--radius-pill); background: var(--media-track); overflow: hidden; transition: height var(--dur-fast) var(--ease-out); }
.bar:hover .rail { height: 7px; }
.buf, .fill { position: absolute; inset: 0 auto 0 0; }
.buf { background: var(--media-ink-3); }
.fill { background: var(--accent); }
.knob { position: absolute; top: 50%; width: 16px; height: 16px; margin: -8px 0 0 -8px; border-radius: 50%; background: var(--accent); box-shadow: 0 0 0 4px color-mix(in srgb, var(--accent) 25%, transparent); transform: scale(0.75); transition: transform var(--dur-fast) var(--ease-out); }
.bar:hover .knob { transform: scale(1); }
.tip { position: absolute; bottom: 30px; transform: translateX(-50%); padding: 4px 8px; border-radius: var(--radius-sm); background: var(--media-panel); border: 1px solid var(--media-line); font-size: var(--fs-sm); white-space: nowrap; pointer-events: none; }
.left { font-size: var(--fs-sm); color: var(--media-ink-2); min-width: 64px; text-align: right; }

/* control row */
.ctl { display: flex; align-items: center; gap: 10px; }
.vol { display: flex; align-items: center; }
.vr { width: 0; opacity: 0; accent-color: var(--accent); transition: width var(--dur-in) var(--ease-out), opacity var(--dur-in); cursor: pointer; }
.vol:hover .vr, .vr:focus { width: 96px; opacity: 1; margin: 0 8px 0 2px; }
.time { font-size: var(--fs-sm); color: var(--media-ink-2); margin-left: 4px; }
.mid { flex: 1; text-align: center; font-size: var(--fs-md); font-weight: 600; padding: 0 12px; }
.dim { color: var(--media-ink-2); font-weight: 400; }

/* panels (popovers above the row) */
.pw { position: relative; }
.panel {
  position: absolute; right: -6px; bottom: calc(100% + 14px); z-index: 6; display: flex;
  /* never taller than the space above the controls, leaving the title bar clear */
  max-height: min(460px, calc(100vh - 200px)); padding: 14px 8px 10px; overflow: hidden;
  border-radius: var(--radius-lg); background: var(--media-panel); border: 1px solid var(--media-line); box-shadow: var(--media-shadow);
  backdrop-filter: blur(18px); -webkit-backdrop-filter: blur(18px); transform-origin: calc(100% - 30px) 100%;
}
/* an invisible strip over the gap to the button, so moving up into a panel doesn't count as leaving */
.pw:has(> .panel)::after { content: ''; position: absolute; left: 0; right: 0; bottom: 100%; height: 16px; }
.pc { display: flex; flex-direction: column; flex: 1 1 0; min-width: 0; min-height: 0; }
.pc + .pc { margin-left: 8px; padding-left: 8px; border-left: 1px solid var(--media-line); }
.panel h4 { flex: none; margin: 0 0 6px; padding: 0 10px; font-size: var(--fs-lg); font-weight: 700; }
.pl h4 { margin-top: 14px; }
.pl h4:first-child { margin-top: 0; }
/* the list scrolls; the heading above and the controls below stay put */
.pl { flex: 1 1 auto; min-height: 0; overflow-x: hidden; overflow-y: auto; overscroll-behavior: contain; scrollbar-width: thin; scrollbar-color: var(--media-line) transparent; }
.pl::-webkit-scrollbar { width: 6px; }
.pl::-webkit-scrollbar-thumb { background: var(--media-line); border-radius: 3px; }
.panel.two { width: min(600px, calc(100vw - 32px)); }
/* 音频和字幕: the two lists, or 在线字幕 sliding in over them at the panel's full height */
.panel.two.online { height: min(460px, calc(100vh - 200px)); }
.pv { display: flex; flex: 1 1 auto; min-width: 0; min-height: 0; }
.panel h4.hh { display: flex; align-items: center; gap: 8px; }
.hl { margin-left: auto; display: inline-flex; align-items: center; gap: 2px; border: 0; background: none; padding: 2px 0 2px 6px; color: var(--accent); font: inherit; font-size: var(--fs-sm); font-weight: 600; cursor: pointer; }
.hl:hover { text-decoration: underline; }
.sv-in-enter-active, .sv-in-leave-active, .sv-out-enter-active, .sv-out-leave-active { transition: opacity var(--dur-fast) var(--ease-out), transform var(--dur-fast) var(--ease-out); }
.sv-in-enter-from, .sv-out-leave-to { opacity: 0; transform: translateX(24px); }
.sv-in-leave-to, .sv-out-enter-from { opacity: 0; transform: translateX(-24px); }
/* the audio column is a little narrower than the subtitle one (not 在线字幕, which fills the panel) */
.panel.two .pv > .pc:first-child { flex-grow: 0.8; }
.panel.more { width: 300px; }
.panel.eps { width: min(420px, calc(100vw - 32px)); }
.panel.speed { width: min(480px, calc(100vw - 32px)); }
.chips { flex: none; display: flex; flex-wrap: wrap; align-items: center; gap: 6px; padding: 0 10px; margin-bottom: 8px; font-size: var(--fs-sm); color: var(--media-ink-2); }
.chips button { padding: 4px 10px; border-radius: var(--radius-pill); border: 1px solid var(--media-line); background: none; color: var(--media-ink-2); font: inherit; cursor: pointer; transition: background var(--dur-fast), color var(--dur-fast), border-color var(--dur-fast); }
.chips button:hover { color: var(--media-ink); border-color: var(--media-ink-3); }
.chips button.sel { background: var(--media-ink); color: #000; border-color: transparent; }
.chips.sz { margin: 10px 0 0; padding-top: 10px; border-top: 1px solid var(--media-line); }
.chips.sz span { margin-right: 4px; }
.epi { display: flex; align-items: center; gap: 12px; width: 100%; padding: 8px 10px; border: 0; border-radius: var(--radius-sm); background: none; color: var(--media-ink-2); text-align: left; cursor: pointer; }
.epi:hover { background: var(--media-glass-hover); color: var(--media-ink); }
.epi.cur { background: var(--media-glass-hover); color: var(--media-ink); }
.epi .th { flex: none; width: 128px; aspect-ratio: 16 / 9; border-radius: var(--radius-xs); overflow: hidden; background: var(--media-track); }
.epi .tx { display: grid; gap: 4px; min-width: 0; }
.epi .n { display: flex; align-items: center; gap: 8px; font-size: var(--fs-sm); color: var(--media-ink-3); }
.epi.cur .n { color: var(--accent); font-weight: 600; }
.epi .n em { font-style: normal; font-size: var(--fs-xs); padding: 1px 6px; border-radius: var(--radius-xs); border: 1px solid currentColor; }
.epi .n em.w { color: var(--media-ink-3); }
.epi .t { font-size: var(--fs-md); font-weight: 600; }
.opt { display: flex; align-items: center; gap: 10px; width: 100%; min-width: 0; padding: 9px 10px; border: 0; border-radius: var(--radius-sm); background: none; color: var(--media-ink-2); font-size: var(--fs-md); text-align: left; cursor: pointer; }
.opt:hover { background: var(--media-glass-hover); color: var(--media-ink); }
.opt .ck { flex: none; visibility: hidden; color: var(--accent); }
.opt.sel { color: var(--media-ink); font-weight: 600; }
.opt.sel .ck { visibility: visible; }
.opt em { flex: none; margin-left: auto; font-style: normal; font-size: var(--fs-xs); color: var(--media-ink-3); border: 1px solid var(--media-line); padding: 1px 6px; border-radius: var(--radius-xs); }
.hint { flex: none; margin: 10px 10px 0; font-size: var(--fs-xs); color: var(--media-ink-3); line-height: 1.6; }
.sp { display: flex; justify-content: space-between; position: relative; padding: 6px 10px 4px; }
.sp::before { content: ''; position: absolute; left: 14px; right: 14px; top: 15px; height: 2px; background: var(--media-track); }
.sp button { position: relative; display: grid; justify-items: center; gap: 10px; border: 0; background: none; color: var(--media-ink-2); font-size: var(--fs-sm); cursor: pointer; }
.sp i { width: 12px; height: 12px; border-radius: 50%; background: var(--media-ink-3); transition: transform var(--dur-fast); }
.sp button.sel { color: var(--media-ink); font-weight: 700; }
.sp button.sel i { background: var(--accent); transform: scale(1.6); }

/* centre */
.spin { position: absolute; inset: 0; z-index: 2; display: grid; place-items: center; pointer-events: none; color: var(--media-ink); }
.spin :deep(svg), .rot { animation: spin 0.9s linear infinite; }
@keyframes spin { to { transform: rotate(360deg); } }
.flash { position: absolute; z-index: 2; top: 50%; left: 50%; transform: translate(-50%, -50%); display: grid; place-items: center; min-width: 88px; height: 88px; padding: 0 22px; border-radius: var(--radius-pill); background: var(--media-scrim); font-size: var(--fs-lg); font-weight: 700; pointer-events: none; }

/* subtitles: drawn above the picture, lifted while the controls are up */
.cues { position: absolute; left: 6%; right: 6%; bottom: 7%; z-index: 2; display: grid; justify-items: center; gap: 4px; pointer-events: none; transition: bottom var(--dur-in) var(--ease-out); }
.cues.lift { bottom: 150px; }
.cue { max-width: 100%; text-align: center; white-space: pre-line; font-weight: 600; line-height: 1.35; color: #fff; font-size: calc(clamp(18px, 2.6vw, 40px) * var(--sub-scale)); text-shadow: 0 0 4px #000, 0 2px 3px #000, 0 0 1px #000; }

/* cards */
.card { position: absolute; z-index: 7; left: 50%; top: 50%; transform: translate(-50%, -50%); display: grid; gap: 14px; justify-items: center; text-align: center; width: min(460px, 88vw); padding: 26px 28px; border-radius: var(--radius-lg); background: var(--media-panel); border: 1px solid var(--media-line); box-shadow: var(--media-shadow); backdrop-filter: blur(18px); -webkit-backdrop-filter: blur(18px); line-height: 1.6; }
.card .ct { font-size: var(--fs-xl); font-weight: 700; }
.card.next { top: auto; bottom: 150px; left: auto; right: 40px; transform: none; width: auto; }
.card .row { gap: 10px; flex-wrap: wrap; justify-content: center; }
.scrim { position: absolute; inset: 0; z-index: 6; background: rgba(0, 0, 0, 0.55); }
.fade-enter-active, .fade-leave-active { transition: opacity var(--dur-in) var(--ease-out); }
.fade-enter-from, .fade-leave-to { opacity: 0; }
.card.problem { justify-items: stretch; text-align: left; gap: 16px; width: min(520px, calc(100vw - 32px)); padding: 24px; }
.problem .ph { display: flex; align-items: center; gap: 10px; }
.problem .pi { flex: none; color: var(--danger, #f87171); }
.problem .ct { font-size: var(--fs-lg); }
/* the detail is the part worth copying: selectable, wraps long URLs, scrolls if long */
.problem .pd { margin: 0; padding: 12px 14px; max-height: 160px; overflow: auto; border-radius: var(--radius-sm); background: var(--media-glass-hover); border: 1px solid var(--media-line); font-size: var(--fs-sm); color: var(--media-ink-2); line-height: 1.6; white-space: pre-wrap; overflow-wrap: anywhere; user-select: text; -webkit-user-select: text; cursor: text; }
.problem .row { justify-content: flex-start; }
.problem .cp { margin-left: auto; display: inline-flex; align-items: center; gap: 6px; }

.pop-enter-active, .pop-leave-active { transition: opacity var(--dur-in) var(--ease-out), transform var(--dur-in) var(--ease-out); }
.pop-enter-from, .pop-leave-to { opacity: 0; transform: translateY(6px) scale(0.98); }
.panel.pop-enter-from, .panel.pop-leave-to { transform: translateY(8px) scale(0.94); }
.panel.pop-leave-active { transition-duration: var(--dur-fast); }
.flash.pop-enter-from, .flash.pop-leave-to, .card.pop-enter-from, .card.pop-leave-to { transform: translate(-50%, -50%) scale(0.92); }

@media (max-width: 700px) {
  .top { padding-top: calc(10px + env(safe-area-inset-top)); padding-bottom: 40px; }
  .t1 { font-size: var(--fs-lg); }
  .bot { padding: 50px 14px calc(10px + env(safe-area-inset-bottom)); }
  .ctl { gap: 2px; }
  .ib { width: 42px; height: 42px; }
  .ib :deep(svg) { width: 24px; height: 24px; }
  .vr { display: none; }
  .mid { flex: 1; visibility: hidden; }
  .panel { position: fixed; left: 12px; right: 12px; bottom: calc(76px + env(safe-area-inset-bottom)); max-height: calc(100vh - 160px); }
  .panel.two.online { height: calc(100vh - 160px); }
  .panel.more, .panel.speed, .panel.eps, .panel.two { width: auto; }
  .epi .th { width: 104px; }
  .cues.lift { bottom: 110px; }
  .card.next { right: 14px; bottom: 110px; }
}
</style>
