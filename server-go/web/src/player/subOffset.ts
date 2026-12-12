import { onBeforeUnmount, onMounted, ref, watch } from 'vue'

/**
 * 字幕时间偏移: seconds added to every subtitle time (negative = the subtitle shows earlier, 提前; positive = later,
 * 延后), remembered per item in localStorage. Keys: Z / X ±0.1 s, Shift+Z / Shift+X ±0.5 s (the mpv convention).
 * Text cues are shifted on the track itself (shiftCues); the ASS renderer takes it as JASSUB's timeOffset.
 */
const KEY = (id: string) => `mh_sub_offset_${id}`
const LIMIT = 600

export function loadOffset(id: string): number {
  const n = Number(localStorage.getItem(KEY(id)))
  return Number.isFinite(n) ? clampOffset(n) : 0
}
function saveOffset(id: string, v: number) {
  if (v) localStorage.setItem(KEY(id), String(v))
  else localStorage.removeItem(KEY(id))
}
export const clampOffset = (v: number) => Math.max(-LIMIT, Math.min(LIMIT, Math.round(v * 10) / 10))

/** "字幕提前 1.5 秒" / "字幕延后 0.5 秒" / "未调整". */
export function offsetText(v: number): string {
  if (!v) return '未调整'
  const s = Math.abs(v).toFixed(1).replace(/\.0$/, '')
  return v < 0 ? `字幕提前 ${s} 秒` : `字幕延后 ${s} 秒`
}

/** The step a key asks for, or 0. */
export function offsetKeyStep(e: KeyboardEvent): number {
  if (e.metaKey || e.ctrlKey || e.altKey) return 0
  if (e.code === 'KeyZ') return e.shiftKey ? -0.5 : -0.1
  if (e.code === 'KeyX') return e.shiftKey ? 0.5 : 0.1
  return 0
}

// each cue's own times, so shifting again starts from them and not from the last shift
const base = new WeakMap<TextTrackCue, [number, number]>()

/** Moves every cue of a loaded track to its own time + offset. */
export function shiftCues(track: TextTrack, offset: number) {
  for (const c of Array.from(track.cues || [])) {
    let b = base.get(c)
    if (!b) { b = [c.startTime, c.endTime]; base.set(c, b) }
    const s = Math.max(0, b[0] + offset), e = Math.max(0, b[1] + offset)
    // keep start ≤ end while moving
    if (s > c.endTime) { c.endTime = e; c.startTime = s } else { c.startTime = s; c.endTime = e }
  }
}

const typing = (t: EventTarget | null) => t instanceof HTMLInputElement || t instanceof HTMLTextAreaElement || t instanceof HTMLSelectElement || (t instanceof HTMLElement && t.isContentEditable)

/**
 * The offset of the item playing: `apply` gets every new value (live, no reload), `notify` the text to show on
 * the video when it changes.
 */
export function useSubOffset(id: () => string, apply: (v: number) => void, notify: (text: string) => void) {
  const offset = ref(loadOffset(id()))
  watch(id, i => { offset.value = loadOffset(i); apply(offset.value) })
  function set(v: number) {
    offset.value = clampOffset(v)
    saveOffset(id(), offset.value)
    apply(offset.value)
  }
  const nudge = (d: number) => { set(offset.value + d); notify(offset.value ? offsetText(offset.value) : '字幕时间已复原') }
  const reset = () => { set(0); notify('字幕时间已复原') }
  function onKey(e: KeyboardEvent) {
    if (typing(e.target)) return
    const d = offsetKeyStep(e)
    if (!d) return
    e.preventDefault()
    nudge(d)
  }
  onMounted(() => document.addEventListener('keydown', onKey))
  onBeforeUnmount(() => document.removeEventListener('keydown', onKey))
  return { offset, nudge, reset }
}
