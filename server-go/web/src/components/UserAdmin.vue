<script setup lang="ts">
import { ref } from 'vue'
import { Users, Shield, UserX, UserPlus, Library, KeyRound, Ban, CircleCheck, Trash2 } from 'lucide-vue-next'
import Empty from './ui/Empty.vue'
import ErrorBox from './ui/ErrorBox.vue'
import Modal from './ui/Modal.vue'
import Loading from './ui/Loading.vue'
import Switch from './ui/Switch.vue'
import { api, post, errText, type EmbyUser } from '../api'
import { useLoad } from '../composables/load'
import { attempt, confirm, toast, store } from '../store'
import { ago } from '../fmt'

/**
 * Emby 管理 → 用户. A web account is the Emby account: 新建用户 creates one (policy from the template user),
 * 删除 deletes it in Emby (with its watch history) and signs it out everywhere.
 */
const users = useLoad(() => api<{ users: EmbyUser[] }>('/v1/embyadmin/users'))
const isSelf = (u: EmbyUser) => store.me?.kind === 'emby' && store.me.id === u.id

// 新建用户
const creating = ref(false)
const newName = ref('')
const newPw = ref('')
const newBusy = ref(false)
function openCreate() { newName.value = ''; newPw.value = ''; creating.value = true }
async function create() {
  newBusy.value = true
  const r = await attempt('未能创建用户', () => post('/v1/embyadmin/users', { username: newName.value.trim(), password: newPw.value }, { timeoutMs: 60000 }))
  newBusy.value = false
  if (r !== undefined) { toast(`已创建用户「${newName.value.trim()}」`); creating.value = false; users.reload() }
}

// 重设密码
const resetting = ref<EmbyUser | null>(null)
const resetPw = ref('')
const resetBusy = ref(false)
async function reset() {
  const u = resetting.value!
  resetBusy.value = true
  const r = await attempt('未能重设密码', () => post(`/v1/embyadmin/users/${u.id}/password`, { password: resetPw.value }))
  resetBusy.value = false
  if (r !== undefined) { toast(`已重设「${u.name}」的密码${r.sessions ? `，已让 ${r.sessions} 处登录退出` : ''}`); resetting.value = null; resetPw.value = '' }
}

// 禁用 / 启用
async function toggleDisabled(u: EmbyUser) {
  const off = !u.disabled
  if (off && !(await confirm('禁用用户', `禁用「${u.name}」？它会在所有设备上退出登录，之后不能登录 Emby 和影库，直到重新启用。`, '禁用'))) return
  const r = await attempt(off ? '未能禁用' : '未能启用', () => post(`/v1/embyadmin/users/${u.id}/disabled`, { disabled: off }))
  if (r !== undefined) { toast(off ? `已禁用「${u.name}」` : `已启用「${u.name}」`); users.reload() }
}

// 删除: one action for the web account and the Emby account, which are the same.
async function remove(u: EmbyUser) {
  const ok = await confirm('删除用户', `删除「${u.name}」？这会删除这个 Emby 账号以及它的观看记录、播放进度和收藏，并让它在所有设备上退出登录。此操作不能撤销。`, '删除')
  if (!ok) return
  const r = await attempt('未能删除用户', () => api(`/v1/embyadmin/users/${u.id}`, { method: 'DELETE' }))
  if (r !== undefined) { toast(`已删除「${u.name}」`); users.reload() }
}

// 可见媒体库
const userOpen = ref<EmbyUser | null>(null)
const ul = ref<any>(null)
const ulErr = ref('')
const ulAll = ref(false)
const ulSel = ref<string[]>([])
const ulBusy = ref(false)
async function openUser(u: EmbyUser) {
  userOpen.value = u; ul.value = null; ulErr.value = ''
  try {
    const r = await api(`/v1/embyadmin/users/${u.id}/libraries`)
    ul.value = r; ulAll.value = !!r.all; ulSel.value = (r.folders || []).filter((f: any) => f.enabled).map((f: any) => f.id)
  } catch (e) { ulErr.value = errText(e) }
}
const toggleFolder = (id: string, on: boolean) => { ulSel.value = on ? [...ulSel.value, id] : ulSel.value.filter(x => x !== id) }
async function saveUser() {
  const u = userOpen.value!
  if (!ulAll.value && !ulSel.value.length && !(await confirm('不选任何媒体库', `「${u.name}」将看不到任何媒体库，确定？`, '确定'))) return
  ulBusy.value = true
  const r = await attempt('未能保存', () => post(`/v1/embyadmin/users/${u.id}/libraries`, { all: ulAll.value, folders: ulSel.value }))
  ulBusy.value = false
  if (r !== undefined) { toast('已保存'); userOpen.value = null; users.reload() }
}
</script>

