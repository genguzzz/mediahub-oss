import { reactive } from 'vue'
import { api, errText, getToken, setToken, setUnauthorizedHandler, setServices, type Services, type Overview, type Subscription } from './api'
import { isNative } from './native'
import { applyTheme, savedTheme, type ThemeId } from './theme'

/** App-wide state: sign-in, preferences, toasts, the confirm dialog and a few shared lookups. */
export const store = reactive({
  authed: false,
  checking: !!getToken(),
  loginMessage: '',
  theme: savedTheme(),
  adult: localStorage.getItem('mh_adult') === '1',
  /** running ingest tasks (navigation badge), from /v1/overview */
  running: 0,
  /** tmdbid → subscription, for 已订阅 badges on media cards */
  subs: new Map<string, Subscription>(),
  subsLoaded: false,
})

export function setTheme(t: ThemeId) {
  store.theme = t
  const scheme = applyTheme(t)
  if (isNative) {
    import('@capacitor/status-bar').then(({ StatusBar, Style }) => StatusBar.setStyle({ style: scheme === 'dark' ? Style.Dark : Style.Light })).catch(() => {})
  }
}

export function setAdult(on: boolean) {
  store.adult = on
  localStorage.setItem('mh_adult', on ? '1' : '0')
}

export async function signIn(token: string, origin?: string) {
  const state = await api<Services>('/v1/session', { quiet401: true, token, origin })
  if (typeof state?.emby !== 'boolean') throw new Error('未能识别影库服务器')
  if (isNative && origin) localStorage.setItem('mh_server', origin)
  setServices(state)
  setToken(token)
  store.authed = true
  store.loginMessage = ''
}

export function signOut(message = '') {
  setToken('')
  setServices()
  store.subs.clear()
  store.running = 0
  store.subsLoaded = false
  store.authed = false
  store.loginMessage = message
}

setUnauthorizedHandler(() => {
  if (!getToken()) return
  signOut('访问令牌不正确或已更换，请重新输入')
})

// ---------- toasts ----------
export interface Toast { id: number; text: string; error: boolean }
export const toasts = reactive<Toast[]>([])
let toastSeq = 0
export function toast(text: string, error = false) {
  const id = ++toastSeq
  toasts.push({ id, text, error })
  setTimeout(() => {
    const i = toasts.findIndex(t => t.id === id)
    if (i >= 0) toasts.splice(i, 1)
  }, error ? 7000 : 3500)
}
export const toastError = (what: string, e: unknown) => toast(`${what}：${errText(e)}`, true)

// ---------- confirm ----------
export const confirmState = reactive({ open: false, title: '', message: '', ok: '确定', danger: true, resolve: null as null | ((v: boolean) => void) })
/** Ask before a destructive or important action. Resolves true when confirmed. */
export function confirm(title: string, message: string, ok = '确定', danger = true): Promise<boolean> {
  confirmState.resolve?.(false)
  return new Promise(resolve => Object.assign(confirmState, { open: true, title, message, ok, danger, resolve }))
}
export function answerConfirm(v: boolean) {
  const r = confirmState.resolve
  confirmState.open = false
  confirmState.resolve = null
  r?.(v)
}

/** Runs fn and toasts its error; returns undefined on failure. */
export async function attempt<T>(failText: string, fn: () => Promise<T>): Promise<T | undefined> {
  try { return await fn() } catch (e) { toastError(failText, e); return undefined }
}

// ---------- shared lookups ----------
export async function loadSubs(force = false) {
  if (store.subsLoaded && !force) return
  try {
    const r = await api<{ items: Subscription[] }>('/v1/subscriptions', { timeoutMs: 45000 })
    const m = new Map<string, Subscription>()
    for (const s of r.items || []) if (s.tmdbid) m.set(`${s.type}:${s.tmdbid}`, s)
    store.subs = m
    store.subsLoaded = true
  } catch (e) {
    console.warn('subscriptions for badges:', errText(e))
  }
}

/** Running count for the 入库任务 badge, every 60 s while the page is visible. */
export function startTaskBadge() {
  const tick = async () => {
    if (document.hidden || !store.authed) return
    try {
      const o = await api<Overview>('/v1/overview', { timeoutMs: 45000 })
      store.running = o?.pipeline ? o.pipeline.downloading + o.pipeline.waiting : 0
    } catch { store.running = 0 }
  }
  tick()
  const timer = setInterval(tick, 60000)
  return () => clearInterval(timer)
}
