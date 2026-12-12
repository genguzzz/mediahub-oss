import { createRouter, createWebHashHistory } from 'vue-router'
import Home from './views/Home.vue'
import { isAdmin, store } from './store'

// Hash history: the Go server serves index.html only at /, and the iOS app loads it from its own origin.
// Paths match the old UI's hashes, so links such as #/tasks?hash=… keep working.
export const router = createRouter({
  history: createWebHashHistory(),
  routes: [
    { path: '/', redirect: '/home' },
    { path: '/home', component: Home, meta: { title: '首页' } },
    { path: '/watch', component: () => import('./views/Watch.vue'), meta: { title: '观看记录' } },
    { path: '/person/:id', component: () => import('./views/Person.vue'), props: true, meta: { title: '人物作品', nav: '/discover' } },
    { path: '/dashboard', component: () => import('./views/Dashboard.vue'), meta: { title: '仪表盘', admin: true } },
    { path: '/library/:view?', component: () => import('./views/Library.vue'), props: true, meta: { title: '媒体库' } },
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
    { path: '/downloads', component: () => import('./views/Downloads.vue'), meta: { title: '下载器', admin: true } },
    { path: '/admin/:tab?', component: () => import('./views/Admin.vue'), props: true, meta: { title: 'Emby 管理', admin: true } },
    { path: '/health', component: () => import('./views/Health.vue'), meta: { title: '健康检查', admin: true } },
    { path: '/settings', component: () => import('./views/Settings.vue'), meta: { title: '设置' } },
    { path: '/:rest(.*)*', component: () => import('./views/NotFound.vue'), meta: { title: '没有这个页面' } },
  ],
  scrollBehavior: (_to, _from, saved) => saved || { top: 0 },
})

// Pages marked admin (ingest, tasks, downloaders, health, Emby 管理) are for administrators; the server refuses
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
