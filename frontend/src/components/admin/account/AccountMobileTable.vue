<template>
  <div ref="viewport" class="account-scroll overflow-auto rounded-lg border border-gray-200 bg-white text-xs text-gray-700 tabular-nums">
    <div role="table" class="grid w-max min-w-full" :style="{ gridTemplateColumns: tracks }">
      <div role="row" class="fields sticky top-0 z-20 bg-gray-50 text-gray-600">
        <div v-for="col in fields" :key="col.key" role="columnheader" :data-column="col.key"
          :class="['field', { pinned: pinned && col.key === 'name' }]"
          :aria-sort="!col.sortable ? undefined : sort?.key !== col.key ? 'none' : sort.order === 'asc' ? 'ascending' : 'descending'">
          <label v-if="col.key === 'select'" class="check"><slot name="select-all" /></label>
          <span v-else-if="!col.sortable" class="px-2">{{ col.label }}</span>
          <template v-else>
            <button type="button" class="sort flex h-full flex-auto items-center justify-center px-2 font-medium"
              :class="{ 'bg-primary-50 text-primary-800': sort?.key === col.key }" @click="emit('sort', col.key)">
              <span class="relative" :class="{ '-translate-x-[7px]': sort?.key === col.key }">
                {{ col.label }}
                <Icon v-if="sort?.key === col.key" :name="sort.order === 'asc' ? 'arrowUp' : 'arrowDown'"
                  size="xs" class="absolute -right-3.5 top-1/2 -translate-y-1/2" aria-hidden="true" />
              </span>
            </button>
            <button v-if="col.key === 'name'" type="button" class="grid h-full w-10 place-items-center"
              :aria-label="t(pinned ? 'admin.accounts.mobile.unpin' : 'admin.accounts.mobile.pin')"
              :aria-pressed="pinned" :class="{ 'bg-primary-100 text-primary-800': pinned }" @click="togglePin">
              <svg viewBox="0 0 24 24" class="h-4 w-4" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round" :fill="pinned ? 'currentColor' : 'none'">
                <path d="M8 3h8v2l-1 1v5l3 3v1H6v-1l3-3V6L8 5zM12 15v7" />
              </svg>
            </button>
          </template>
        </div>
      </div>
      <template v-for="row in rows" :key="row.id">
        <div role="row" :data-account="row.id" class="fields" :class="selected(row.id) || opened === row.id ? 'bg-primary-50' : 'bg-white'">
          <div v-for="col in fields" :key="col.key" role="cell" :data-column="col.key"
            :class="['field', { pinned: pinned && col.key === 'name' }]">
            <label v-if="col.key === 'select'" class="check">
              <input type="checkbox" class="h-4 w-4 rounded border-gray-300 text-primary-600" :aria-label="row.name" :checked="selected(row.id)" @change="emit('select', row.id)" />
            </label>
            <button v-else-if="col.key === 'name'" class="flex h-full w-full items-center gap-1 text-left text-[13px] font-medium text-gray-900"
              :aria-expanded="opened === row.id" @click="toggleDetails(row.id)">
              <span class="min-w-0 flex-1 truncate">{{ row.name }}</span>
              <Icon :name="opened === row.id ? 'chevronUp' : 'chevronDown'" size="xs" class="mr-1 shrink-0 text-gray-400" />
            </button>
            <button v-else-if="col.key === 'status'" class="h-full w-full" @click="toggleDetails(row.id)">
              <span class="inline-block max-w-full truncate rounded px-1.5 py-1 align-middle font-medium" :class="statusStyle(row)">
                {{ t(`admin.accounts.status.${mobileStatus(row, metrics.now)}`) }}
              </span>
            </button>
            <Cell v-else-if="col.key === 'schedulable' || col.key === 'upstream_billing_rate'" :row="row" :field="col.key" />
            <button v-else-if="col.key === 'actions'" class="h-full w-full text-primary-700" @click="toggleDetails(row.id)">{{ t('common.more') }}</button>
            <template v-else-if="col.key === 'reset_count'">
              <ClaudeResetCreditsCell v-if="row.platform === 'anthropic' && row.type === 'oauth'" :account="row" count-only />
              <span v-else-if="row.platform === 'openai' && row.type === 'oauth'">
                {{ readCachedResetCredits(row, metrics.now)?.rate_limit_reset_credits?.available_count ?? '—' }}
              </span>
              <span v-else>—</span>
            </template>
            <button v-else-if="isQuota(col.key)" class="h-full w-full font-medium" :class="quotaStyle(row, col.key)" @click="toggleDetails(row.id)">
              {{ display(row, col.key) }}
            </button>
            <button v-else class="h-full w-full truncate px-1" @click="toggleDetails(row.id)">{{ display(row, col.key) }}</button>
          </div>
        </div>
        <div v-if="opened === row.id" role="row" class="sticky left-0 col-span-full w-[100cqw] bg-gray-50">
          <div role="cell" class="details space-y-3 p-3 [overflow-wrap:anywhere]">
            <div class="actions"><Cell :row="row" field="actions" /></div>
            <p v-if="row.error_message" class="text-red-700">{{ row.error_message }}</p>
            <div v-for="col in detailFields" :key="col.key" class="relative flex flex-wrap items-start justify-between gap-2">
              <span class="text-gray-500">{{ col.label }}</span>
              <div class="min-w-0 max-w-full" :class="{ 'detail-status': col.key === 'status' }"><Cell :row="row" :field="col.key" /></div>
            </div>
          </div>
        </div>
      </template>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, ref, watch, type Slots } from 'vue'
