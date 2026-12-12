import { apiUrl } from './native'

export interface Services { emby: boolean; tmdb: boolean; offline: boolean; qb: boolean; openlist: boolean }
export let services: Services | undefined
export function setServices(value?: Services) { services = value }

export class ApiError extends Error {
  status: number
  code?: string
  constructor(message: string, status: number, code?: string) {
    super(message)
    this.status = status
    this.code = code
  }
}

/**
 * Bearer token kept in this device: APP_TOKEN, or a session token in the iOS app. A browser signed in with an
 * Emby account keeps none: its session is an HttpOnly cookie the page cannot read.
 */
export const getToken = () => localStorage.getItem('mh_token') || ''

export function setToken(t: string) {
  if (t) localStorage.setItem('mh_token', t)
  else localStorage.removeItem('mh_token')
}

let onUnauthorized: () => void = () => {}
export const setUnauthorizedHandler = (fn: () => void) => { onUnauthorized = fn }

const rid = () => Math.random().toString(36).slice(2, 10)

export interface ApiOpts { method?: string; body?: unknown; timeoutMs?: number; signal?: AbortSignal; quiet401?: boolean; token?: string; origin?: string }

/** Prefix of the error for a service the server has not configured (ErrorBox shows it as a notice). */
export const NOT_CONFIGURED = '服务器尚未配置'

export async function api<T = any>(path: string, opts: ApiOpts = {}): Promise<T> {
  const token = opts.token ?? getToken()
  if (services && path !== '/v1/session') {
    const missing = !services.emby && /^\/v1\/emby(admin)?\//.test(path) ? 'Emby'
      : !services.tmdb && /^\/v1\/(media|tmdb|discover)\//.test(path) ? 'TMDb'
      : !services.offline && path === '/v1/offline' ? '115'
      : !services.qb && path.startsWith('/v1/qb?') ? 'qBittorrent'
      : !services.openlist && path === '/v1/openlist' ? 'OpenList' : ''
    if (missing) throw new ApiError(`${NOT_CONFIGURED} ${missing}`, 503)
  }
  const ctrl = new AbortController()
  const timer = setTimeout(() => ctrl.abort(), opts.timeoutMs ?? 30000)
  opts.signal?.addEventListener('abort', () => ctrl.abort(), { once: true })
  const hasBody = opts.body !== undefined
  try {
    const res = await fetch(apiUrl(path, opts.origin), {
      credentials: 'same-origin',
      method: opts.method ?? (hasBody ? 'POST' : 'GET'),
      headers: { ...(token ? { authorization: `Bearer ${token}` } : {}), 'x-request-id': rid(), ...(hasBody ? { 'content-type': 'application/json' } : {}) },
      body: hasBody ? JSON.stringify(opts.body) : undefined,
      signal: ctrl.signal,
    })
    const text = await res.text()
    let data: any = null
    try { data = text ? JSON.parse(text) : null } catch { data = text }
    if (!res.ok) {
      if (res.status === 401) {
        if (!opts.quiet401 && token === getToken()) onUnauthorized()
        throw new ApiError(token ? '访问令牌不正确' : '登录已失效，请重新登录', 401)
      }
      const msg = data && typeof data === 'object' && data.error ? String(data.error) : `服务器返回 ${res.status}`
      throw new ApiError(msg, res.status, data && typeof data === 'object' ? data.code : undefined)
    }
    return data as T
  } catch (e: any) {
    if (e instanceof ApiError) throw e
    if (e?.name === 'AbortError') throw new ApiError(opts.signal?.aborted ? '已取消' : '请求超时', 0)
    throw new ApiError('无法连接服务器', 0)
  } finally {
    clearTimeout(timer)
  }
}

export const post = <T = any>(path: string, body: unknown = {}, opts: ApiOpts = {}) => api<T>(path, { ...opts, body })
export const errText = (e: unknown) => (e instanceof Error ? e.message : String(e))

