<script setup lang="ts">
import { computed, ref } from 'vue'
import { PopoverRoot, PopoverTrigger, PopoverPortal, PopoverContent } from 'reka-ui'
import { ArrowDownWideNarrow, ArrowUpNarrowWide, ChevronDown, Check } from 'lucide-vue-next'
import { SORTS } from './filters'

/** Sort field (a non-modal popover: no scroll lock, so the page never shifts) and a direction toggle. */
const props = defineProps<{ sort: string; asc: boolean }>()
const emit = defineEmits<{ sort: [string]; asc: [boolean] }>()
const open = ref(false)
const label = computed(() => SORTS.find(s => s.value === props.sort)?.label || '添加时间')
function pick(v: string) { open.value = false; if (v !== props.sort) emit('sort', v) }
</script>

<template>
  <div class="sortc">
    <PopoverRoot v-model:open="open">
      <PopoverTrigger class="sortc-t" aria-label="排序">
        <span class="val">{{ label }}</span>
        <ChevronDown :size="14" class="chev" />
      </PopoverTrigger>
      <PopoverPortal>
        <PopoverContent class="pop sortc-pop" side="bottom" align="end" :side-offset="6" :collision-padding="8">
          <button v-for="s in SORTS" :key="s.value" class="pop-i" :class="{ on: s.value === sort }" @click="pick(s.value)">
            <span class="grow">{{ s.label }}</span><Check v-if="s.value === sort" :size="14" class="ck" />
          </button>
        </PopoverContent>
      </PopoverPortal>
    </PopoverRoot>
    <button class="btn icon" :title="asc ? '升序' : '降序'" :aria-label="asc ? '升序，点按改为降序' : '降序，点按改为升序'" @click="emit('asc', !asc)">
      <ArrowUpNarrowWide v-if="asc" :size="16" /><ArrowDownWideNarrow v-else :size="16" />
    </button>
  </div>
</template>

<style scoped>
.sortc { display: inline-flex; gap: 6px; }
.sortc-t {
  all: unset; box-sizing: border-box; display: inline-flex; align-items: center; gap: 8px; height: 32px; padding: 0 10px; min-width: 104px;
  background: var(--bg-2); border: 1px solid var(--line-2); border-radius: var(--radius-md); color: var(--text-1); font-size: var(--fs-md); cursor: pointer;
  transition: border-color .12s;
}
@media (hover: hover) { .sortc-t:hover { border-color: var(--text-3); } }
.sortc-t[data-state="open"], .sortc-t:focus-visible { border-color: var(--accent); box-shadow: 0 0 0 3px var(--accent-bg); }
.sortc-t .val { flex: 1; font-weight: 500; white-space: nowrap; }
.sortc-t .chev { color: var(--text-3); flex: none; transition: transform .15s; }
.sortc-t[data-state="open"] .chev { transform: rotate(180deg); }
@media (max-width: 600px) { .sortc-t { min-width: 0; } }
.grow { flex: 1; }
.sortc-pop { min-width: 160px; }
.pop-i.on { color: var(--accent-ink); }
.pop-i .ck { color: var(--accent-ink); }
</style>
