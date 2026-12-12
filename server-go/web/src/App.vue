<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { PopoverRoot, PopoverTrigger, PopoverPortal, PopoverContent } from 'reka-ui'
import { useRouter } from 'vue-router'
import { House, LayoutDashboard, Library, History, Clapperboard, Compass, BookmarkCheck, ListChecks, HardDriveDownload, Server, HeartPulse, Settings, Menu, Sun, Moon, Magnet, ChevronDown, Users, Ticket, LogOut } from 'lucide-vue-next'
import Login from './views/Login.vue'
import GlobalSearch from './components/GlobalSearch.vue'
import Toasts from './components/ui/Toasts.vue'
import ConfirmHost from './components/ui/ConfirmHost.vue'
import SeasonPicker from './components/SeasonPicker.vue'
import NavDrawer from './components/NavDrawer.vue'
import Loading from './components/ui/Loading.vue'
import { store, resume, setTheme, startTaskBadge, loadSubs, isAdmin, signOut, toast } from './store'
import { THEMES } from './theme'
import { KEEP, routeLeaving, routeLeft } from './nav'

// admin: only for administrators (Emby administrators and the access token); other accounts watch and browse.
const allPrimary = [
  { to: '/home', label: '首页', icon: House },
  { to: '/library', label: '媒体库', icon: Library },
  { to: '/discover', label: '发现', icon: Compass },
  { to: '/subscribe', label: '订阅', icon: BookmarkCheck, admin: true },
]
// Secondary pages, grouped: the PC header's 更多 menu and the mobile menu sheet both use these groups.
const allGroups = [
  { title: '观看', items: [{ to: '/watch', label: '观看记录', icon: History }, { to: '/explore', label: '分类探索', icon: Clapperboard }] },
  { title: '入库', items: [{ to: '/resources', label: '资源搜索', icon: Magnet, admin: true }, { to: '/tasks', label: '入库任务', icon: ListChecks, admin: true }, { to: '/downloads', label: '下载器', icon: HardDriveDownload, admin: true }] },
  { title: '系统', items: [{ to: '/dashboard', label: '仪表盘', icon: LayoutDashboard, admin: true }, { to: '/admin', label: 'Emby 管理', icon: Server, admin: true }, { to: '/admin/users', label: '用户', icon: Users, admin: true }, { to: '/admin/invites', label: '邀请码', icon: Ticket, admin: true }, { to: '/health', label: '健康检查', icon: HeartPulse, admin: true }, { to: '/settings', label: '设置', icon: Settings }] },
]
const primary = computed(() => allPrimary.filter(n => !n.admin || isAdmin()))
const groups = computed(() => allGroups.map(g => ({ ...g, items: g.items.filter(n => !n.admin || isAdmin()) })).filter(g => g.items.length))
const tools = computed(() => groups.value.flatMap(g => g.items))
const badge = computed<Record<string, number>>(() => ({ '/tasks': store.running }))
const drawer = ref(false)
const nextTheme = computed(() => THEMES[(THEMES.findIndex(t => t.id === store.theme) + 1) % THEMES.length])
const route = useRoute()
const navPath = computed(() => (route.meta.nav as string) || route.path)
// /admin/users and /admin/invites are menu entries of their own: Emby 管理 is "on" only for its other tabs.
const isOn = (to: string) => navPath.value === to || navPath.value.startsWith(to + '/') && !(to === '/admin' && /^\/admin\/(users|invites)/.test(navPath.value))
const more = ref(false)
const account = ref(false)
watch(() => route.fullPath, () => { more.value = false; drawer.value = false; account.value = false })
resume()
const router = useRouter()
watch(() => store.authed, (on, _, cleanup) => {
  if (!on) return
  if (route.meta.admin && !isAdmin()) router.replace('/home')
  if (isAdmin()) cleanup(startTaskBadge())
  loadSubs()
}, { immediate: true })
const role = computed(() => (store.me?.kind === 'app' ? '访问令牌' : store.me?.admin ? '管理员' : '成员'))
async function logout() {
  account.value = false
  await signOut()
  toast('已退出登录')
}
</script>

