import { describe, expect, it } from 'vitest'
import { parsePositiveConcurrency } from '../concurrency'

describe('parsePositiveConcurrency', () => {
  it('accepts positive integers as numbers or trimmed numeric strings', () => {
    expect(parsePositiveConcurrency(1)).toBe(1)
    expect(parsePositiveConcurrency(50)).toBe(50)
    expect(parsePositiveConcurrency(60)).toBe(60)
    expect(parsePositiveConcurrency('50')).toBe(50)
    expect(parsePositiveConcurrency(' 60 ')).toBe(60)
  })

  it('rejects empty, zero, negative, non-integer, and non-numeric values', () => {
    expect(parsePositiveConcurrency('')).toBeNull()
    expect(parsePositiveConcurrency('   ')).toBeNull()
    expect(parsePositiveConcurrency(0)).toBeNull()
    expect(parsePositiveConcurrency('0')).toBeNull()
    expect(parsePositiveConcurrency(-3)).toBeNull()
    expect(parsePositiveConcurrency(1.5)).toBeNull()
    expect(parsePositiveConcurrency(Number.NaN)).toBeNull()
    expect(parsePositiveConcurrency(Number.POSITIVE_INFINITY)).toBeNull()
    expect(parsePositiveConcurrency(null)).toBeNull()
    expect(parsePositiveConcurrency(undefined)).toBeNull()
    expect(parsePositiveConcurrency('abc')).toBeNull()
  })
})
