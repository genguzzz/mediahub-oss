import { createRouter, createWebHashHistory } from 'vue-router'
import Home from './views/Home.vue'
import { isAdmin, store } from './store'
import { scrollBehavior } from './nav'

// Back from the sign-in service at the front page (Login.vue): go on to the page that asked for it. Before the router
// reads the address.
const back = sessionStorage.getItem('mh_return')
if (back && !location.hash) history.replaceState(history.state, '', back)
sessionStorage.removeItem('mh_return')

// meta.key: pages whose address changes within them (媒体库's library, 管理's tab) keep one key, so switching
// does not run the page transition over the title and tabs; only their content changes.
// Hash history: the Go server serves index.html only at /, and the iOS app loads it from its own origin.
// Paths match the old UI's hashes, so links such as #/tasks?hash=… keep working.
export const router = createRouter({
  history: createWebHashHistory(),
  routes: [
    { path: '/', redirect: '/home' },
    { path: '/home', component: Home, meta: { title: '首页' } },
    { path: '/watch', component: () => import('./views/Watch.vue'), meta: { title: '观看记录' } },
    { path: '/person/:id', component: () => import('./views/Person.vue'), props: true, meta: { title: '人物作品', nav: '/discover' } },
    { path: '/library/:view?', component: () => import('./views/Library.vue'), props: true, meta: { title: '媒体库', key: '/library' } },
    { path: '/item/:id', component: () => import('./views/LibraryItem.vue'), props: true, meta: { title: '媒体库', nav: '/library' } },
    { path: '/play/:id', component: () => import('./views/Player.vue'), props: true, meta: { title: '播放', bare: true } },
    { path: '/discover', component: () => import('./views/Discover.vue'), meta: { title: '发现' } },
    { path: '/discover/:id', component: () => import('./views/DiscoverList.vue'), props: true, meta: { title: '榜单', nav: '/discover' } },
    { path: '/explore', component: () => import('./views/Explore.vue'), meta: { title: '探索' } },
    { path: '/media/:type/:id', component: () => import('./views/Media.vue'), props: true, meta: { title: '作品', nav: '/discover' } },
    { path: '/search', component: () => import('./views/Search.vue'), meta: { title: '搜索' } },
    { path: '/resources', component: () => import('./views/Resources.vue'), meta: { title: '资源搜索', keyFull: true, admin: true } },
    { path: '/subscribe', component: () => import('./views/Subscribe.vue'), meta: { title: '我的订阅', admin: true } },
    { path: '/subscribe/:id', redirect: to => ({ path: '/subscribe', query: { id: String(to.params.id) } }) },
    { path: '/tasks', component: () => import('./views/Tasks.vue'), meta: { title: '入库任务', admin: true } },
    // 管理: one page whose tabs are the dashboard, Emby libraries, downloaders, users, health and log; the old
    // separate pages redirect to their tab, so links such as #/health keep working.
    { path: '/dashboard', redirect: '/admin' },
    { path: '/downloads', redirect: '/admin/downloads' },
    { path: '/health', redirect: '/admin/health' },
    { path: '/admin/invites', redirect: '/admin/users' },
    { path: '/admin/tasks', redirect: '/admin/libraries' },
    { path: '/admin/:tab?', component: () => import('./views/Admin.vue'), props: true, meta: { title: '管理', admin: true, key: '/admin' } },
    { path: '/settings', component: () => import('./views/Settings.vue'), meta: { title: '设置' } },
    { path: '/:rest(.*)*', component: () => import('./views/NotFound.vue'), meta: { title: '没有这个页面' } },
  ],
  scrollBehavior,
})
// The browser's default, which vue-router turns off with a scrollBehavior: iOS needs it to show the page underneath a back swipe.
history.scrollRestoration = 'auto'

// Pages marked admin (ingest, tasks, 管理) are for administrators; the server refuses
// their calls to other accounts anyway, so this only keeps people off pages that cannot load.
router.beforeEach(to => (to.meta.admin && store.authed && !isAdmin() ? '/home' : true))

router.afterEach(to => { document.title = to.meta.title ? `${to.meta.title} · 影库` : '影库' })

// After the server is updated, an open tab still refers to the previous build's chunk names: load the new build
// at the target page (once per minute, so a really missing file shows the error instead of looping).
router.onError((err, to) => {
  if (!/dynamically imported module|Importing a module script failed/i.test(String(err?.message))) return
  const last = Number(sessionStorage.getItem('mh_reload') || 0)
  if (Date.now() - last < 60000) return
  sessionStorage.setItem('mh_reload', String(Date.now()))
  location.assign(`${location.pathname}#${to.fullPath}`)
  location.reload()
})