import { useI18n } from 'vue-i18n'
import type { AccountListItem } from '@/types'
import type { Column } from '@/components/common/types'
import Icon from '@/components/icons/Icon.vue'
import ClaudeResetCreditsCell from '@/components/account/ClaudeResetCreditsCell.vue'
import { readCachedResetCredits } from '@/utils/resetCredits'
import { formatDateTime, formatRelativeTime } from '@/utils/format'
import { mobileStatus, mobileValue, type MobileMetrics, type MobileSort } from '@/utils/mobileAccountSort'

const props = defineProps<{
  rows: AccountListItem[]
  columns: Column[]
  cells: Slots
  selected: (id: number) => boolean
  sort: MobileSort | null
  serverSort?: boolean
  metrics: MobileMetrics
  page: number
}>()
const emit = defineEmits<{ select: [id: number]; sort: [key: string] }>()
const { t } = useI18n()
const viewport = ref<HTMLElement>()
const opened = ref<number | null>(null)
const pinned = ref(false)
const togglePin = () => {
  pinned.value = !pinned.value
  if (!pinned.value && viewport.value) viewport.value.scrollLeft = 0
}
const toggleDetails = async (id: number) => {
  opened.value = opened.value === id ? null : id
  await nextTick()
  const container = viewport.value
  const row = container?.querySelector<HTMLElement>(`[data-account="${id}"]`)
  if (opened.value && row && container) {
    const offset = row.getBoundingClientRect().top - container.getBoundingClientRect().top
    if (offset < 40 || offset > container.clientHeight - 200) container.scrollTop += offset - 41
  }
}
watch([() => props.page, () => props.sort], () => {
  opened.value = null
  if (viewport.value) viewport.value.scrollTop = 0
})

