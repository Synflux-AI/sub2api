import { describe, expect, it } from 'vitest'
import type { AccountListItem } from '@/types'
import { mobileQuota, mobileStatus, sortMobileAccounts, type MobileMetrics } from '../mobileAccountSort'

const metrics: MobileMetrics = {
  now: Date.parse('2026-01-01T00:00:00Z'),
  groups: new Map([[1, { name: '组 10' }], [2, { name: '组 2' }]]),
  stats: { 1: { cost: 10, tokens: 1, requests: 1 }, 2: { cost: 2, tokens: 10, requests: 10 } },
}
const rows = [10, 2].map((value, index) => ({
  id: index + 1, name: `账号 ${value}`, notes: `备注 ${value}`, status: index ? 'active' : 'error',
  schedulable: !index, platform: index ? 'anthropic' : 'openai', type: 'oauth', group_ids: [index + 1], health_score: value,
  extra: index ? { session_window_utilization: 0.02, passive_usage_7d_utilization: 0.802 } : { codex_5h_used_percent: value, codex_7d_used_percent: 80.4 },
  current_concurrency: value, priority: value, rate_multiplier: value, proxy: { name: `节点${value}` },
  scheduler_score: { base_score: value }, expires_at: value,
  created_at: `2026-01-${index ? '02' : '10'}T00:00:00Z`, last_used_at: index ? '2026-01-01T00:00:00Z' : '2025-12-31T23:00:00-02:00'
} as AccountListItem))

describe('移动账号列排序', () => {
  it.each(['name', 'notes', 'status', 'schedulable', 'platform_type', 'groups', 'capacity', 'priority', 'rate_multiplier',
    'health', 'scheduler_score', 'proxy', 'last_used_at', 'created_at', 'expires_at', 'five_hour', 'seven_day', 'today_stats'])('%s 按原值排序', key => {
    expect(sortMobileAccounts(rows, { key, order: 'asc' }, metrics)).toEqual([rows[1], rows[0]])
    expect(sortMobileAccounts(rows, { key, order: 'desc' }, metrics)).toEqual(rows)
  })

  it('相同值稳定，缺失和无效日期双向置后', () => {
    const same = { ...rows[0], id: 3 }
    const missing = { ...rows[1], id: 4, last_used_at: null }
    const invalid = { ...rows[1], id: 5, last_used_at: 'invalid' }
    for (const order of ['asc', 'desc'] as const) {
      expect(sortMobileAccounts([missing, same, invalid, rows[0]], { key: 'last_used_at', order }, metrics))
        .toEqual([same, rows[0], missing, invalid])
    }
  })

  it('区分未知用量、零用量与 API Key 周额度', () => {
    expect(mobileQuota({ ...rows[0], extra: {} }, 'seven_day')).toBeNull()
    const key = { ...rows[1], type: 'apikey' as const, quota_weekly_limit: 20 }
    expect(mobileQuota({ ...key, quota_weekly_used: 0 }, 'seven_day')).toBe(0)
    expect(mobileQuota({ ...key, quota_weekly_used: 15 }, 'seven_day')).toBe(75)
    expect(mobileQuota({ ...rows[0], extra: { codex_7d_used_percent: 60, codex_7d_reset_at: '2025-12-31T23:59:00Z' } }, 'seven_day', metrics.now)).toBe(0)
    expect(mobileQuota({ ...rows[1], platform: 'anthropic', extra: { passive_usage_7d_utilization: 0.25 } }, 'seven_day')).toBe(25)
    expect(mobileStatus({ ...rows[1], draining: true }, metrics.now)).toBe('draining')
  })

  it('限流覆盖普通状态，恢复后按调度状态显示', () => {
    const limited = { ...rows[1], rate_limit_reset_at: '2026-01-01T01:00:00Z' }
    expect(mobileStatus(limited, metrics.now)).toBe('rateLimited')
    expect(mobileStatus(limited, metrics.now + 3600001)).toBe('paused')
  })

  it('上游倍率使用有效探测结果，过期结果始终置后', () => {
    const account = (id: number, rate: number, freshUntil: string) => ({
      ...rows[1], id, type: 'apikey', extra: { upstream_billing_probe: {
        status: 'ok', received_at: '2025-12-31T22:00:00Z', fresh_until: freshUntil,
        data: { billing_scope: 'token', resolved_rate_multiplier: rate, peak_rate_enabled: false }
      } }
    } as AccountListItem)
    const fresh = '2026-01-01T01:00:00Z'
    const accounts = [account(1, 99, '2025-12-31T23:00:00Z'), account(2, 2, fresh), account(3, 10, fresh)]
    const key = 'upstream_billing_rate'
    expect(sortMobileAccounts(accounts, { key, order: 'desc' }, metrics).map(row => row.id)).toEqual([3, 2, 1])
    expect(sortMobileAccounts(accounts, { key, order: 'asc' }, metrics).map(row => row.id)).toEqual([2, 3, 1])
  })
})
