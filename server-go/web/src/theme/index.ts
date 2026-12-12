/** Registered color themes (theme/themes.css). To add one: a [data-theme] block there plus an entry here. */
export const THEMES = [
  { id: 'dark', label: '深色', scheme: 'dark' },
  { id: 'light', label: '浅色', scheme: 'light' },
] as const
export type ThemeId = (typeof THEMES)[number]['id']

const KEY = 'mh_theme'
export const themeInfo = (id: string) => THEMES.find(t => t.id === id) ?? THEMES[0]
export const savedTheme = (): ThemeId => themeInfo(localStorage.getItem(KEY) || '').id

/** Sets data-theme on <html> and the browser theme-color; returns the theme's light/dark scheme. */
export function applyTheme(id: ThemeId, save = true) {
  const t = themeInfo(id)
  if (save) localStorage.setItem(KEY, t.id)
  document.documentElement.dataset.theme = t.id
  const bg = getComputedStyle(document.documentElement).getPropertyValue('--bg-0').trim()
  if (bg) document.querySelector('meta[name="theme-color"]')?.setAttribute('content', bg)
  return t.scheme
}