const widths: Record<string, number> = {
  select: 36, name: 118, status: 88, five_hour: 56, seven_day: 56, capacity: 76, schedulable: 136,
  reset_count: 80, actions: 60, id: 78, priority: 80, created_at: 162, expires_at: 162, upstream_billing_rate: 164
}
const leading = ['select', 'name', 'status', 'usage', 'capacity', 'schedulable', 'actions']
const fields = computed(() => {
  const columns = [...leading.flatMap(key => props.columns.filter(col => col.key === key)),
    ...props.columns.filter(col => !leading.includes(col.key))]
  return columns.flatMap(col => col.key === 'usage'
    ? [
        { key: 'five_hour', label: '5h', sortable: false },
        { key: 'seven_day', label: '7d', sortable: false },
        { key: 'reset_count', label: t('admin.accounts.mobile.resetCount'), sortable: false }
      ]
    : [col]).map(({ key, label, sortable }) => ({
      key, label: key === 'capacity' ? t('admin.accounts.concurrency') : key === 'today_stats' ? t('admin.accounts.mobile.cost') : label,
      sortable: props.serverSort ? sortable : !['select', 'actions', 'reset_count'].includes(key)
    }))
})
const tracks = computed(() => fields.value.map(({ key }) => `minmax(${widths[key] ?? 136}px, max-content)`).join(' '))
const detailFields = computed(() => props.columns.filter(col => !['select', 'actions', 'schedulable'].includes(col.key)))
const Cell = ({ field, row }: { field: string; row: AccountListItem }) => props.cells[`cell-${field}`]?.({
  row, value: row[field as keyof AccountListItem], expanded: true, mobile: !props.serverSort
})
const isQuota = (key: string) => key === 'five_hour' || key === 'seven_day'
const statusStyle = (row: AccountListItem) => {
  const status = mobileStatus(row, props.metrics.now)
  if (status === 'active') return 'bg-emerald-50 text-emerald-800'
  if (status === 'paused' || status === 'inactive') return 'bg-gray-100 text-gray-600'
  return status === 'error' || status === 'overloaded' ? 'bg-red-50 text-red-700' : 'bg-amber-50 text-amber-800'
}
const quotaStyle = (row: AccountListItem, key: string) => {
  const percent = Number(mobileValue(row, key, props.metrics))
  if (percent >= 90) return 'text-red-700'
  if (percent >= 75) return 'text-amber-700'
  return 'text-gray-700'
}
const display = (row: AccountListItem, key: string) => {
  const value = mobileValue(row, key, props.metrics)
  if (isQuota(key)) {
    return typeof value === 'number' && Number.isFinite(value) ? `${Math.round(value)}%` : '—'
  }
  if (value == null || (typeof value === 'number' && !Number.isFinite(value))) return '—'
  if (key === 'capacity') return `${value}/${row.concurrency}`
  if (key === 'today_stats') return `$${Number(value).toFixed(2)}`
  if (key === 'last_used_at') return formatRelativeTime(row.last_used_at)
  if (key === 'created_at') return formatDateTime(row.created_at)
  if (key === 'expires_at') return formatDateTime(new Date(Number(value) * 1000))
  if (key === 'rate_multiplier') return `${value}×`
  return value
}
</script>

<style scoped>
.account-scroll {
  container-type: inline-size;
  max-height: max(16rem, calc(100dvh - 15rem));
}
.fields {
  display: grid;
  grid-column: 1 / -1;
  grid-template-columns: subgrid;
}
.fields [role="cell"] { contain: inline-size; }
.field {
  @apply flex h-10 shrink-0 items-center justify-center whitespace-nowrap border-b border-gray-100 bg-inherit;
}
.pinned {
  @apply sticky left-0 z-10 shadow-[2px_0_4px_rgba(0,0,0,0.08)];
}
[role="cell"].pinned { padding-left: 6px; }
.check {
  @apply grid h-full w-full place-items-center;
}
[data-column="schedulable"] :deep(button.rounded) { min-height: 36px; }
[data-column="schedulable"] :deep(button.rounded-full::after) {
  content: '';
  position: absolute;
  inset: -10px -6px;
}
.details :deep(.flex) { flex-wrap: wrap; }
.detail-status :deep(.relative) { position: static; }
.detail-status :deep(.absolute:not(.border-transparent)) {
  @apply left-auto right-0 top-auto bottom-full max-w-full transform-none whitespace-normal;
}
.details :deep(button) { min-height: 36px; }
.actions :deep(button) { flex: 1; min-height: 44px; }
</style>
