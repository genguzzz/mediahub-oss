import { reactive } from 'vue'
import { api, post, errText, getToken, setToken, setUnauthorizedHandler, setServices, type Me, type Services, type Overview, type Subscription } from './api'
import { isNative } from './native'
import { dropLoaded } from './composables/load'
import { applyTheme, savedTheme, type ThemeId } from './theme'

/** App-wide state: sign-in, preferences, toasts, the confirm dialog and a few shared lookups. */
export const store = reactive({
  authed: false,
  /** at start: is there a session (cookie or saved token)? */
  checking: true,
  loginMessage: '',
  /** who is signed in */
  me: null as Me | null,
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

/** Admin pages and actions: an Emby administrator, or the APP_TOKEN. */
export const isAdmin = () => !!store.me?.admin

/** 成人内容: an account keeps it on the server (each Emby user their own); the APP_TOKEN in this device. */
export async function setAdult(on: boolean) {
  if (store.me?.kind === 'emby') {
    await post('/v1/auth/prefs', { adult: on }, { method: 'PUT' })
    store.me.adult = on
  } else {
    localStorage.setItem('mh_adult', on ? '1' : '0')
  }
  store.adult = on
}

/** Reads who is signed in (cookie or the given/saved token) and what the server offers. */
async function enter(token = getToken(), origin?: string) {
  const { user } = await api<{ user: Me }>('/v1/auth/me', { quiet401: true, token, origin })
  const state = await api<Services>('/v1/session', { quiet401: true, token, origin })
  if (typeof state?.emby !== 'boolean' || !user) throw new Error('未能识别影库服务器')
  if (isNative && origin) localStorage.setItem('mh_server', origin)
  setServices(state)
  setToken(token)
  store.me = user
  store.adult = user.kind === 'emby' ? !!user.adult : localStorage.getItem('mh_adult') === '1'
  store.authed = true
  store.loginMessage = ''
}

/** Sign in with the access token (APP_TOKEN). */
export const signIn = (token: string, origin?: string) => enter(token, origin)

/** At start: an existing session (cookie or saved token) signs in by itself; otherwise the login page shows. */
export async function resume() {
  try { await enter() } catch (e: any) {
    if (e?.status !== 401) store.loginMessage = errText(e)
  } finally { store.checking = false }
}

/**
 * Sign in with an Emby account, or register one with an invite code. In a browser the server sets an HttpOnly
 * cookie; the iOS app asks for a token instead (bearer) and keeps it like the access token.
 */
export async function signInAccount(body: { username: string; password: string; code?: string }, origin?: string) {
  const path = body.code ? '/v1/auth/register' : '/v1/auth/login'
  const r = await api<{ user: Me; token?: string }>(path, { body: { ...body, bearer: isNative }, quiet401: true, token: '', origin, timeoutMs: 60000 })
  await enter(r.token || '', origin)
}

function clearLocal(message: string) {
  dropLoaded()
  setToken('')
  setServices()
  store.me = null
  store.subs.clear()
  store.running = 0
  store.subsLoaded = false
  store.authed = false
  store.loginMessage = message
}

/** 退出登录: ends the session on the server (and its Emby token), then forgets it here. */
export async function signOut(message = '') {
  if (store.me?.kind === 'emby') {
    try { await post('/v1/auth/logout', {}, { quiet401: true }) } catch (e) { console.warn('未能在服务端退出：', errText(e)) }
  }
  clearLocal(message)
}

setUnauthorizedHandler(() => {
  if (!store.authed) return
  clearLocal(store.me?.kind === 'app' ? '访问令牌不正确或已更换，请重新输入' : '登录已失效，请重新登录')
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
  if (!isAdmin() || store.subsLoaded && !force) return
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
