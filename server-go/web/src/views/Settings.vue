<script setup lang="ts">
import { ref } from 'vue'
import { computed } from 'vue'
import { KeyRound, Palette, EyeOff, Database, Info, LogOut, Sun, Moon, Server, UserRound, Smartphone } from 'lucide-vue-next'
import SettingsSection from '../components/settings/SettingsSection.vue'
import SettingRow from '../components/settings/SettingRow.vue'
import Segmented from '../components/ui/Segmented.vue'
import Switch from '../components/ui/Switch.vue'
import ErrorBox from '../components/ui/ErrorBox.vue'
import Loading from '../components/ui/Loading.vue'
import { api, post, errText } from '../api'
import { useLoad } from '../composables/load'
import { THEMES, type ThemeId } from '../theme'
import { isNative, savedServer } from '../native'
import { appLinks, onIOS, setAppLinks } from '../appLink'
import { store, signIn, setTheme, setAdult, signOut, confirm, toast, isAdmin } from '../store'

/** 设置: account (or access token), theme, adult content; for admins also server caches, config and dependency status. */
const tokenMode = computed(() => store.me?.kind === 'app')
const tokenIn = ref('')
const tokBusy = ref(false)
async function changeToken() {
  const t = tokenIn.value.trim()
  if (!t) return
  tokBusy.value = true
  try {
    await signIn(t)
    tokenIn.value = ''
    toast('已更换访问令牌')
  } catch (e) { toast(`未能更换：${errText(e)}`, true)
  } finally { tokBusy.value = false }
}
async function logout() {
  if (tokenMode.value && !(await confirm('退出登录', `清除本${isNative ? '设备' : '浏览器'}保存的访问令牌？`, '退出', false))) return
  await signOut()
  toast('已退出登录')
}
const theme = ref(store.theme)
const adult = ref(store.adult)
const onTheme = (v: ThemeId) => { theme.value = v; setTheme(v) }
const themeIcon = { dark: Moon, light: Sun } as Record<string, typeof Moon>
const themeOptions = THEMES.map(t => ({ value: t.id, label: t.label, icon: themeIcon[t.scheme] }))
async function onAdult(v: boolean) {
  adult.value = v
  try {
    await setAdult(v)
    toast(v ? '已显示成人内容' : '已隐藏成人内容')
  } catch (e) { adult.value = !v; toast(`未能保存：${errText(e)}`, true) }
}
const clearing = ref(false)
async function clearCache() {
  if (!(await confirm('清除缓存', '清除服务端的列表和详情缓存？下次打开会重新向上游读取，稍慢。', '清除', false))) return
  clearing.value = true
  try { await post('/v1/cache/clear', {}); toast('已清除缓存') } catch (e) { toast(`未能清除缓存：${errText(e)}`, true) } finally { clearing.value = false }
}
const config = useLoad(() => api('/v1/config'), { immediate: isAdmin() })
const status = useLoad(() => api('/v1/system/status').catch(e => { if (e.status === 404) return null; throw e }), { immediate: isAdmin() })
const show = (v: unknown) => (v == null ? '未设置' : Array.isArray(v) ? (v.length ? v.join('，') : '无') : typeof v === 'object' ? JSON.stringify(v) : typeof v === 'boolean' ? (v ? '开' : '关') : String(v))
</script>

