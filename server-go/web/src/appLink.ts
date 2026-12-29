// Opening 影库 on the iPhone or iPad from the web page: mediahub:// addresses are the app's own routes
// (app/src/app). A browser cannot tell whether the app is installed, so the buttons are a setting of this browser:
// on for administrators on iOS, off for everyone else until they switch it on.
import { ref } from 'vue'
import { isNative } from './native'
import { isAdmin } from './store'

// iPadOS calls itself a Mac; no Mac has a touch screen.
export const onIOS = !isNative && (/iPhone|iPad|iPod/.test(navigator.userAgent) || (/Macintosh/.test(navigator.userAgent) && navigator.maxTouchPoints > 1))

const KEY = 'mh_app_link'
const choice = ref(localStorage.getItem(KEY))
export const appLinks = () => onIOS && (choice.value ? choice.value === '1' : isAdmin())
export function setAppLinks(on: boolean) {
  choice.value = on ? '1' : '0'
  localStorage.setItem(KEY, choice.value)
}

/** The app's player for a film or an episode, from `at` seconds or from where it was left; a series opens its page. */
export function appUrl(id: string, type?: string, at?: number) {
  if (type === 'Series' || type === 'Season' || type === 'BoxSet') return `mediahub://emby/${encodeURIComponent(id)}`
  return `mediahub://player?id=${encodeURIComponent(id)}${at ? `&at=${Math.floor(at)}` : '&resume=1'}`
}
