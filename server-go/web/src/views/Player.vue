<script setup lang="ts">
import { computed, onMounted, onBeforeUnmount, ref } from 'vue'
import { useRouter } from 'vue-router'
import { ArrowLeft, SkipForward, Repeat2, Keyboard } from 'lucide-vue-next'
import type HlsType from 'hls.js'
import Loading from '../components/ui/Loading.vue'
import ErrorBox from '../components/ui/ErrorBox.vue'
import Select from '../components/ui/Select.vue'
import { api, post, getToken, errText } from '../api'
import { apiUrl, mediaUrl } from '../native'
import { size, ticks } from '../fmt'

/**
 * Player: /v1/embyadmin/play/{id} (PlaybackInfo + resume) → direct stream through /emby (the gateway may
 * answer 302 to the CDN) or Emby HLS transcoding (native HLS or hls.js). Text subtitles as VTT tracks.
 * Progress goes to /v1/embyadmin/playing as the app's Emby user.
 */
const props = defineProps<{ id: string }>()
const router = useRouter()
const TEXT_SUBS = new Set(['srt', 'subrip', 'ass', 'ssa', 'vtt', 'webvtt', 'mov_text', 'text', 'smi'])
const DEVICE_ID = (() => {
  let d = localStorage.getItem('mh_device')
  if (!d) { d = 'web-' + Math.random().toString(36).slice(2, 12); localStorage.setItem('mh_device', d) }
  return d
})()

const video = ref<HTMLVideoElement>()
// Chrome (top bar, cursor) fades out after a few seconds of stillness while playing; any movement brings it back.
const idle = ref(false)
let idleTimer = 0
function poke() {
  idle.value = false
  clearTimeout(idleTimer)
  idleTimer = window.setTimeout(() => { idle.value = !!video.value && !video.value.paused }, 2800)
}
const info = ref<any>(null)
const err = ref('')
const notice = ref<null | { text: string; transcode: boolean; direct: boolean }>(null)
const resumeAsk = ref(0)
const srcIdx = ref(0)
const mode = ref<'direct' | 'hls'>('direct')
const fatal = ref('')
const nextId = ref('')
const subs = ref<{ label: string; lang: string; src: string; def: boolean }[]>([])
let hlsActive = false
let offset = 0 // HLS starts at StartTimeTicks, so currentTime is relative to it
let hls: HlsType | null = null
let alive = true
let started = false
let reportTimer: number | undefined
let playSession = ''
let resumeChoice = 0

const it = computed(() => info.value?.item || {})
const sources = computed<any[]>(() => info.value?.sources || [])
const src = computed(() => sources.value[srcIdx.value] || {})
const title = computed(() => (it.value.type === 'Episode' ? `${it.value.series} S${it.value.season ?? '?'}E${it.value.episode ?? '?'} ${it.value.name}` : `${it.value.name || ''}${it.value.year ? ` (${it.value.year})` : ''}`))
const describe = computed(() => {
  const ms = src.value.MediaStreams || []
  const v = ms.find((s: any) => s.Type === 'Video')
  const a = ms.find((s: any) => s.Type === 'Audio')
  return [mode.value === 'direct' ? '直接播放' : '转码播放', src.value.Container, v && `${v.Codec} ${v.Width || ''}x${v.Height || ''}`, a && `${a.Codec} ${a.Channels || ''}ch`, src.value.Size && size(src.value.Size)].filter(Boolean).join(' · ')
})
const pos = () => offset + (video.value?.currentTime || 0)
const posTicks = () => Math.round(pos() * 1e7)

function report(event: string) {
  if (!info.value?.report || !video.value) return
  const body = { event, itemId: it.value.id, mediaSourceId: src.value.Id, positionTicks: posTicks(), paused: video.value.paused, playSession }
  if (event === 'stop') {
    fetch(apiUrl('/v1/embyadmin/playing'), { method: 'POST', keepalive: true, headers: { authorization: `Bearer ${getToken()}`, 'content-type': 'application/json' }, body: JSON.stringify(body) }).catch(() => {})
    return
  }
  post('/v1/embyadmin/playing', body).catch(e => console.warn('progress report failed', errText(e)))
}

