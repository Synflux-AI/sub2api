import { isDrainingAt } from './accountDrain'
import type { AccountListItem, WindowStats } from '@/types'
import { upstreamRateState } from './upstreamRateState'

export type MobileSort = { key: string; order: 'asc' | 'desc' }
export type MobileMetrics = {
  stats: Record<string, WindowStats>
  groups: Map<number, { name: string }>
  now: number
}

const statuses = ['active', 'draining', 'paused', 'inactive', 'rateLimited', 'overloaded', 'quotaExceeded', 'tempUnschedulable', 'error']
const collator = new Intl.Collator('zh-CN', { numeric: true, sensitivity: 'base' })

export function mobileStatus(row: AccountListItem, now: number) {
  if (row.rate_limit_reset_at && Date.parse(row.rate_limit_reset_at) > now) return 'rateLimited'
  if (row.overload_until && Date.parse(row.overload_until) > now) return 'overloaded'
  if (row.status === 'error') return 'error'
  if (row.temp_unschedulable_until && Date.parse(row.temp_unschedulable_until) > now) return 'tempUnschedulable'
  if (row.status !== 'active') return row.status
  const exceeded = (used?: number | null, limit?: number | null) => limit && limit > 0 && (used ?? 0) >= limit
  if (exceeded(row.quota_used, row.quota_limit) || exceeded(row.quota_daily_used, row.quota_daily_limit) ||
      exceeded(row.quota_weekly_used, row.quota_weekly_limit)) return 'quotaExceeded'
  if (isDrainingAt(row, now)) return 'draining'
  return row.schedulable ? 'active' : 'paused'
}

export function mobileQuota(row: AccountListItem, key: string, now = Date.now()) {
  const weekly = key === 'seven_day'
  const extra = row.extra as Record<string, unknown> | undefined
  if (row.platform === 'openai' && row.type === 'oauth') {
    const prefix = weekly ? 'codex_7d' : 'codex_5h'
    const used = extra?.[`${prefix}_used_percent`]
    if (typeof used !== 'number') return null
    const absolute = Date.parse(String(extra?.[`${prefix}_reset_at`]))
    const after = Number(extra?.[`${prefix}_reset_after_seconds`])
    const relative = after > 0 ? Date.parse(String(extra?.codex_usage_updated_at)) + after * 1000 : NaN
    return (Number.isFinite(absolute) ? absolute : relative) <= now ? 0 : used
  }
  if (row.platform === 'anthropic' && (row.type === 'oauth' || row.type === 'setup-token')) {
    const sample = extra?.[weekly ? 'passive_usage_7d_utilization' : 'session_window_utilization']
    return typeof sample === 'number' ? sample * 100 : null
  }
  const embedded = row.ollama_cloud_usage?.snapshot?.data
  const go = row.opencode_go_usage?.snapshot?.data
  if (!weekly) return embedded?.five_hour?.used_percent ?? (go?.rolling?.status ? go.rolling.percent : undefined)
  if (row.quota_weekly_limit && row.quota_weekly_limit > 0) return (row.quota_weekly_used ?? 0) * 100 / row.quota_weekly_limit
  return embedded?.seven_day?.used_percent ?? (go?.weekly?.status ? go.weekly.percent : undefined)
}

export function mobileValue(row: AccountListItem, key: string, metrics: MobileMetrics) {
  switch (key) {
    case 'name': case 'notes': return row[key]?.trim() || null
    case 'id': case 'priority': case 'expires_at': return row[key]
    case 'status': return statuses.indexOf(mobileStatus(row, metrics.now))
    case 'schedulable': return Number(row.schedulable)
    case 'capacity': return row.concurrency_unknown ? null : row.current_concurrency ?? 0
    case 'health': return row.health_score
    case 'platform_type': return `${row.platform} / ${row.type}`
    case 'proxy': return row.proxy?.name?.trim() || null
    case 'rate_multiplier': return row.rate_multiplier ?? 1
    case 'upstream_billing_rate': return row.type === 'apikey' ? upstreamRateState(row.extra?.upstream_billing_probe, metrics.now).rate : null
    case 'last_used_at': case 'created_at': return Date.parse(row[key] ?? '')
    case 'groups': return row.group_ids?.map(id => metrics.groups.get(id)?.name ?? `#${id}`).join('、') || null
    case 'scheduler_score': return row.scheduler_scores?.find(score => score.group_id != null)?.base_score ?? row.scheduler_score?.base_score
    case 'today_stats': return metrics.stats[row.id]?.cost
    case 'five_hour': case 'seven_day': return mobileQuota(row, key, metrics.now)
    default: return null
  }
}

export function sortMobileAccounts(rows: AccountListItem[], sort: MobileSort, metrics: MobileMetrics) {
  const direction = sort.order === 'asc' ? 1 : -1
  return rows.map(row => {
    const value = mobileValue(row, sort.key, metrics)
    return { row, value: typeof value === 'number' && !Number.isFinite(value) ? null : value }
  }).sort(({ value: left }, { value: right }) => {
    if (left == null || right == null) return Number(left == null) - Number(right == null)
    return direction * (typeof left === 'number' && typeof right === 'number'
      ? left - right : collator.compare(String(left), String(right)))
  }).map(item => item.row)
}
