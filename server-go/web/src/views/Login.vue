<script setup lang="ts">
import { computed, nextTick, onMounted, ref } from 'vue'
import { KeyRound, Server, User, Lock, Ticket } from 'lucide-vue-next'
import Switch from '../components/ui/Switch.vue'
import { errText } from '../api'
import { isNative, savedServer, parseServer } from '../native'
import { signIn, signInAccount, store } from '../store'

/**
 * Sign-in with an Emby account; with 使用邀请码注册 a new Emby account is created first. The access token
 * (APP_TOKEN) stays available for scripts and the owner. In the iOS app the server address is entered here too.
 */
type Mode = 'account' | 'register' | 'token'
const mode = ref<Mode>('account')
const register = computed({ get: () => mode.value === 'register', set: v => setMode(v ? 'register' : 'account') })
const username = ref('')
const password = ref('')
const confirmPw = ref('')
const code = ref('')
const token = ref('')
const server = ref(savedServer())
const msg = ref(store.loginMessage)
const busy = ref(false)
const form = ref<HTMLFormElement>()
/** What the button of the sign-in service says, when the server has one set up (web only). */
const sso = ref('')
if (!isNative) fetch('/api/auth/sso').then((r) => (r.ok ? r.json() : null)).then((v) => v?.enabled && (sso.value = v.name ? `使用 ${v.name} 登录` : '统一登录')).catch(() => {})
/** False when the sign-in service is the only way in; undefined until the server has said so. */
const local = ref<boolean | undefined>(isNative || undefined)
if (!isNative) fetch('/v1/auth/ways').then(r => r.json()).then(v => { local.value = v.local !== false }).catch(() => { local.value = true })
const withSSO = () => {
  sessionStorage.setItem('mh_return', location.hash) // router.ts comes back to it: the server does not see the hash
  location.assign('/api/auth/sso/start')
}
/** Focus the first field of the mode (the server address in the app is filled once and kept). */
const focusFirst = () => form.value?.querySelector<HTMLInputElement>('input[data-first]')?.focus()
onMounted(focusFirst)

function setMode(m: Mode) {
  mode.value = m
  msg.value = ''
  nextTick(focusFirst)
}

const ready = computed(() => {
  if (mode.value === 'token') return !!token.value.trim()
  if (!username.value.trim() || !password.value) return false
  return mode.value === 'account' || !!code.value.trim() && !!confirmPw.value
})

async function submit() {
  if (!ready.value || busy.value) return
  let origin
  if (isNative) {
    try { origin = parseServer(server.value) } catch { msg.value = '请填写完整的服务器地址，不含路径或账号'; return }
  }
  if (mode.value === 'register') {
    if (password.value.length < 6) { msg.value = '密码至少 6 个字符'; return }
    if (password.value !== confirmPw.value) { msg.value = '两次输入的密码不一致'; return }
  }
  busy.value = true
  msg.value = mode.value === 'register' ? '正在注册…' : '正在登录…'
  try {
    if (mode.value === 'token') await signIn(token.value.trim(), origin)
    else await signInAccount({ username: username.value.trim(), password: password.value, ...(mode.value === 'register' ? { code: code.value.trim() } : {}) }, origin)
  } catch (e) {
    msg.value = errText(e)
  } finally { busy.value = false }
}
const action = computed(() => (mode.value === 'register' ? (busy.value ? '正在注册…' : '注册并登录') : busy.value ? '正在登录…' : '登录'))
</script>

<template>
  <div class="login">
    <form ref="form" class="card" @submit.prevent="submit">
      <img src="/web/icon.svg" alt="" class="logo" />
      <h1>影库</h1>
      <p class="muted">{{ !local ? '登录后继续上次的放映。' : mode === 'token' ? '用访问令牌进入影库。' : mode === 'register' ? '用邀请码创建影库账号，同时就是你的 Emby 账号。' : '用你的 Emby 账号登录，继续上次的放映。' }}</p>
      <label v-if="isNative" class="inp"><Server :size="15" /><input v-model="server" type="url" placeholder="服务器地址，https://…" autocomplete="url" autocapitalize="off" /></label>

      <template v-if="!local" />
      <template v-else-if="mode === 'token'">
        <label class="inp"><KeyRound :size="15" /><input data-first v-model="token" type="password" placeholder="访问令牌" autocomplete="current-password" /></label>
      </template>
      <template v-else>
        <label v-if="mode === 'register'" class="inp"><Ticket :size="15" /><input data-first v-model="code" placeholder="邀请码" autocomplete="off" autocapitalize="characters" spellcheck="false" /></label>
        <label class="inp"><User :size="15" /><input :data-first="mode === 'account' || undefined" v-model="username" placeholder="用户名" :autocomplete="mode === 'register' ? 'off' : 'username'" autocapitalize="off" spellcheck="false" /></label>
        <label class="inp"><Lock :size="15" /><input v-model="password" type="password" placeholder="密码" :autocomplete="mode === 'register' ? 'new-password' : 'current-password'" /></label>
        <label v-if="mode === 'register'" class="inp"><Lock :size="15" /><input v-model="confirmPw" type="password" placeholder="再次输入密码" autocomplete="new-password" /></label>
        <div class="row reg"><span class="grow small">使用邀请码注册</span><Switch v-model="register" aria-label="使用邀请码注册" /></div>
      </template>

      <button v-if="local" class="btn primary lg" type="submit" :disabled="busy || !ready">{{ mode === 'token' ? (busy ? '正在验证…' : '进入影库') : action }}</button>
      <button v-if="sso && mode === 'account'" type="button" class="btn lg" :class="{ primary: local === false }" @click="withSSO">{{ sso }}</button>
      <div v-if="msg" class="msg small" :class="{ 'err-t': !busy }">{{ msg }}</div>
      <button v-if="local" type="button" class="btn ghost sm alt" @click="setMode(mode === 'token' ? 'account' : 'token')">{{ mode === 'token' ? '使用账号登录' : '使用访问令牌' }}</button>
    </form>
  </div>
</template>

<style scoped>
.login { min-height: 100vh; min-height: 100dvh; display: grid; place-items: center start; padding-left: 10vw; padding: 24px max(5vw, (100% - 1200px)/2); background: var(--hero-wash), url('/web/horizon.svg') 70% center / cover var(--hero-base); }
.card { width: min(380px, 100%); display: grid; gap: 14px; padding: 32px 28px; background: color-mix(in srgb, var(--bg-1) 77%, transparent); backdrop-filter: blur(26px); border: 1px solid #ffffff26; border-radius: 24px; box-shadow: var(--shadow); }
.logo { width: 48px; height: 48px; }
h1 { font-size: var(--fs-3xl); font-weight: 700; }
p { margin: -6px 0 4px; font-size: var(--fs-sm); line-height: 1.6; }
.inp { display: flex; align-items: center; gap: 8px; height: 48px; padding: 0 12px; background: var(--bg-2); border: 1px solid var(--line-2); border-radius: 10px; color: var(--text-3); }
.inp:focus-within { border-color: var(--accent); box-shadow: 0 0 0 3px var(--accent-bg); }
.inp input { all: unset; flex: 1; min-width: 0; color: var(--text-1); font-size: var(--fs-lg); }
.reg { padding: 0 2px; color: var(--text-2); }
.btn.lg { height: 48px; }
.alt { justify-self: center; color: var(--text-3); }
.msg { text-align: center; color: var(--text-3); }
@media(max-width:700px){.login{place-items:end center;padding-bottom:max(10vh,env(safe-area-inset-bottom));background-position:70% center}.card{padding:24px}}
</style>
