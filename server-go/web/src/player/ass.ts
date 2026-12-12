import type JASSUBType from 'jassub'

/**
 * ASS/SSA with their own styling, through JASSUB (libass in WebAssembly, loaded only when used).
 * libass needs real font files: the fonts embedded in the MKV (saved by the server on its first read of the
 * file) plus one system CJK font as the fallback, read through the Local Font Access API. Browsers without
 * that API, or when the user declines it, get the events as plain text cues instead (rendered by the player).
 */
const CJK = ['pingfang sc', 'microsoft yahei', 'noto sans cjk sc', 'source han sans sc', 'hiragino sans gb', 'noto sans sc']

export const assSupported = () => typeof (window as any).queryLocalFonts === 'function'

/** Must run inside a user gesture the first time: it shows the browser's font permission prompt. */
export async function pickCjkFont(): Promise<{ name: string; data: Uint8Array } | null> {
  if (!assSupported()) return null
  let fonts: any[]
  try { fonts = await (window as any).queryLocalFonts() } catch (e) { console.warn('local fonts refused', e); return null }
  for (const want of CJK) {
    const f = fonts.find(x => x.family.toLowerCase() === want && /regular|medium|w3|normal/i.test(x.style)) || fonts.find(x => x.family.toLowerCase() === want)
    if (f) return { name: want, data: new Uint8Array(await (await f.blob()).arrayBuffer()) }
  }
  console.warn('no CJK system font found for ASS fallback')
  return null
}

/**
 * sub: the file's URL, or its text ({ content }: an embedded track starts as its header, and events are added as
 * they arrive with addAssEvents). timeOffset: seconds added to the subtitle times (字幕时间偏移; JASSUB's own
 * option runs the other way).
 */
export async function renderAss(video: HTMLVideoElement, sub: string | { content: string }, fontUrls: string[], cjk: { name: string; data: Uint8Array }, timeOffset = 0) {
  const { default: JASSUB } = await import('jassub')
  const embedded = await Promise.allSettled(fontUrls.map(async u => {
    const r = await fetch(u)
    if (!r.ok) throw new Error(`HTTP ${r.status}`)
    return new Uint8Array(await r.arrayBuffer())
  }))
  embedded.forEach((r, i) => { if (r.status === 'rejected') console.warn('subtitle font', fontUrls[i].split('?')[0], r.reason) })
  const fonts = embedded.flatMap(r => (r.status === 'fulfilled' ? [r.value] : []))
  const src = typeof sub === 'string' ? { subUrl: sub } : { subContent: sub.content }
  const inst: JASSUBType = new JASSUB({ video, ...src, fonts, availableFonts: { [cjk.name]: cjk.data }, defaultFont: cjk.name, queryFonts: false, timeOffset: -timeOffset })
  await inst.ready
  return inst
}

/** Moves a running renderer's subtitles by offset seconds; repaint redraws the current frame (when paused). */
export function setAssOffset(inst: JASSUBType, offset: number, repaint: boolean) {
  inst.timeOffset = -offset
  if (repaint && inst._lastDemandTime) inst._demandRender(true).catch(e => console.warn('ASS repaint after offset failed', e))
}

/** Adds "Dialogue:" lines to a running renderer; repaint redraws the current frame (when paused). */
export async function addAssEvents(inst: JASSUBType, lines: string[], repaint: boolean) {
  await inst.renderer.processData(lines.join('\n'))
  if (repaint && inst._lastDemandTime) await inst._demandRender(true)
}