/** Server-sent events over fetch (Bearer header or the session cookie). onEvent gets each parsed `data:` JSON; resolves when the stream ends. */
export async function sse(path: string, onEvent: (ev: any) => void, signal: AbortSignal) {
  const token = getToken()
  const res = await fetch(apiUrl(path), { credentials: 'same-origin', headers: { ...(token ? { authorization: `Bearer ${token}` } : {}), accept: 'text/event-stream' }, signal })
  if (!res.ok) {
    const body = await res.json().catch(() => ({}))
    if (res.status === 401) onUnauthorized()
    throw new ApiError(body.error || `服务器返回 ${res.status}`, res.status)
  }
  const reader = res.body!.getReader()
  const dec = new TextDecoder()
  let buf = ''
  for (;;) {
    const { done, value } = await reader.read()
    if (done) break
    buf += dec.decode(value, { stream: true })
    let i: number
    while ((i = buf.indexOf('\n\n')) >= 0) {
      const chunk = buf.slice(0, i)
      buf = buf.slice(i + 2)
      const data = chunk.split('\n').filter(l => l.startsWith('data:')).map(l => l.slice(5).trimStart()).join('\n')
      if (!data) continue
      let event
      try { event = JSON.parse(data) } catch { console.warn('未能解析搜索事件'); continue }
      onEvent(event)
    }
  }
}

/** Emby image through the server's proxy (/v1/img/emby/...). Pass through mediaUrl() before use. */
export function embyImg(ref: ImgRef | null | undefined, w = 300, type = 'Primary'): string {
  if (!ref || !ref.id) return ''
  return `/v1/img/emby/${encodeURIComponent(ref.id)}?type=${type}&w=${w}${ref.tag ? `&tag=${encodeURIComponent(ref.tag)}` : ''}`
}

// ---------- types (field names as the server returns them) ----------

/** Who is signed in: an Emby account (kind emby) or the APP_TOKEN (kind app, always admin). */
export interface Me { id: string; name: string; admin: boolean; kind: 'emby' | 'app'; adult?: boolean }
export interface EmbyUser { id: string; name: string; admin: boolean; disabled: boolean; lastActivity: string; lastLogin: string; allFolders: boolean; folders: number }
export interface InviteUse { userId: string; name: string; at: number }
export interface Invite {
  id: string; code: string; note: string; maxUses: number; uses: InviteUse[]; expires: number; revoked: boolean; created: number; createdBy: string
  state: 'active' | 'used' | 'expired' | 'revoked'
}

export type Kind = 'movie' | 'tv'
export interface ImgRef { id: string; tag?: string }

export interface LibHit { id: string; name: string; lib: string }
export interface MediaBrief {
  type: Kind; tmdbid: number | null; title: string; year: string; originalTitle?: string
  poster: string | null; backdrop?: string | null; overview?: string; vote?: number; library?: LibHit | null
}
export interface Person { id: number; name: string; role?: string; dept?: string; photo: string | null }
export interface MediaDetail {
  media: MediaBrief & {
    genres?: string[]; status?: string; date?: string; country?: string[]; tagline?: string; people?: Person[]
  }
  seasons: { season: number; name: string; episodes: number; airDate: string; poster: string | null }[]
  library: { ok: boolean; found: boolean; id?: string; lib?: string; seasons?: Record<string, number[]> } | null
  subscriptions: Subscription[]
}
export interface MediaRelated {
  recommendations: MediaBrief[]
  keywords: { id: number; name: string }[]
  collection: { id: number; name: string; parts: MediaBrief[] } | null
}

export interface Subscription {
  id: number; title: string; year: string; type: Kind; season: number | null; tmdbid: number | null; source: string
  poster: string | null; backdrop?: string | null; state: string; total: number | null; lack: number | null
  lastSearch: string | null; lastUpdate: string | null; by?: string; start?: number
}
/** GET /v1/subscriptions/status: the RSS check and the auto-subscribe helper (Bangumi new anime). */
export interface SubJobs {
  search: { everyMin: number }
  rss: { everyMin: number; last: { at: number; releases: number; new: number; matched: { id: number; title: string; release: string; searched: boolean; submitted?: number; note?: string }[]; errors: string[] } | null }
  auto: { source: string; enabled: boolean; maxTotal: number; block: string[] | null
    last: { at: number; seen: number; existing: number; added: { id: number; name: string; season: number; start: number }[]; skipped: { name: string; why: string }[]; error?: string } | null }
}
export interface SubEpisode { ep: number; tmdbEp: number; state: string; hash: string | null; detail: string }
export interface SubDetail {
  ok: boolean; error?: string; warnings?: string[]
  sub: { id: number; name: string; year: string; season: number | null; source: string; total: number; lack: number | null; state: string; user: string; lastSearch: string; lastUpdate: string; poster: string | null }
  tmdb: { id: number | null; season: number; offset: number; episodes: number; aired: number }
  episodes: SubEpisode[]
}

