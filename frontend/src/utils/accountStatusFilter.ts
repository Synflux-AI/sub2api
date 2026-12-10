import type { Account } from '@/types'

export type AccountStatusFilterValue =
  | ''
  | 'active'
  | 'inactive'
  | 'error'
  | 'rate_limited'
  | 'temp_unschedulable'
  | 'unschedulable'

type AccountStatusFilterTarget = Partial<
  Pick<Account, 'status' | 'schedulable' | 'rate_limit_reset_at' | 'temp_unschedulable_until'>
>

function isFutureTimestamp(value: string | null | undefined, nowMs: number): boolean {
  if (!value) return false
  const ts = new Date(value).getTime()
  return !Number.isNaN(ts) && ts > nowMs
}

/**
 * 判断账号是否匹配账号管理页的状态筛选条件。
 * 规则与后端 `account_repo.go` 的 `accountListFilteredQuery` 保持一致。
 */
export function matchesAccountStatusFilter(
  account: AccountStatusFilterTarget,
  statusFilter: string,
  nowMs: number = Date.now()
): boolean {
  if (!statusFilter) return true

  const isRateLimited = isFutureTimestamp(account.rate_limit_reset_at, nowMs)
  const isTempUnschedulable = isFutureTimestamp(account.temp_unschedulable_until, nowMs)

  switch (statusFilter) {
    case 'active':
      return (
        account.status === 'active' &&
        account.schedulable === true &&
        !isRateLimited &&
        !isTempUnschedulable
      )
    case 'rate_limited':
      return account.status === 'active' && isRateLimited && !isTempUnschedulable
    case 'temp_unschedulable':
      return account.status === 'active' && isTempUnschedulable
    case 'unschedulable':
      return (
        account.status === 'active' &&
        account.schedulable === false &&
        !isRateLimited &&
        !isTempUnschedulable
      )
    default:
      return account.status === statusFilter
  }
}
