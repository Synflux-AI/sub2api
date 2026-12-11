/**
 * Parses and validates account concurrency input on submit.
 * Returns a positive integer (>= 1) or null if empty/invalid.
 */
export const parsePositiveConcurrency = (value: unknown): number | null => {
  if (typeof value === 'string') {
    const trimmed = value.trim()
    if (!trimmed) return null
    const parsed = Number(trimmed)
    return Number.isInteger(parsed) && parsed >= 1 ? parsed : null
  }
  if (typeof value === 'number') {
    return Number.isInteger(value) && value >= 1 ? value : null
  }
  return null
}
