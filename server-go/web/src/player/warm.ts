import { api } from '../api'

/**
 * The 115 link for an item, asked ahead of the player: the detail page warms the item 播放 would open (and an
 * episode the pointer rests on), so a first play doesn't wait for OpenList. A 115 link stays valid for hours;
 * one kept here is used once, within 10 minutes, and only by this browser (it is bound to its User-Agent).
 */
type Link = { url: string }
const warm = new Map<string, { at: number; p: Promise<Link> }>()
const TTL = 10 * 60 * 1000

export function warmLink(id: string) {
  const w = warm.get(id)
  if (w && Date.now() - w.at < TTL) return
  const p = api<Link>(`/v1/embyadmin/stream/${encodeURIComponent(id)}/link`, { timeoutMs: 30000 })
  p.catch(() => warm.delete(id)) // the player asks again and reports the error itself
  warm.set(id, { at: Date.now(), p })
}

export function takeLink(id: string): Promise<Link> {
  const w = warm.get(id)
  warm.delete(id)
  if (w && Date.now() - w.at < TTL) return w.p
  return api<Link>(`/v1/embyadmin/stream/${encodeURIComponent(id)}/link`, { timeoutMs: 30000 })
}
