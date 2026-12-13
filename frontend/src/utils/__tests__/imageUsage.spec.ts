import { describe, expect, it } from 'vitest'
import { formatImageSizeBreakdown } from '../imageUsage'

describe('formatImageSizeBreakdown', () => {
  it('keeps standard tiers in order', () => {
    expect(formatImageSizeBreakdown({ image_size_breakdown: { '4K': 1, '1K': 2 } } as never)).toBe('1K x 2, 4K x 1')
  })

  it('shows custom pixel-tier labels after standard tiers', () => {
    expect(
      formatImageSizeBreakdown({ image_size_breakdown: { 'layer:L': 3, '2K': 1, '1.5K': 1, zero: 0 } } as never),
    ).toBe('2K x 1, 1.5K x 1, layer:L x 3')
  })

  it('returns empty string without breakdown', () => {
    expect(formatImageSizeBreakdown({ image_size_breakdown: null } as never)).toBe('')
  })
})
