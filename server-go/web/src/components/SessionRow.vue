<script setup lang="ts">
import { computed } from 'vue'
import { Pause, Play } from 'lucide-vue-next'
import Img from './ui/Img.vue'
import Meter from './ui/Meter.vue'
import { embyImg, type Session } from '../api'
import { ticks } from '../fmt'

/** One Emby playback session: poster, what, who and where, direct or transcoding (with reasons), progress. */
const props = defineProps<{ s: Session }>()
const it = computed(() => props.s.item || ({} as Session['item']))
const what = computed(() => (it.value.type === 'Episode' ? `${it.value.series} S${it.value.season ?? '?'}E${it.value.episode ?? '?'} ${it.value.name}` : it.value.name))
const tr = computed(() => props.s.transcode)
const method = computed(() => {
  if (tr.value) return `转码 ${tr.value.video || '?'}/${tr.value.audio || '?'}${tr.value.videoDirect ? '（视频直通）' : ''}`
  return !props.s.method || props.s.method === 'DirectPlay' || props.s.method === 'DirectStream' ? '直接播放' : props.s.method
})
</script>

<template>
  <div class="li ss">
    <Img class="pst" :src="embyImg(it.image, 120)" ratio="2 / 3" />
    <div class="grow">
      <div class="ellipsis t">{{ what }}</div>
      <div class="xs muted ellipsis">{{ [s.user, s.client, s.device].filter(Boolean).join(' · ') }}</div>
      <div class="row xs" style="margin-top: 4px">
        <span class="tag" :class="s.paused ? '' : 'good'"><component :is="s.paused ? Pause : Play" :size="10" />{{ s.paused ? '已暂停' : '播放中' }}</span>
        <span class="tag" :class="tr ? 'warn' : ''" :title="tr?.reasons?.join('、')">{{ method }}</span>
        <span v-if="it.runtime" class="muted tnum">{{ ticks(s.position) }} / {{ ticks(it.runtime) }}</span>
      </div>
      <div v-if="tr?.reasons?.length" class="xs muted ellipsis">原因：{{ tr.reasons.join('、') }}</div>
      <Meter v-if="it.runtime" :value="s.position || 0" :max="it.runtime" :height="4" tone="ok" style="margin-top: 6px" />
    </div>
  </div>
</template>

<style scoped>
.pst { width: 44px; flex: none; border-radius: var(--radius-sm); }
.t { font-weight: 500; }
.ss { align-items: flex-start; }
</style>