<template>
  <Loading v-if="store.checking" text="正在连接影库" />
  <Login v-else-if="!store.authed" />
  <template v-else>
  <RouterView v-if="route.meta.bare" v-slot="{ Component }">
    <Transition name="route" mode="out-in"><component :is="Component" :key="route.path" /></Transition>
  </RouterView>
  <!-- hidden, not removed, while the player is open, so the kept-alive pages survive it (nav.ts KEEP) -->
  <div v-show="!route.meta.bare" class="shell">
    <header>
      <RouterLink to="/home" class="brand"><img src="/web/icon.svg" width="37" height="37" alt="" />影库</RouterLink>
      <nav aria-label="主导航">
        <RouterLink v-for="n in primary" :key="n.to" :to="n.to" class="nav" :class="{ on: isOn(n.to) }">
          <component :is="n.icon" class="only-sm" :size="21" />{{ n.label }}
        </RouterLink>
        <PopoverRoot v-model:open="more">
          <PopoverTrigger class="nav hide-sm" :class="{ on: tools.some(n => isOn(n.to)) }" aria-label="更多">
            更多<ChevronDown :size="14" />
          </PopoverTrigger>
          <PopoverPortal>
            <PopoverContent class="pop menu" align="end" :side-offset="10" :collision-padding="12">
              <template v-for="(g, gi) in groups" :key="g.title">
                <div v-if="gi" class="pop-sep"></div>
                <RouterLink v-for="n in g.items" :key="n.to" :to="n.to" class="pop-i" :class="{ on: isOn(n.to) }" @click="more = false">
                  <component :is="n.icon" :size="17" />{{ n.label }}
                  <span v-if="badge[n.to]" class="tag solid">{{ badge[n.to] }}</span>
                </RouterLink>
              </template>
            </PopoverContent>
          </PopoverPortal>
        </PopoverRoot>
      </nav>
      <div class="utilities">
        <GlobalSearch />
        <RouterLink to="/watch" class="btn ghost icon hide-sm" aria-label="观看记录" title="观看记录"><History :size="19" /></RouterLink>
        <button class="btn ghost icon" :aria-label="`切换到${nextTheme.label}`" :title="`切换到${nextTheme.label}`" @click="setTheme(nextTheme.id)">
          <component :is="nextTheme.scheme === 'light' ? Sun : Moon" :size="19" />
        </button>
        <RouterLink v-if="isAdmin()" to="/admin" class="btn icon server hide-sm" aria-label="Emby 管理" title="Emby 管理"><Server :size="17" /></RouterLink>
        <PopoverRoot v-model:open="account">
          <PopoverTrigger class="btn ghost icon acct" :aria-label="`账号：${store.me?.name || ''}`" :title="store.me?.name">
            <span class="avatar">{{ (store.me?.name || '?').slice(0, 1).toUpperCase() }}</span>
          </PopoverTrigger>
          <PopoverPortal>
            <PopoverContent class="pop menu" align="end" :side-offset="10" :collision-padding="12">
              <div class="who"><b class="ellipsis">{{ store.me?.name }}</b><span class="xs muted">{{ role }}</span></div>
              <div class="pop-sep"></div>
              <RouterLink to="/settings" class="pop-i" @click="account = false"><Settings :size="17" />设置</RouterLink>
              <button class="pop-i" @click="logout"><LogOut :size="17" />退出登录</button>
            </PopoverContent>
          </PopoverPortal>
        </PopoverRoot>
        <button class="btn ghost icon only-sm menu-btn" :class="{ on: tools.some(n => isOn(n.to)) }" aria-label="菜单" @click="drawer = true">
          <Menu :size="21" /><i v-if="store.running" class="menu-dot"></i>
        </button>
      </div>
    </header>
    <main>
      <RouterView v-slot="{ Component }">
        <Transition name="route" mode="out-in" @before-leave="routeLeaving" @after-leave="routeLeft" @leave-cancelled="routeLeft">
          <KeepAlive :include="KEEP" :max="10"><component :is="Component" v-if="!route.meta.bare && (!route.meta.admin || isAdmin())" :key="route.meta.keyFull ? route.fullPath : route.path" /></KeepAlive>
        </Transition>
      </RouterView>
    </main>
  </div>
  </template>
  <NavDrawer v-model:open="drawer" :groups="groups" :is-on="isOn" :badge="badge" />
  <Toasts /><ConfirmHost /><SeasonPicker />
</template>

<style scoped>
header,nav,.brand,.utilities,.nav { display:flex;align-items:center }
header { position: sticky;top:0;z-index:40;background:var(--glass);padding:env(safe-area-inset-top) var(--gutter) 0;min-height:calc(70px + env(safe-area-inset-top));border-bottom:1px solid var(--line);gap:clamp(26px,4vw,76px) }
.brand { gap:7px;font-size:23px;font-weight:850;letter-spacing:2px;color:var(--text-1);white-space:nowrap }
nav { gap:clamp(20px,2.25vw,44px) }
.nav { position:relative;background:none;border:none;padding:10px 0;color:var(--text-2);font-size:15px;cursor:pointer;font-weight:550;gap:4px;white-space:nowrap }
.on,.nav:hover,.on svg { color:var(--accent-ink) }
.nav.on::after { content:'';position:absolute;inset:auto 24% 0;height:3px;background:var(--accent);border-radius: var(--radius-xs) }
.utilities { gap:10px;margin-left:auto }
.menu-btn { position:relative }
.menu-btn.on { color:var(--accent-ink) }
.menu-dot { position:absolute;top:6px;right:5px;width:7px;height:7px;border-radius:50%;background:var(--warn) }
.server { border-radius:50%;background:var(--accent-bg);border-color:transparent;color:var(--accent-ink) }
.menu { min-width:205px;max-height:var(--reka-popover-content-available-height);overflow:auto;padding:8px;border-radius: 15px }
.menu .pop-i { padding:11px 14px }
.who { display:grid;gap:2px;padding:8px 14px 10px;max-width:240px }
.acct .avatar { width:30px;height:30px;border-radius:50%;display:grid;place-items:center;background:var(--accent-bg);color:var(--accent-ink);font-weight:700;font-size:var(--fs-sm) }
@media(max-width:900px) {
 header{min-height:calc(58px + env(safe-area-inset-top));gap:12px}
 .brand{font-size:20px}.brand img{width:30px;height:30px}
 nav { position:fixed;inset:auto 0 0;justify-content:space-around;gap:0;background:var(--glass);backdrop-filter:blur(20px);border-top:1px solid var(--line);padding-bottom:env(safe-area-inset-bottom) }
 .nav{flex:1;flex-direction:column;font-size:11px;gap:4px;padding:9px 0 7px}
 .nav.on::after{display:none}
 .shell{padding-bottom:calc(66px + env(safe-area-inset-bottom))}
 .utilities{gap:4px}
}
</style>
