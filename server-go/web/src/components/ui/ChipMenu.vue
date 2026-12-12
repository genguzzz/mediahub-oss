<script setup lang="ts">
import { computed } from 'vue'
import { PopoverRoot, PopoverTrigger, PopoverPortal, PopoverContent } from 'reka-ui'
import { ChevronDown, Check } from 'lucide-vue-next'

/** One filter dimension as a chip that opens a multi-select list (value + count). Empty selection = all. */
const props = defineProps<{ label: string; options: { value: string; label?: string; count?: number }[] }>()
const model = defineModel<string[]>({ required: true })
const on = computed(() => model.value.length > 0)
const shown = computed(() => (model.value.length === 1 ? (props.options.find(o => o.value === model.value[0])?.label || model.value[0] || '未知') : model.value.length ? `${model.value.length} 项` : ''))
function toggle(v: string) {
  model.value = model.value.includes(v) ? model.value.filter(x => x !== v) : [...model.value, v]
}
</script>

<template>
  <PopoverRoot>
    <PopoverTrigger class="fchip" :data-state="on ? 'on' : 'off'" :disabled="!options.length">
      <span>{{ label }}</span><span v-if="on" class="val">{{ shown }}</span>
      <ChevronDown :size="13" class="fc-ic" />
    </PopoverTrigger>
    <PopoverPortal>
      <PopoverContent class="pop cm" side="bottom" align="start" :side-offset="6" :collision-padding="8">
        <div class="cm-list">
          <button v-for="o in options" :key="o.value" class="pop-i" @click="toggle(o.value)">
            <span class="box" :class="{ on: model.includes(o.value) }"><Check v-if="model.includes(o.value)" :size="11" :stroke-width="3" /></span>
            <span class="grow ellipsis">{{ o.label || o.value || '未知' }}</span>
            <span v-if="o.count != null" class="muted tnum xs">{{ o.count }}</span>
          </button>
        </div>
        <template v-if="on">
          <div class="pop-sep"></div>
          <button class="pop-i muted" @click="model = []">清除这一项</button>
        </template>
      </PopoverContent>
    </PopoverPortal>
  </PopoverRoot>
</template>

<style scoped>
.val { color: var(--accent-ink); font-weight: 600; max-width: 120px; overflow: hidden; text-overflow: ellipsis; }
.cm { width: 240px; }
.cm-list { max-height: 300px; overflow: auto; }
.box { width: 16px; height: 16px; border-radius: var(--radius-xs); border: 1px solid var(--line-2); display: inline-flex; align-items: center; justify-content: center; flex: none; }
.box.on { background: var(--accent); border-color: var(--accent); color: var(--on-accent); }
</style>