function teardown() {
  const v = video.value
  if (started) report('stop')
  started = false
  clearInterval(reportTimer)
  if (hls) { hls.destroy(); hls = null }
  if (hlsActive && playSession) {
    hlsActive = false
    fetch(apiUrl(`/emby/Videos/ActiveEncodings?DeviceId=${DEVICE_ID}&PlaySessionId=${encodeURIComponent(playSession)}`), { method: 'DELETE', keepalive: true, headers: { authorization: `Bearer ${getToken()}` } }).catch(() => {})
  }
  subs.value = []
  if (v) { v.onloadedmetadata = null; v.removeAttribute('src'); v.load() }
}

function buildSubs(startTicks: number) {
  const list = (src.value.MediaStreams || []).filter((s: any) => s.Type === 'Subtitle' && TEXT_SUBS.has(String(s.Codec || '').toLowerCase()))
  subs.value = list.map((s: any) => ({
    label: s.DisplayTitle || s.Title || s.Language || `字幕 ${s.Index}`,
    lang: s.Language || 'und',
    src: mediaUrl(`/emby/Videos/${it.value.id}/${src.value.Id}/Subtitles/${s.Index}${startTicks ? `/${startTicks}` : ''}/Stream.vtt`),
    def: s.Index === src.value.DefaultSubtitleStreamIndex,
  }))
}

async function start(m: 'direct' | 'hls', at = 0) {
  teardown()
  const v = video.value!
  mode.value = m
  notice.value = null
  fatal.value = ''
  if (m === 'direct') {
    offset = 0
    buildSubs(0)
    v.src = mediaUrl(`/emby/Videos/${it.value.id}/stream?static=true&MediaSourceId=${encodeURIComponent(src.value.Id)}`)
    v.onloadedmetadata = () => { if (at > 0) v.currentTime = at }
  } else {
    hlsActive = true
    offset = at
    const startTicks = Math.round(at * 1e7)
    playSession = playSession || `web${Date.now()}`
    const q = new URLSearchParams({
      MediaSourceId: src.value.Id, PlaySessionId: playSession, DeviceId: DEVICE_ID, VideoCodec: 'h264', AudioCodec: 'aac,mp3',
      MaxStreamingBitrate: '20000000', VideoBitrate: '16000000', AudioBitrate: '192000', TranscodingMaxAudioChannels: '2', SegmentContainer: 'ts',
      MinSegments: '1', BreakOnNonKeyFrames: 'True', StartTimeTicks: String(startTicks),
    })
    const path = `/emby/Videos/${it.value.id}/master.m3u8?${q}`
    buildSubs(startTicks)
    // Go signs local sub-playlists and segments for native HLS too.
    const nativeHls = v.canPlayType('application/vnd.apple.mpegurl') !== ''
    let Hls: typeof HlsType | null = null
    if (!nativeHls) {
      try { Hls = (await import('hls.js')).default } catch (e) { fatal.value = `未能加载播放组件：${errText(e)}`; return }
    }
    if (Hls && Hls.isSupported()) {
      if (!alive) return
      hls = new Hls()
      hls.on(Hls.Events.ERROR, (_e, d) => { if (d.fatal) { fatal.value = `转码播放出错：${d.details}`; hls?.destroy(); hls = null } })
      hls.loadSource(mediaUrl(path))
      hls.attachMedia(v)
    } else if (nativeHls) {
      v.src = mediaUrl(path)
    } else { fatal.value = '这个浏览器不支持 HLS 播放'; return }
  }
  v.play().catch(() => { /* autoplay blocked: the user presses play */ })
}

function directLikely(v: HTMLVideoElement, s: any) {
  const ms = s.MediaStreams || []
  const vs = ms.find((x: any) => x.Type === 'Video')
  const as = ms.find((x: any) => x.Type === 'Audio')
  const cont = String(s.Container || '').toLowerCase()
  const mime = cont.includes('webm') ? 'video/webm' : cont.includes('mp4') || cont.includes('mov') || cont.includes('m4v') ? 'video/mp4' : null
  if (!mime) return false // mkv, avi, ts: transcoding is the safe default
  const vc = ({ h264: 'avc1.640028', hevc: 'hvc1.1.6.L120.90', h265: 'hvc1.1.6.L120.90', av1: 'av01.0.08M.08', vp9: 'vp09.00.40.08' } as Record<string, string>)[String(vs?.Codec || '').toLowerCase()]
  const ac = ({ aac: 'mp4a.40.2', mp3: 'mp4a.69', opus: 'opus', flac: 'flac', ac3: 'ac-3', eac3: 'ec-3' } as Record<string, string>)[String(as?.Codec || '').toLowerCase()]
  if (vs && !vc) return false
  const codecs = [vc, as ? ac || 'unknown' : null].filter(Boolean).join(', ')
  return v.canPlayType(`${mime}; codecs="${codecs}"`) !== ''
}

