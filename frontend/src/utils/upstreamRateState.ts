import type { UpstreamBillingProbeSnapshot, UpstreamBillingData } from '@/types'

const parseMinute = (value?: string) => {
  if (typeof value !== 'string') return null
  const match = /^(\d{2}):(\d{2})$/.exec(value)
  if (!match) return null
  const hour = Number(match[1])
  const minute = Number(match[2])
  return hour < 24 && minute < 60 ? hour * 60 + minute : null
}
const minuteInTimeZone = (timestamp: number, timeZone?: string) => {
  if (!timeZone) return null
  try {
    const parts = new Intl.DateTimeFormat('en-GB', {
      timeZone,
      hour: '2-digit',
      minute: '2-digit',
      hourCycle: 'h23'
    }).formatToParts(new Date(timestamp))
    const hour = Number(parts.find(part => part.type === 'hour')?.value)
    const minute = Number(parts.find(part => part.type === 'minute')?.value)
    return Number.isInteger(hour) && Number.isInteger(minute) ? hour * 60 + minute : null
  } catch {
    return null
  }
}

function calculateRate(billing: UpstreamBillingData | undefined, now: number) {
  if (!billing) return null
  if (billing.billing_scope !== 'token') return null
  const base = billing.resolved_rate_multiplier
  if (typeof base !== 'number' || !Number.isFinite(base) || base < 0) return null
  if (typeof billing.peak_rate_enabled !== 'boolean') return null
  if (!billing.peak_rate_enabled) return base
  const start = parseMinute(billing.peak_start)
  const end = parseMinute(billing.peak_end)
  const minute = minuteInTimeZone(now, billing.timezone)
  const peak = billing.peak_rate_multiplier
  if (start == null || end == null || minute == null || start >= end || typeof peak !== 'number' || !Number.isFinite(peak) || peak < 0) return null
  const value = minute >= start && minute < end ? base * peak : base
  return Number.isFinite(value) ? value : null
}

export function upstreamRateState(snapshot: UpstreamBillingProbeSnapshot | undefined, now: number) {
  const receivedAt = Date.parse(snapshot?.received_at ?? '')
  const nextProbe = Date.parse(snapshot?.next_probe_at ?? '')
  const freshUntil = typeof snapshot?.fresh_until === 'string' ? Date.parse(snapshot.fresh_until)
    : snapshot?.status === 'ok' && nextProbe > receivedAt ? receivedAt + 2 * (nextProbe - receivedAt) : NaN
  const valid = Number.isFinite(receivedAt) && receivedAt <= now + 5 * 60_000 && Number.isFinite(freshUntil) && freshUntil > receivedAt
  const stale = !Number.isFinite(receivedAt) ? snapshot?.status === 'ok' : !valid || now > freshUntil
  const rate = valid && !stale && (snapshot?.status === 'ok' || snapshot?.status === 'failed')
    ? calculateRate(snapshot.data, now) : null
  return { receivedAt, stale, rate }
}
