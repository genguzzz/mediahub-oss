/**
 * Online subtitles come as SRT, VTT or ASS text; the player's cue renderer reads WebVTT through a hidden <track>.
 * toVtt converts the text ones (and ASS, when it can't go through the ASS renderer) into WebVTT.
 */
const esc = (s: string) => s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')

function assTime(t: string): string {
  const m = /^(\d+):(\d{1,2}):(\d{1,2})(?:[.,](\d{1,3}))?$/.exec(t.trim())
  if (!m) return ''
  const ms = (m[4] || '0').padEnd(3, '0').slice(0, 3)
  return `${m[1].padStart(2, '0')}:${m[2].padStart(2, '0')}:${m[3].padStart(2, '0')}.${ms}`
}

export function toVtt(raw: string): string {
  const text = raw.replace(/^﻿/, '').replace(/\r\n?/g, '\n')
  if (/^WEBVTT/.test(text)) return text
  if (/^\s*\[Script Info\]/im.test(text) || /^Dialogue:/m.test(text)) {
    const out = ['WEBVTT', '']
    for (const line of text.split('\n')) {
      if (!line.startsWith('Dialogue:')) continue
      // Layer,Start,End,Style,Name,MarginL,MarginR,MarginV,Effect,Text
      const p = line.slice(9).split(',')
      if (p.length < 10) continue
      const a = assTime(p[1]), b = assTime(p[2])
      const body = p.slice(9).join(',').replace(/\{[^}]*\}/g, '').replace(/\\N/gi, '\n').replace(/\\h/g, ' ').trim()
      if (!a || !b || !body || /^m\s+-?\d/.test(body)) continue // drawings
      out.push(`${a} --> ${b}`, esc(body), '')
    }
    return out.join('\n')
  }
  // SRT: comma decimals → dots, ASS-style override tags and <font> dropped
  const body = text
    .replace(/(\d{1,2}:\d{2}:\d{2}),(\d{1,3})/g, '$1.$2')
    .replace(/\{\\[^}]*\}/g, '')
    .replace(/<\/?font[^>]*>/gi, '')
  return `WEBVTT\n\n${body}`
}
