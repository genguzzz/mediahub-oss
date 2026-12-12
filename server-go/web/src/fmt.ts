// Formatting helpers. Unknown values show "—", never 0.

export function size(n?: number | null) {
  if (n == null || isNaN(n)) return '—'
  const u = ['B', 'KB', 'MB', 'GB', 'TB']
  let i = 0
  let v = Number(n)
  while (v >= 1024 && i < u.length - 1) { v /= 1024; i++ }
  return `${v.toFixed(v >= 100 || i === 0 ? 0 : 1)} ${u[i]}`
}

export const speed = (n?: number | null) => (n ? `${size(n)}/s` : '0 B/s')

export function secs(s: number) {
  s = Math.max(0, Math.floor(s))
  const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60), x = s % 60
  const p = (n: number) => String(n).padStart(2, '0')
  return h ? `${h}:${p(m)}:${p(x)}` : `${m}:${p(x)}`
}

export const ticks = (t?: number | null) => (t ? secs(t / 1e7) : '')

const toDate = (v: number | string) => (typeof v === 'number' ? new Date(v < 1e12 ? v * 1000 : v) : new Date(v))

export function date(v?: number | string | null) {
  if (v == null || v === '') return ''
  const d = toDate(v)
  if (isNaN(d.getTime())) return String(v)
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`
}

export function ago(v?: number | string | null) {
  if (!v) return ''
  const s = (Date.now() - toDate(v).getTime()) / 1000
  if (isNaN(s)) return ''
  if (s < 60) return '刚刚'
  if (s < 3600) return `${Math.floor(s / 60)} 分钟前`
  if (s < 86400) return `${Math.floor(s / 3600)} 小时前`
  if (s < 86400 * 30) return `${Math.floor(s / 86400)} 天前`
  return date(v).slice(0, 10)
}

export const gb = (n?: number | null) => (n == null ? '—' : `${(n / 1024 ** 3).toFixed(0)} GB`)
export const tb = (n?: number | null) => (n == null ? '—' : n >= 1024 ** 4 ? `${(n / 1024 ** 4).toFixed(1)} TB` : gb(n))
export const vote = (v?: number | null) => (v ? Number(v).toFixed(1) : '')
export const se = (s?: number | null, e?: number | null) => (s != null && e != null ? `S${String(s).padStart(2, '0')}E${String(e).padStart(2, '0')}` : '')
export const pct = (v?: number | null) => (v == null ? '—' : `${Math.round(v)}%`)
