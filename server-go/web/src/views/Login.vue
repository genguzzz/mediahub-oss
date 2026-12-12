<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { KeyRound, Server } from 'lucide-vue-next'
import { errText } from '../api'
import { isNative, savedServer, parseServer } from '../native'
import { signIn, store } from '../store'

/** Token gate. In the iOS app the server address is entered here too (stored in localStorage). */
const token = ref('')
const server = ref(savedServer())
const msg = ref(store.loginMessage)
const busy = ref(false)
const input = ref<HTMLInputElement>()
onMounted(() => input.value?.focus())

async function submit() {
  const t = token.value.trim()
  if (!t) return
  let origin
  if (isNative) {
    try { origin = parseServer(server.value) } catch { msg.value = '请填写完整的服务器地址，不含路径或账号'; return }
  }
  busy.value = true
  msg.value = '正在验证…'
  try {
    await signIn(t, origin)
  } catch (e) {
    msg.value = errText(e)
  } finally { busy.value = false }
}
</script>

<template>
  <div class="login">
    <form class="card" @submit.prevent="submit">
      <img src="/web/icon.svg" alt="" class="logo" />
      <h1>影库</h1>
      <p class="muted">连接你的媒体服务器，继续上次的放映。</p>
      <label v-if="isNative" class="inp"><Server :size="15" /><input v-model="server" type="url" placeholder="服务器地址，https://…" autocomplete="url" autocapitalize="off" /></label>
      <label class="inp"><KeyRound :size="15" /><input ref="input" v-model="token" type="password" placeholder="访问令牌" autocomplete="current-password" /></label>
      <button class="btn primary lg" type="submit" :disabled="busy || !token.trim()">{{ busy ? '正在验证…' : '进入影库' }}</button>
      <div v-if="msg" class="msg small" :class="{ 'err-t': !busy }">{{ msg }}</div>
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
.btn.lg { height: 48px; }
.msg { text-align: center; color: var(--text-3); }
@media(max-width:700px){.login{place-items:end center;padding-bottom:max(10vh,env(safe-area-inset-bottom));background-position:70% center}.card{padding:24px}}
</style>
