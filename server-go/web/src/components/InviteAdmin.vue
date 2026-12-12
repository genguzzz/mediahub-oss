<script setup lang="ts">
import { ref } from 'vue'
import { Ticket, Plus, Copy, Ban, Trash2 } from 'lucide-vue-next'
import Empty from './ui/Empty.vue'
import ErrorBox from './ui/ErrorBox.vue'
import Modal from './ui/Modal.vue'
import { api, post, type Invite } from '../api'
import { useLoad } from '../composables/load'
import { attempt, confirm, toast } from '../store'
import { date } from '../fmt'

/** Emby 管理 → 邀请码: codes for 使用邀请码注册 on the login page; uses, expiry, revoke, who used each. */
const invites = useLoad(() => api<{ invites: Invite[] }>('/v1/invites'))
const STATE: Record<Invite['state'], [string, string]> = { active: ['可用', 'good'], used: ['已用完', ''], expired: ['已过期', 'warn'], revoked: ['已撤销', 'bad'] }

const creating = ref(false)
const uses = ref(1)
const days = ref(7)
const note = ref('')
const busy = ref(false)
function openCreate() { uses.value = 1; days.value = 7; note.value = ''; creating.value = true }
async function create() {
  busy.value = true
  const r = await attempt('未能创建邀请码', () => post<{ invite: Invite }>('/v1/invites', { uses: uses.value, days: days.value, note: note.value }))
  busy.value = false
  if (r === undefined) return
  creating.value = false
  invites.reload()
  await copy(r.invite.code, '已创建邀请码并复制')
}

async function copy(code: string, done = '已复制邀请码') {
  try { await navigator.clipboard.writeText(code); toast(`${done}：${code}`) } catch { toast(`未能复制，请手动复制：${code}`, true) }
}

async function revoke(iv: Invite) {
  if (!(await confirm('撤销邀请码', `撤销 ${iv.code}？撤销后不能再用它注册，已注册的账号不受影响。`, '撤销'))) return
  const r = await attempt('未能撤销', () => post(`/v1/invites/${iv.id}/revoke`, {}))
  if (r !== undefined) { toast('已撤销邀请码'); invites.reload() }
}

async function remove(iv: Invite) {
  if (!(await confirm('删除邀请码', `删除 ${iv.code} 和它的使用记录？已注册的账号不受影响。`, '删除'))) return
  const r = await attempt('未能删除', () => api(`/v1/invites/${iv.id}`, { method: 'DELETE' }))
  if (r !== undefined) { toast('已删除邀请码'); invites.reload() }
}
</script>

<template>
  <div class="row"><button class="btn primary" @click="openCreate"><Plus :size="14" />新建邀请码</button><span class="xs muted">对方在登录页打开「使用邀请码注册」，填邀请码、用户名和密码，就会得到一个 Emby 账号。</span></div>
  <ErrorBox v-if="invites.error.value" :text="invites.error.value" @retry="invites.reload" />
  <div v-else-if="!invites.data.value" class="cards"><div v-for="i in 3" :key="i" class="skel" style="height: 130px"></div></div>
  <Empty v-else-if="!invites.data.value.invites.length" :icon="Ticket" text="还没有邀请码" hint="新建一个，发给想注册的人。" />
  <div v-else class="cards">
    <article v-for="iv in invites.data.value.invites" :key="iv.id" class="panel inv" :class="{ dim: iv.state !== 'active' }">
      <div class="row">
        <b class="mono code">{{ iv.code }}</b>
        <span class="tag" :class="STATE[iv.state][1]">{{ STATE[iv.state][0] }}</span>
        <span class="grow"></span>
        <button v-if="iv.state === 'active'" class="btn sm icon" aria-label="复制邀请码" title="复制" @click="copy(iv.code)"><Copy :size="13" /></button>
      </div>
      <div class="xs muted">
        已用 {{ iv.uses.length }}/{{ iv.maxUses }} · {{ iv.expires ? `${date(iv.expires)} 到期` : '不过期' }} · {{ iv.createdBy }} 创建于 {{ date(iv.created) }}<template v-if="iv.note"> · {{ iv.note }}</template>
      </div>
      <div v-if="iv.uses.length" class="uses">
        <div v-for="u in iv.uses" :key="u.userId + u.at" class="xs row"><span class="ellipsis">{{ u.name }}</span><span class="muted">{{ date(u.at) }} 注册</span></div>
      </div>
      <div class="row wrap">
        <button v-if="iv.state === 'active'" class="btn sm" @click="revoke(iv)"><Ban :size="13" />撤销</button>
        <button v-else class="btn sm danger" @click="remove(iv)"><Trash2 :size="13" />删除</button>
      </div>
    </article>
  </div>

  <Modal :open="creating" title="新建邀请码" narrow @close="creating = false">
    <form class="form" @submit.prevent="create">
      <label class="field"><span>可用次数</span><input v-model.number="uses" type="number" min="1" max="100" /></label>
      <label class="field"><span>有效天数（0 为不过期）</span><input v-model.number="days" type="number" min="0" max="365" /></label>
      <label class="field" style="grid-column: 1 / -1"><span>备注（可选）</span><input v-model="note" maxlength="60" placeholder="给谁的" /></label>
    </form>
    <template #foot>
      <button class="btn" @click="creating = false">取消</button>
      <button class="btn primary" :disabled="busy || !(uses >= 1 && uses <= 100) || !(days >= 0 && days <= 365)" @click="create">{{ busy ? '正在创建…' : '创建并复制' }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.inv { display: grid; gap: 10px; align-content: start; }
.inv.dim .code { color: var(--text-3); }
.code { font-size: var(--fs-lg); letter-spacing: 1px; }
.uses { display: grid; gap: 4px; padding: 8px 10px; background: var(--bg-2); border-radius: var(--radius-sm); }
.uses .row { justify-content: space-between; }
</style>
