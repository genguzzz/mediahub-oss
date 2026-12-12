import type { LocationQuery } from 'vue-router'

/** 媒体库 sort and filters as they live in the URL query (and are passed on to /v1/emby/items as is). */

export const SORTS = [
  { value: 'added', label: '添加时间' },
  { value: 'updated', label: '最近更新' },
  { value: 'name', label: '名称' },
  { value: 'year', label: '年份' },
  { value: 'rating', label: '评分' },
  { value: 'runtime', label: '时长' },
  { value: 'played', label: '最近播放' },
] as const
export type SortKey = (typeof SORTS)[number]['value']
/** The direction a sort starts with (the server's default too). */
export const ascByDefault = (s: string) => s === 'name'

export interface LibFilter {
  genre: string[]
  year: string[] // "1994" or a decade "1990s"
  tag: string[]
  rating: string // minimum community rating, "" = any
  played: string // "1" watched, "0" not, "" = any
  favorites: boolean
}

export interface FilterOptions { genres: string[]; years: number[]; tags: string[] }

const list = (v: LocationQuery[string]) => (Array.isArray(v) ? v : v == null ? [] : [v]).filter((x): x is string => !!x)

export function readFilter(q: LocationQuery): LibFilter {
  return {
    genre: list(q.genre), year: list(q.year), tag: list(q.tag),
    rating: /^[1-9]$/.test(String(q.rating || '')) ? String(q.rating) : '',
    played: q.played === '1' || q.played === '0' ? q.played : '',
    favorites: q.favorites === '1',
  }
}

/** The query keys of a filter (empty ones left out). */
export function filterQuery(f: LibFilter): Record<string, string | string[]> {
  const o: Record<string, string | string[]> = {}
  if (f.genre.length) o.genre = f.genre
  if (f.year.length) o.year = f.year
  if (f.tag.length) o.tag = f.tag
  if (f.rating) o.rating = f.rating
  if (f.played) o.played = f.played
  if (f.favorites) o.favorites = '1'
  return o
}

export const yearLabel = (y: string) => (y.endsWith('s') ? `${y.slice(0, 4)} 年代` : y)
export const RATINGS = ['9', '8', '7', '6']
export const ratingLabel = (r: string) => `${r} 分以上`
export const playedLabel = (p: string) => (p === '1' ? '已看' : '未看')

/** Active filters as removable chips, in panel order. */
export function chips(f: LibFilter): { key: string; label: string; drop: (f: LibFilter) => LibFilter }[] {
  const out: { key: string; label: string; drop: (f: LibFilter) => LibFilter }[] = []
  for (const g of f.genre) out.push({ key: 'g' + g, label: g, drop: x => ({ ...x, genre: x.genre.filter(v => v !== g) }) })
  for (const y of f.year) out.push({ key: 'y' + y, label: yearLabel(y), drop: x => ({ ...x, year: x.year.filter(v => v !== y) }) })
  for (const t of f.tag) out.push({ key: 't' + t, label: `标签：${t}`, drop: x => ({ ...x, tag: x.tag.filter(v => v !== t) }) })
  if (f.rating) out.push({ key: 'r', label: ratingLabel(f.rating), drop: x => ({ ...x, rating: '' }) })
  if (f.played) out.push({ key: 'p', label: playedLabel(f.played), drop: x => ({ ...x, played: '' }) })
  if (f.favorites) out.push({ key: 'f', label: '收藏', drop: x => ({ ...x, favorites: false }) })
  return out
}