export interface Source { id: string; name: string; kind: string; enabled: boolean; note: string; desc?: string }
export interface Resource {
  id: string; title: string; size: number; seeders: number; peers: number; magnet: string; source: string; indexer: string
  pubdate: string; group: string; res: string; codec: string; effect: string; season: number | null; episodes: number[]; se: string
  score: number | null; why: string[]; excluded: string | null; recommended: boolean; have: number; tags: string[]
}
export interface SearchTask { name: string; state: string; pages: number; raw: number; kept: number; error?: string }
export interface SearchData {
  ok?: boolean; error?: string | null; notice?: string | null; elapsed: number; season: number | null
  media: { tmdbid: number; title: string; year: string; type: Kind } | null
  library: { have: number[]; aired: number[] } | null
  groups: [string, number][]; sources: [string, number][]; results: Resource[]
}

export interface Step { key: string; label: string; state: 'done' | 'active' | 'pending' | 'error' | 'skipped'; last?: string }
export interface Task {
  hash: string; status: string; stage: string; steps: Step[]; failed: boolean; dir: string; name: string; added: number
  percent?: number | null; title: string; year?: string; season?: number; episodes?: number[]; type: Kind; size?: number
  rate?: number; eta?: number; stalled?: number | null; bufferAt?: number | null; source?: string
}
export interface AdultRow { code: string; name: string; stage: string; at: number; percent?: number | null; failed: boolean; done?: boolean; error?: string; steps?: Step[] }
export interface Pipeline { ok: boolean; tasks: Task[]; adult: AdultRow[] }
export interface TaskEvent { at: number; step: string; level: string; msg: string }
export interface Candidate {
  id: string; title: string; size: number; seeders: number; magnet: string; score: number | null
  recommended: boolean; current: boolean; blacklisted?: string | null
}

export interface Overview {
  pipeline: { downloading: number; waiting: number; failed: number } | null
  qb: { active: number; dl: number; up: number } | null
  emby: { running: { name: string; progress: number | null }[] } | null
  subscriptions: number | null
  errors?: string[]
}
export interface LibStat { id: string; name: string; type: string; movies: number; series: number; episodes: number; new7d: number; adult: boolean }
export interface Stats {
  ok?: boolean; at?: number; errors?: string[]; error?: string; refreshing?: boolean
  libraries?: LibStat[]
  storage?: { c115?: { total: number; used: number; remain: number }; nas?: { free: number; dl?: number; up?: number } }
  ingest?: { byKind?: Record<string, Record<string, number>>; done7d?: number; blacklisted?: number }
}

export interface HealthItem { id: string; title: string; detail?: string; task?: string; emby?: string; action?: string }
export interface HealthCheck { key: string; title: string; severity: 'error' | 'warn' | 'info'; count: number; hint?: string; items?: HealthItem[] }
export interface Health { ok?: boolean; at?: number; total?: number; errors?: string[]; checks?: HealthCheck[]; error?: string; refreshing?: boolean }

export interface EmbyBrief {
  id: string; name: string; type: string; year: number | null; series: string | null; seriesId: string | null
  season: number | null; episode: number | null; image: ImgRef | null; added: string | null; count: number | null
  favorite?: boolean; watched?: boolean; scraped: boolean; progress?: number; backdrop?: ImgRef | null; overview?: string; genres?: string[]; rating?: number | null; minutes?: number
}
export interface EmbyDetail {
  canTrack: boolean
  item: EmbyBrief & { overview: string; genres: string[]; rating: number | null; status: string; path: string; providers: Record<string, string>; backdrop: ImgRef | null }
  seasons: { season: number; episodes: EmbyBrief[] }[]
}

/** /v1/emby/item/{id}/related: Emby's people (crew first) and the library's similar items. */
export interface EmbyRelated {
  people: { id: string; name: string; role: string; kind: 'cast' | 'crew'; photo: ImgRef | null; tmdb?: string }[]
  studios: string[]
  similar: EmbyBrief[]
  similarError?: string
}

export interface Session {
  user: string; client: string; device: string; paused: boolean; position: number; method?: string
  item: { name: string; type: string; series?: string; season?: number; episode?: number; runtime?: number; image?: ImgRef | null }
  transcode?: { video?: string; audio?: string; videoDirect?: boolean; reasons?: string[] } | null
}

export interface OfflineTask { hash: string; name: string; size: number; percent: number; status: number; rate: number; peers: number; added: number; dir: string | null; ours: boolean }
export interface QbTorrent {
  hash: string; name: string; size: number; total_size: number; progress: number; dlspeed: number; upspeed: number; eta: number
  state: string; category: string; added_on: number; num_seeds: number; ratio: number; save_path: string
}
export interface OlTask { id: string; name: string; state: number; status: string; progress: number; error: string; total: number }
