import { createSharedComposable, useTimestamp } from '@vueuse/core'
import type { AccountListItem, DrainAfterAction } from '@/types'

export const useDrainClock = createSharedComposable(() => useTimestamp({ interval: 1000 }))

export function getAccountDrainUntil(account: AccountListItem): string | null {
  const until = account.drain_until ?? account.extra?.drain_until
  return typeof until === 'string' && until.trim() ? until : null
}

export function getDrainAction(account: AccountListItem): DrainAfterAction {
  return (account.drain_after_action ?? account.extra?.drain_after_action) === 'resume' ? 'resume' : 'pause'
}

export function isDrainingAt(account: AccountListItem, now: number) {
  if (!(account.draining ?? account.extra?.draining === true)) return false
  const until = getAccountDrainUntil(account)
  return !(until && getDrainAction(account) === 'resume' && Date.parse(until) <= now)
}