function begin(at: number) {
  resumeAsk.value = 0
  resumeChoice = at
  if (directLikely(video.value!, src.value)) start('direct', at)
  else notice.value = { text: `该文件（${src.value.Container || '未知格式'}）浏览器多半不能直接播放，建议转码播放。`, transcode: true, direct: true }
}
const switchMode = () => start(mode.value === 'direct' ? 'hls' : 'direct', pos() || resumeChoice)
const changeSource = (i: number) => { const at = pos(); teardown(); srcIdx.value = i; start(mode.value, at) }

function onError() {
  const v = video.value
  if (!v || (!v.getAttribute('src') && !hls)) return
  if (mode.value === 'direct') notice.value = { text: '这个浏览器无法直接播放该文件（常见于 MKV 或 HEVC）。可以让 Emby 转码后播放。', transcode: true, direct: false }
}
function onPlaying() {
  if (started) return
  started = true
  report('start')
  clearInterval(reportTimer)
  reportTimer = window.setInterval(() => { if (!video.value?.paused) report('progress') }, 10000)
}
const onPause = () => { if (started) report('progress') }
const onEnded = () => { report('stop'); started = false; clearInterval(reportTimer) }

const onKey = (e: KeyboardEvent) => {
  const v = video.value
  if (!v || e.target instanceof HTMLInputElement || e.target instanceof HTMLSelectElement) return
  if (e.key === ' ') { e.preventDefault(); v.paused ? v.play() : v.pause() }
  else if (e.key === 'ArrowLeft') v.currentTime = Math.max(0, v.currentTime - 10)
  else if (e.key === 'ArrowRight') v.currentTime = v.currentTime + 10
  else if (e.key === 'f' || e.key === 'F') document.fullscreenElement ? document.exitFullscreen() : v.requestFullscreen?.()
  else if (e.key === 'm' || e.key === 'M') v.muted = !v.muted
}
const onHide = () => { if (started) report('stop') }

onMounted(async () => {
  document.addEventListener('keydown', onKey)
  document.addEventListener('keydown', poke)
  window.addEventListener('pagehide', onHide)
  try {
    info.value = await api(`/v1/embyadmin/play/${encodeURIComponent(props.id)}`, { timeoutMs: 45000 })
  } catch (e) { err.value = errText(e); return }
  if (!alive) return
  if (!sources.value.length) { err.value = 'Emby 没有返回可播放的文件'; return }
  playSession = info.value.playSession || ''
  const resume = (info.value.position || 0) / 1e7
  if (resume > 30) resumeAsk.value = resume
  else begin(0)
  if (it.value.type === 'Episode' && it.value.seriesId) {
    api(`/v1/emby/item/${it.value.seriesId}`).then(r => {
      const eps = (r.seasons || []).flatMap((s: any) => s.episodes)
      const i = eps.findIndex((e: any) => e.id === it.value.id)
      if (i >= 0 && eps[i + 1]) nextId.value = eps[i + 1].id
    }).catch(e => console.warn('next episode:', errText(e)))
  }
})
onBeforeUnmount(() => {
  alive = false
  teardown()
  document.removeEventListener('keydown', onKey)
  document.removeEventListener('keydown', poke)
  clearTimeout(idleTimer)
  window.removeEventListener('pagehide', onHide)
})
const back = () => (history.length > 1 ? router.back() : router.push('/library'))
</script>

