<script setup lang="ts">
import { computed, ref } from 'vue'
import { PopoverRoot, PopoverTrigger, PopoverPortal, PopoverContent } from 'reka-ui'
import { SlidersHorizontal, Heart } from 'lucide-vue-next'
import Segmented from '../ui/Segmented.vue'
import FilterChip from '../ui/FilterChip.vue'
import Loading from '../ui/Loading.vue'
import { RATINGS, ratingLabel, type FilterOptions, type LibFilter } from './filters'

/**
 * 筛选: a non-modal popover (no scroll lock, so opening it never shifts the page) with the library's genres,
 * decades and years, tags, rating, watched state and favourites. Every pick applies at once.
 */
const props = defineProps<{ filter: LibFilter; options: FilterOptions | null; error?: string; count: number }>()
const emit = defineEmits<{ change: [LibFilter]; retry: [] }>()
const open = ref(false)
const find = ref({ genre: '', tag: '' })
const BIG = 40 // a section this long gets a field to narrow it

const decades = computed(() => [...new Set((props.options?.years || []).map(y => `${Math.floor(y / 10) * 10}s`))])
const shown = (k: 'genre' | 'tag', all: string[]) => {
  const t = find.value[k].trim().toLowerCase()
  return t ? all.filter(v => v.toLowerCase().includes(t)) : all
}
function toggle(k: 'genre' | 'year' | 'tag', v: string) {
  const cur = props.filter[k]
  emit('change', { ...props.filter, [k]: cur.includes(v) ? cur.filter(x => x !== v) : [...cur, v] })
}
const set = (p: Partial<LibFilter>) => emit('change', { ...props.filter, ...p })
const rating = computed({ get: () => props.filter.rating || 'any', set: v => set({ rating: v === 'any' ? '' : v }) })
const played = computed({ get: () => props.filter.played || 'any', set: v => set({ played: v === 'any' ? '' : v }) })
const fav = computed({ get: () => props.filter.favorites, set: v => set({ favorites: v }) })
const ratingOpts = [{ value: 'any', label: '不限' }, ...RATINGS.map(r => ({ value: r, label: ratingLabel(r) }))]
const playedOpts = [{ value: 'any', label: '不限' }, { value: '0', label: '未看' }, { value: '1', label: '已看' }]
</script>

<template>
  <PopoverRoot v-model:open="open">
    <PopoverTrigger class="btn fp-t" :class="{ on: count > 0 }">
      <SlidersHorizontal :size="15" />筛选<span v-if="count" class="fp-n tnum">{{ count }}</span>
    </PopoverTrigger>
    <PopoverPortal>
      <PopoverContent class="pop fp" side="bottom" align="end" :side-offset="6" :collision-padding="8">
        <div class="fp-body">
          <div v-if="error" class="fp-err">
            <span class="muted small">未能读取筛选项：{{ error }}</span>
            <button class="btn sm" @click="emit('retry')">重试</button>
          </div>
          <Loading v-else-if="!options" text="正在读取筛选项" />
          <template v-else>
            <section v-if="options.genres.length">
              <h4>类型</h4>
              <input v-if="options.genres.length > BIG" v-model="find.genre" class="fp-find" placeholder="查找类型" spellcheck="false" />
              <div class="fp-chips" :class="{ long: options.genres.length > BIG }">
                <button v-for="g in shown('genre', options.genres)" :key="g" class="fchip" :data-state="filter.genre.includes(g) ? 'on' : 'off'" @click="toggle('genre', g)">{{ g }}</button>
              </div>
            </section>
            <section v-if="options.years.length">
              <h4>年份</h4>
              <div class="fp-chips">
                <button v-for="d in decades" :key="d" class="fchip" :data-state="filter.year.includes(d) ? 'on' : 'off'" @click="toggle('year', d)">{{ d.slice(0, 4) }} 年代</button>
              </div>
              <div class="fp-chips years">
                <button v-for="y in options.years" :key="y" class="fchip tnum" :data-state="filter.year.includes(String(y)) ? 'on' : 'off'" @click="toggle('year', String(y))">{{ y }}</button>
              </div>
            </section>
            <section v-if="options.tags.length">
              <h4>标签</h4>
              <input v-if="options.tags.length > BIG" v-model="find.tag" class="fp-find" placeholder="查找标签" spellcheck="false" />
              <div class="fp-chips" :class="{ long: options.tags.length > BIG }">
                <button v-for="t in shown('tag', options.tags)" :key="t" class="fchip" :data-state="filter.tag.includes(t) ? 'on' : 'off'" @click="toggle('tag', t)">{{ t }}</button>
              </div>
            </section>
            <section>
              <h4>评分</h4>
              <Segmented v-model="rating" :options="ratingOpts" size="sm" aria-label="评分" />
            </section>
            <section class="fp-row">
              <div>
                <h4>观看</h4>
                <Segmented v-model="played" :options="playedOpts" size="sm" aria-label="观看" />
              </div>
              <div>
                <h4>收藏</h4>
                <FilterChip v-model="fav" label="只看收藏" :icon="Heart" />
              </div>
            </section>
          </template>
        </div>
      </PopoverContent>
    </PopoverPortal>
  </PopoverRoot>
</template>

<style scoped>
.fp-t { position: relative; }
/* on the corner, so a count never changes the button's width */
.fp-n { position: absolute; top: -7px; right: -7px; min-width: 18px; height: 18px; padding: 0 5px; border-radius: var(--radius-pill); background: var(--accent); color: var(--on-accent); font-size: 11px; font-weight: 700; line-height: 18px; text-align: center; pointer-events: none; }
.fp-t.on { color: var(--text-1); }
</style>

<style>
/* portalled: not scoped */
.pop.fp { width: min(520px, calc(100vw - 16px)); max-width: none; padding: 0; overflow: hidden; display: flex; flex-direction: column;
  max-height: min(72vh, var(--reka-popover-content-available-height, 72vh)); }
.fp-body { overflow: auto; overscroll-behavior: contain; padding: 12px 14px 14px; display: flex; flex-direction: column; gap: 14px; }
.fp-body section h4 { font-size: var(--fs-xs); font-weight: 600; color: var(--text-3); margin: 0 0 7px; }
.fp-chips { display: flex; flex-wrap: wrap; gap: 6px; }
.fp-chips.years { margin-top: 6px; }
.fp-chips.long { max-height: 168px; overflow: auto; }
.fp-chips .fchip { height: 26px; padding: 0 9px; }
.fp-row { display: flex; gap: 22px; flex-wrap: wrap; }
.fp-find { all: unset; box-sizing: border-box; width: 100%; height: 28px; padding: 0 10px; margin-bottom: 7px; background: var(--bg-1); border: 1px solid var(--line-2); border-radius: var(--radius-sm); font-size: var(--fs-sm); color: var(--text-1); }
.fp-find:focus-visible { border-color: var(--accent); }
.fp-err { display: flex; align-items: center; gap: 10px; justify-content: space-between; }
</style>
