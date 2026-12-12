// Media actions shared by cards and pages: subscribe (with a season picker for series), open a work that
// only has a title (Douban), and the resource-search link.
import { reactive } from 'vue'
import type { Router } from 'vue-router'
import { api, post, errText, type MediaBrief, type MediaDetail } from './api'
import { loadSubs, toast } from './store'

export interface SeasonOpt { season: number; name: string; episodes: number }

/** The season picker dialog (SeasonPicker.vue renders it). */
export const picker = reactive({ open: false, title: '', seasons: [] as SeasonOpt[], allowAll: false, value: '' as string, resolve: null as null | ((v: number | null | undefined) => void) })

/** Ask for a season. Resolves the season, null for 全部季 (when allowed), undefined when cancelled. */
export function pickSeason(title: string, seasons: SeasonOpt[], allowAll = false): Promise<number | null | undefined> {
  picker.resolve?.(undefined)
  return new Promise(resolve => Object.assign(picker, { open: true, title, seasons, allowAll, value: String(seasons.at(-1)?.season ?? 1), resolve }))
}
export function answerPicker(ok: boolean) {
  const r = picker.resolve
  picker.open = false
  picker.resolve = null
  r?.(ok ? (picker.value === 'all' ? null : Number(picker.value)) : undefined)
}

/** Subscribe to a work. For series without known seasons, the detail is read first. Returns true when subscribed. */
export async function subscribe(m: Pick<MediaBrief, 'type' | 'tmdbid' | 'title' | 'year'>, seasons?: SeasonOpt[]): Promise<boolean> {
  if (!m.tmdbid) { toast('这部作品没有 TMDb 编号，不能订阅', true); return false }
  let season: number | null | undefined
  if (m.type === 'tv') {
    if (!seasons) {
      try {
        const d = await api<MediaDetail>(`/v1/media/tv/${m.tmdbid}`, { timeoutMs: 45000 })
        seasons = (d.seasons || []).filter(s => s.season > 0)
      } catch (e) { toast(`未能读取季信息：${errText(e)}`, true); return false }
    }
    season = seasons.length > 1 ? await pickSeason(`订阅「${m.title}」哪一季`, seasons) : seasons[0]?.season ?? 1
    if (season === undefined) return false
  }
  try {
    const r = await post('/v1/subscriptions', { tmdbid: m.tmdbid, type: m.type, title: m.title, year: m.year || '', ...(season != null ? { season } : {}) }, { timeoutMs: 65000 })
    if (!r?.ok) { toast(`未能订阅：${r?.message || '原因不明'}`, true); return false }
    toast(r.existing ? '已经订阅过了' : '已订阅')
    loadSubs(true)
    return true
  } catch (e) { toast(`未能订阅：${errText(e)}`, true); return false }
}

/** Route of a work's page; items without a TMDb id are resolved by title first. */
export async function openMedia(router: Router, m: MediaBrief) {
  if (m.tmdbid) return router.push(`/media/${m.type}/${m.tmdbid}`)
  try {
    const r = await api(`/v1/media/resolve?title=${encodeURIComponent(m.title)}&year=${encodeURIComponent(m.year || '')}&type=${m.type}`)
    if (r?.tmdbid) router.push(`/media/${r.type || m.type}/${r.tmdbid}`)
    else toast('未能在 TMDb 找到这部作品', true)
  } catch (e) { toast(`未能打开：${errText(e)}`, true) }
}

export function resourcesLink(m: { tmdbid: number | null; type: string; title: string }, season?: number | null) {
  const p = new URLSearchParams({ tmdbid: String(m.tmdbid), type: m.type, title: m.title })
  if (season != null) p.set('season', String(season))
  return `/resources?${p}`
}