<template>
  <div class="row"><button class="btn primary" @click="openCreate"><UserPlus :size="14" />新建用户</button><span class="xs muted">也可以在「邀请码」里发邀请码，让对方自己注册。</span></div>
  <ErrorBox v-if="users.error.value" :text="users.error.value" @retry="users.reload" />
  <div v-else-if="!users.data.value" class="cards"><div v-for="i in 3" :key="i" class="skel" style="height: 120px"></div></div>
  <Empty v-else-if="!users.data.value.users?.length" :icon="Users" text="没有用户" />
  <div v-else class="cards">
    <article v-for="u in users.data.value.users" :key="u.id" class="panel user">
      <div class="row">
        <span class="avatar">{{ (u.name || '?').slice(0, 1).toUpperCase() }}</span>
        <div class="grow">
          <div class="row"><b class="ellipsis">{{ u.name }}</b><span v-if="isSelf(u)" class="tag">你</span><span v-if="u.admin" class="tag info"><Shield :size="10" />管理员</span><span v-if="u.disabled" class="tag bad"><UserX :size="10" />已禁用</span></div>
          <div class="xs muted">可见媒体库：{{ u.allFolders ? '全部' : `${u.folders} 个` }} · 最近活动 {{ ago(u.lastActivity) || '从未' }}</div>
        </div>
      </div>
      <div class="row wrap">
        <button class="btn sm" @click="openUser(u)"><Library :size="13" />可见媒体库</button>
        <button class="btn sm" @click="resetting = u; resetPw = ''"><KeyRound :size="13" />重设密码</button>
        <button v-if="!isSelf(u)" class="btn sm" @click="toggleDisabled(u)"><component :is="u.disabled ? CircleCheck : Ban" :size="13" />{{ u.disabled ? '启用' : '禁用' }}</button>
        <button v-if="!isSelf(u)" class="btn sm danger" @click="remove(u)"><Trash2 :size="13" />删除</button>
      </div>
    </article>
  </div>

  <Modal :open="creating" title="新建用户" narrow @close="creating = false">
    <form class="stack" style="gap: 12px" @submit.prevent="create">
      <label class="field"><span>用户名</span><input v-model="newName" autocomplete="off" autocapitalize="off" spellcheck="false" placeholder="2–32 个字符" /></label>
      <label class="field"><span>密码</span><input v-model="newPw" type="password" autocomplete="new-password" placeholder="至少 6 个字符" /></label>
      <div class="xs muted">权限照模板用户设置（EMBY_USER_TEMPLATE）；没有模板时可以看全部非成人媒体库，不是管理员。</div>
    </form>
    <template #foot>
      <button class="btn" @click="creating = false">取消</button>
      <button class="btn primary" :disabled="newBusy || newName.trim().length < 2 || newPw.length < 6" @click="create">{{ newBusy ? '正在创建…' : '创建' }}</button>
    </template>
  </Modal>

  <Modal :open="!!resetting" :title="`重设密码：${resetting?.name || ''}`" narrow @close="resetting = null">
    <form class="stack" style="gap: 12px" @submit.prevent="reset">
      <label class="field"><span>新密码</span><input v-model="resetPw" type="password" autocomplete="new-password" placeholder="至少 6 个字符" /></label>
      <div class="xs muted">这个账号在其他设备上的登录会退出。</div>
    </form>
    <template #foot>
      <button class="btn" @click="resetting = null">取消</button>
      <button class="btn primary" :disabled="resetBusy || resetPw.length < 6" @click="reset">{{ resetBusy ? '正在保存…' : '重设' }}</button>
    </template>
  </Modal>

  <Modal :open="!!userOpen" :title="`可见媒体库：${userOpen?.name || ''}`" narrow @close="userOpen = null">
    <ErrorBox v-if="ulErr" :text="ulErr" @retry="openUser(userOpen!)" />
    <Loading v-else-if="!ul" text="正在读取" />
    <div v-else class="stack" style="gap: 4px">
      <div class="row ur"><b class="grow">全部媒体库</b><Switch v-model="ulAll" aria-label="全部媒体库" /></div>
      <label v-for="f in ul.folders" :key="f.id" class="check ur" :class="{ muted: ulAll }">
        <input type="checkbox" :checked="ulAll || ulSel.includes(f.id)" :disabled="ulAll" @change="toggleFolder(f.id, ($event.target as HTMLInputElement).checked)" />{{ f.name }}
      </label>
    </div>
    <template #foot>
      <button class="btn" @click="userOpen = null">取消</button>
      <button class="btn primary" :disabled="!ul || ulBusy" @click="saveUser">{{ ulBusy ? '正在保存…' : '保存' }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.user { display: grid; gap: 12px; align-content: start; }
.avatar { width: 40px; height: 40px; flex: none; border-radius: 50%; display: grid; place-items: center; background: var(--accent-bg); color: var(--accent-ink); font-weight: 700; font-size: var(--fs-xl); }
.ur { padding: 8px 2px; border-bottom: 1px solid var(--line); }
</style>
