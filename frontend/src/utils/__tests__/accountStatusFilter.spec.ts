import { describe, expect, it } from 'vitest'
import { matchesAccountStatusFilter } from '../accountStatusFilter'

const NOW = new Date('2026-06-01T12:00:00Z').getTime()
const FUTURE = '2026-06-01T13:00:00Z'
const PAST = '2026-06-01T11:00:00Z'

describe('matchesAccountStatusFilter', () => {
  it('returns true for all accounts when filter is empty', () => {
    expect(matchesAccountStatusFilter({ status: 'active', schedulable: true }, '', NOW)).toBe(true)
    expect(matchesAccountStatusFilter({ status: 'inactive', schedulable: false }, '', NOW)).toBe(true)
    expect(matchesAccountStatusFilter({ status: 'error', schedulable: false }, '', NOW)).toBe(true)
    expect(matchesAccountStatusFilter({}, '', NOW)).toBe(true)
  })

  it('matches active only when status=active, schedulable=true, and neither rate-limited nor temp-unschedulable', () => {
    expect(
      matchesAccountStatusFilter(
        { status: 'active', schedulable: true, rate_limit_reset_at: null, temp_unschedulable_until: null },
        'active',
        NOW
      )
    ).toBe(true)

    // Expired rate limit / temp unschedulable still count as active
    expect(
      matchesAccountStatusFilter(
        { status: 'active', schedulable: true, rate_limit_reset_at: PAST, temp_unschedulable_until: PAST },
        'active',
        NOW
      )
    ).toBe(true)

    expect(
      matchesAccountStatusFilter(
        { status: 'active', schedulable: false, rate_limit_reset_at: null, temp_unschedulable_until: null },
        'active',
        NOW
      )
    ).toBe(false)
    expect(
      matchesAccountStatusFilter(
        { status: 'active', schedulable: true, rate_limit_reset_at: FUTURE, temp_unschedulable_until: null },
        'active',
        NOW
      )
    ).toBe(false)
    expect(
      matchesAccountStatusFilter(
        { status: 'active', schedulable: true, rate_limit_reset_at: null, temp_unschedulable_until: FUTURE },
        'active',
        NOW
      )
    ).toBe(false)
  })

  it('matches rate_limited only for active accounts with future rate_limit_reset_at and not temp_unschedulable', () => {
    expect(
      matchesAccountStatusFilter(
        { status: 'active', schedulable: true, rate_limit_reset_at: FUTURE, temp_unschedulable_until: null },
        'rate_limited',
        NOW
      )
    ).toBe(true)

    // Temp unschedulable takes precedence over rate_limited (mirrors backend account_repo.go)
    expect(
      matchesAccountStatusFilter(
        { status: 'active', schedulable: true, rate_limit_reset_at: FUTURE, temp_unschedulable_until: FUTURE },
        'rate_limited',
        NOW
      )
    ).toBe(false)

    // Error accounts are excluded from rate_limited
    expect(
      matchesAccountStatusFilter(
        { status: 'error', schedulable: true, rate_limit_reset_at: FUTURE, temp_unschedulable_until: null },
        'rate_limited',
        NOW
      )
    ).toBe(false)
  })

  it('matches temp_unschedulable for active accounts with future temp_unschedulable_until', () => {
    expect(
      matchesAccountStatusFilter(
        { status: 'active', schedulable: true, temp_unschedulable_until: FUTURE },
        'temp_unschedulable',
        NOW
      )
    ).toBe(true)
    expect(
      matchesAccountStatusFilter(
        { status: 'active', schedulable: true, temp_unschedulable_until: PAST },
        'temp_unschedulable',
        NOW
      )
    ).toBe(false)
    expect(
      matchesAccountStatusFilter(
        { status: 'error', schedulable: true, temp_unschedulable_until: FUTURE },
        'temp_unschedulable',
        NOW
      )
    ).toBe(false)
  })

  it('matches unschedulable only for active manually-paused accounts without active rate limit or temp unschedulable', () => {
    expect(
      matchesAccountStatusFilter(
        { status: 'active', schedulable: false, rate_limit_reset_at: null, temp_unschedulable_until: null },
        'unschedulable',
        NOW
      )
    ).toBe(true)
    expect(
      matchesAccountStatusFilter(
        { status: 'active', schedulable: false, rate_limit_reset_at: FUTURE, temp_unschedulable_until: null },
        'unschedulable',
        NOW
      )
    ).toBe(false)
    expect(
      matchesAccountStatusFilter(
        { status: 'active', schedulable: false, rate_limit_reset_at: null, temp_unschedulable_until: FUTURE },
        'unschedulable',
        NOW
      )
    ).toBe(false)
  })

  it('matches inactive and error by account.status directly', () => {
    expect(matchesAccountStatusFilter({ status: 'inactive' }, 'inactive', NOW)).toBe(true)
    expect(matchesAccountStatusFilter({ status: 'active' }, 'inactive', NOW)).toBe(false)
    expect(matchesAccountStatusFilter({ status: 'error' }, 'error', NOW)).toBe(true)
    expect(matchesAccountStatusFilter({ status: 'active' }, 'error', NOW)).toBe(false)
  })
})
