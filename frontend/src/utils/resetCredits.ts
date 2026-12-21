import type { OpenAIQuotaUsage } from '@/api/admin/accounts'
import type { Account } from '@/types'

export function readCachedResetCredits(account: Pick<Account, 'extra'>, now = Date.now()): OpenAIQuotaUsage | null {
  const cached = account.extra?.codex_reset_credit_snapshot
  if (!cached || typeof cached !== 'object' || Array.isArray(cached)) return null
  const { available_count: count, credits: rawCredits } = cached
  if (typeof count !== 'number' || !Number.isFinite(count) || count < 0) return null

  const credits: { expires_at: string }[] = []
  if (Array.isArray(rawCredits)) {
    for (const credit of rawCredits) {
      const expiresAt = credit?.expires_at
      if (typeof expiresAt !== 'string' || !expiresAt.trim()) continue
      if (!(Date.parse(expiresAt) > now)) continue
      credits.push({ expires_at: expiresAt })
    }
  }
  const availableCount = Math.min(Math.max(count, 0), credits.length)
  if (count > 0 && availableCount === 0) return null
  return {
    fetched_at: 0,
    rate_limit_reset_credits: { available_count: availableCount, credits }
  }
}
