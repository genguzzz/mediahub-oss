import { Capacitor } from '@capacitor/core'
import { savedTheme, themeInfo } from './theme'

export const isNative = Capacitor.isNativePlatform()
export const savedServer = () => localStorage.getItem('mh_server') || ''
export const serverOrigin = () => isNative ? savedServer() : ''

export function parseServer(value: string) {
  const url = new URL(value.trim())
  if (!/^https?:$/.test(url.protocol) || url.username || url.password || url.pathname !== '/' || url.search || url.hash) throw new Error('服务器地址格式不正确')
  return url.origin
}

export function apiUrl(path: string, origin = serverOrigin()) {
  if (!path.startsWith('/') || path.startsWith('//') || /[\\\r\n\t]/.test(path)) throw new Error('服务路径无效')
  return origin + path
}

export function mediaUrl(path?: string | null): string {
  if (!path) return ''
  if (/^https?:\/\//i.test(path)) {
    try { return new URL(path).href } catch { return '' }
  }
  if (!/^\/(v1\/img\/|v1\/remux\/|emby\/Videos\/|v1\/subs\/file\?)/.test(path)) return ''
  const url = new URL(apiUrl(path), location.href)
  const token = localStorage.getItem('mh_token') // none in a browser signed in with an account: the cookie goes along
  if (token) url.searchParams.set('token', token)
  return url.href
}

export function initNative() {
  // Expire the legacy web cookie on upgrade.
  if (!isNative) { document.cookie = 'mh_token=; path=/; max-age=0; SameSite=Strict'; return }
  document.documentElement.classList.add('native')
  const scheme = themeInfo(savedTheme()).scheme
  import('@capacitor/status-bar').then(({ StatusBar, Style }) =>
    StatusBar.setStyle({ style: scheme === 'light' ? Style.Light : Style.Dark })
  ).catch(() => console.warn('未能设置状态栏'))
}