<template>
  <div class="page narrow">
    <div class="page-head"><h1>设置</h1></div>

    <SettingsSection :title="tokenMode ? '访问令牌' : '账号'" :icon="tokenMode ? KeyRound : UserRound">
      <SettingRow v-if="isNative" label="服务器" :desc="savedServer() || '未设置'"><Server :size="16" class="muted" /></SettingRow>
      <SettingRow v-if="!tokenMode" :label="store.me?.name || ''" :desc="store.me?.admin ? 'Emby 管理员' : 'Emby 账号'"><UserRound :size="16" class="muted" /></SettingRow>
      <SettingRow v-if="tokenMode" label="更换访问令牌" desc="令牌保存在此设备，仅发给影库服务器。">
        <form class="row" @submit.prevent="changeToken">
          <input v-model="tokenIn" type="password" placeholder="新的访问令牌" autocomplete="new-password" style="width: 200px" />
          <button class="btn" type="submit" :disabled="tokBusy || !tokenIn.trim()">{{ tokBusy ? '正在验证…' : '更换' }}</button>
        </form>
      </SettingRow>
      <SettingRow label="退出登录" :desc="tokenMode ? '清除保存的令牌，回到登录页。' : '结束这个浏览器的登录，其他设备不受影响。'"><button class="btn danger" @click="logout"><LogOut :size="14" />退出登录</button></SettingRow>
    </SettingsSection>

    <SettingsSection title="外观" :icon="Palette">
      <SettingRow label="主题" desc="深色是默认主题。">
        <Segmented :model-value="theme" :options="themeOptions" aria-label="主题" @update:model-value="onTheme" />
      </SettingRow>
    </SettingsSection>

    <SettingsSection v-if="onIOS" title="影库 App" :icon="Smartphone">
      <SettingRow label="显示“App 播放”按钮" desc="在影片、分集和播放页提供按钮，跳转到本机的影库 App 播放。需已安装 App，仅对此浏览器生效。">
        <Switch :model-value="appLinks()" aria-label="显示 App 播放按钮" @update:model-value="setAppLinks" />
      </SettingRow>
    </SettingsSection>

    <SettingsSection title="成人内容" :icon="EyeOff">
      <SettingRow label="显示 AV / 里番媒体库和成人来源" :desc="tokenMode ? '关闭时，媒体库、最新入库、继续观看和资源来源都会隐藏这些内容。' : '只对你的账号生效，并且只显示 Emby 允许你看的媒体库。'">
        <Switch :model-value="adult" aria-label="显示成人内容" @update:model-value="onAdult" />
      </SettingRow>
    </SettingsSection>

    <SettingsSection v-if="isAdmin()" title="缓存" :icon="Database">
      <SettingRow label="清除服务端缓存" desc="列表显示的不是最新内容时使用。"><button class="btn" :disabled="clearing" @click="clearCache">{{ clearing ? '正在清除…' : '清除缓存' }}</button></SettingRow>
      <div class="cfg">
        <div class="xs muted" style="margin-bottom: 6px">服务端配置（只读）</div>
        <ErrorBox v-if="config.error.value" :text="config.error.value" @retry="config.reload" />
        <Loading v-else-if="!config.data.value" />
        <dl v-else class="kv"><template v-for="(v, k) in config.data.value.values || config.data.value" :key="k"><dt>{{ k }}<span v-if="(config.data.value.overridden || []).includes(k)" class="tag info" style="margin-left: 6px">已修改</span></dt><dd class="mono">{{ show(v) }}</dd></template></dl>
      </div>
    </SettingsSection>

    <SettingsSection v-if="isAdmin()" title="系统状态" :icon="Info">
      <template #aside><RouterLink to="/health">健康检查</RouterLink></template>
      <ErrorBox v-if="status.error.value" :text="status.error.value" style="margin: 10px 0" @retry="status.reload" />
      <Loading v-else-if="status.loading.value && !status.data.value" />
      <div v-else-if="!status.data.value" class="xs muted" style="padding: 12px 0">服务端还没有提供依赖状态</div>
      <template v-else>
        <SettingRow v-if="status.data.value.version" label="版本"><span class="mono">{{ status.data.value.version }}</span></SettingRow>
        <SettingRow v-for="d in status.data.value.deps || []" :key="d.name" :label="d.name" :desc="d.error">
          <span class="row small"><span class="dot" :class="d.ok ? 'ok' : 'bad'"></span>{{ d.ok ? '正常' : '异常' }}<span v-if="d.ms != null" class="muted tnum">{{ d.ms }} ms</span></span>
        </SettingRow>
        <div v-if="(status.data.value.missing || []).length" class="xs warn-t" style="padding: 10px 0 14px">未配置：{{ status.data.value.missing.join('，') }}（相关功能不可用）</div>
      </template>
    </SettingsSection>
  </div>
</template>

<style scoped>
.narrow { max-width: 920px; }
.cfg { padding: 12px 0 16px; border-top: 1px solid var(--line); }
</style>