<template>
  <div class="player" :class="{ idle }" @mousemove="poke" @touchstart.passive="poke">
    <header class="ph">
      <div class="bar">
        <button class="btn ghost" @click="back"><ArrowLeft :size="16" />返回</button>
        <div class="grow ellipsis t">{{ title }}</div>
        <template v-if="info && sources.length">
          <Select v-if="sources.length > 1" :model-value="srcIdx" :options="sources.map((s, i) => ({ value: i, label: s.Name || `版本 ${i + 1}` }))" size="sm" aria-label="版本" @update:model-value="changeSource" />
          <button class="btn sm" @click="switchMode"><Repeat2 :size="14" />{{ mode === 'direct' ? '改为转码' : '改为直接播放' }}</button>
          <RouterLink v-if="nextId" :to="`/play/${nextId}`" class="btn sm"><SkipForward :size="14" />下一集</RouterLink>
        </template>
      </div>
      <div class="meta">
        <span v-if="info" class="xs">{{ describe }}</span>
        <span v-if="fatal" class="xs err-t">{{ fatal }}</span>
        <span v-if="info && !info.report" class="xs">服务端未登录 Emby 用户，不记录播放进度。</span>
        <span class="xs hide-sm row keys"><Keyboard :size="13" />空格 播放/暂停 · ←/→ 10 秒 · F 全屏 · M 静音</span>
      </div>
    </header>
    <div v-if="err" class="pad"><ErrorBox :text="err" @retry="() => router.go(0)" /></div>
    <div v-else class="stage">
      <video ref="video" controls playsinline preload="metadata" @error="onError" @playing="onPlaying(); poke()" @pause="onPause(); poke()" @ended="onEnded">
        <track v-for="s in subs" :key="s.src" kind="subtitles" :label="s.label" :srclang="s.lang" :src="s.src" :default="s.def" />
      </video>
      <Loading v-if="!info" overlay text="正在读取播放信息" />
      <Transition name="route">
        <div v-if="resumeAsk" class="ov-card">
          <div>上次看到 <b class="tnum">{{ ticks(resumeAsk * 1e7) }}</b></div>
          <div class="row"><button class="btn primary" @click="begin(resumeAsk)">继续播放</button><button class="btn" @click="begin(0)">从头播放</button></div>
        </div>
        <div v-else-if="notice" class="ov-card">
          <div class="small">{{ notice.text }}</div>
          <div class="row">
            <button class="btn primary" @click="start('hls', pos() || resumeChoice)">转码播放</button>
            <button v-if="notice.direct" class="btn" @click="start('direct', pos() || resumeChoice)">尝试直接播放</button>
          </div>
        </div>
      </Transition>
    </div>
  </div>
</template>

<style scoped>
/* full-bleed stage; the top bar floats over the picture and fades away while playing */
.player { position: fixed; inset: 0; background: var(--media-bg); color: var(--media-ink); overflow: hidden; }
.player.idle { cursor: none; }
.stage { position: absolute; inset: 0; display: grid; place-items: center; }
video { width: 100%; height: 100%; object-fit: contain; background: var(--media-bg); display: block; }
.ph { position: absolute; inset: 0 0 auto; z-index: 5; display: grid; gap: 4px; padding: calc(10px + env(safe-area-inset-top)) max(16px, env(safe-area-inset-right)) 28px max(16px, env(safe-area-inset-left));
  background: linear-gradient(var(--media-scrim-strong), transparent); transition: opacity var(--dur-in) var(--ease-out), transform var(--dur-in) var(--ease-out); }
.idle .ph { opacity: 0; transform: translateY(-8px); pointer-events: none; }
.bar { display: flex; align-items: center; gap: 10px; }
.meta { display: flex; flex-wrap: wrap; gap: 4px 14px; padding-left: 4px; color: var(--media-ink-2); }
.keys { margin-left: auto; }
.ph .btn { color: var(--media-ink); }
.ph .btn:not(.ghost) { background: var(--media-glass); border-color: var(--media-line); }
.t { font-weight: 600; font-size: var(--fs-lg); }
.ov-card { position: absolute; z-index: 6; display: grid; gap: 12px; justify-items: center; padding: 18px 22px; border-radius: var(--radius); background: var(--media-panel); border: 1px solid var(--media-line); backdrop-filter: blur(8px); max-width: min(440px, 90vw); text-align: center; }
.pad { position: absolute; inset: 120px 16px auto; }
@media(max-width:650px){ .bar{flex-wrap:wrap} .t{flex-basis:60%;font-size:14px} }
</style>
