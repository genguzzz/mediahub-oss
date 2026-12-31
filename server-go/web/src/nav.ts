import { computed } from 'vue'
import { useRoute, type RouterScrollBehavior } from 'vue-router'

/**
 * Browsing pages App.vue keeps alive (by component name, at most 10, least recently used dropped). Going back
 * to one shows it exactly as it was left: no request, no skeleton, the same banner slide, the horizontal scroll
 * of each row (SlideRow) and the page scroll (scrollBehavior below). useLoad reloads a page's data in place
 * when it comes back after more than a minute. Admin pages are not kept: they show live state.
 */
export const KEEP = ['Home', 'Library', 'LibraryItem', 'Discover', 'DiscoverList', 'Explore', 'Search', 'Watch', 'Media', 'Person']

// Routes change with an out-in transition: the new page is in the document only after the old one has faded
// out, so the saved scroll position is applied then (App.vue reports the leave), not while the old page is
// still there and possibly too short to scroll that far.
let left: Promise<void> | null = null
let done = () => {}
export const routeLeaving = () => { left = new Promise(r => { done = r }) }
export const routeLeft = () => { done(); left = null }
export const scrollBehavior: RouterScrollBehavior = async (_to, _from, saved) => {
  if (left) await left
  return saved || { top: 0 }
}

// After a back swipe the system has moved the page in already; ours would be a second animation.
let swipedAt = -Infinity
window.addEventListener('popstate', e => { swipedAt = (e as PopStateEvent & { hasUAVisualTransition?: boolean }).hasUAVisualTransition ? performance.now() : -Infinity })
export const swiped = () => performance.now() - swipedAt < 500

/**
 * `key()` while the page's own route is current (see `mine` below), else the last such value. A
 * kept-alive page watches this instead of the route, so it does not load another page's query while hidden
 * and does not load again when it comes back to the query it already shows.
 */
export function pageKey(key: () => string) {
  const route = useRoute()
  // A page with meta.key (媒体库, 管理) stays one page while its address changes: it is current while its route
  // is. Any other page is one instance per address (a detail page per work): current only at that address.
  const record = route.matched[route.matched.length - 1]
  const path = route.path
  const mine = () => (record?.meta.key ? route.matched[route.matched.length - 1] === record : route.path === path)
  let last = ''
  return computed(() => (mine() ? (last = key()) : last))
}
