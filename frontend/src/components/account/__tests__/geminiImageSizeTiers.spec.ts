import { describe, expect, it } from 'vitest'

import {
  GEMINI_IMAGE_SIZE_TIERS_EXTRA_KEY,
  applyGeminiImageSizeTiersToExtra,
  geminiImageSizeTiersPayload,
  readGeminiImageSizeTiers
} from '../geminiImageSizeTiers'

describe('geminiImageSizeTiers', () => {
  it('treats missing, empty or invalid config as all four tiers', () => {
    expect(readGeminiImageSizeTiers(undefined)).toEqual(['1K', '2K', '4K', '8K'])
    expect(readGeminiImageSizeTiers({ [GEMINI_IMAGE_SIZE_TIERS_EXTRA_KEY]: [] })).toEqual(['1K', '2K', '4K', '8K'])
    expect(readGeminiImageSizeTiers({ [GEMINI_IMAGE_SIZE_TIERS_EXTRA_KEY]: ['16K'] })).toEqual(['1K', '2K', '4K', '8K'])
  })

  it('reads tiers in fixed order, case-insensitively', () => {
    expect(readGeminiImageSizeTiers({ [GEMINI_IMAGE_SIZE_TIERS_EXTRA_KEY]: ['8k', ' 1K '] })).toEqual(['1K', '8K'])
  })

  it('omits the key when all tiers are selected', () => {
    expect(geminiImageSizeTiersPayload(['1K', '2K', '4K', '8K'])).toBeNull()
    const extra: Record<string, unknown> = { [GEMINI_IMAGE_SIZE_TIERS_EXTRA_KEY]: ['1K'], other: true }
    applyGeminiImageSizeTiersToExtra(extra, ['8K', '4K', '2K', '1K'])
    expect(extra).toEqual({ other: true })
  })

  it('writes a subset in fixed order', () => {
    const extra: Record<string, unknown> = {}
    applyGeminiImageSizeTiersToExtra(extra, ['8K', '2K'])
    expect(extra[GEMINI_IMAGE_SIZE_TIERS_EXTRA_KEY]).toEqual(['2K', '8K'])
  })
})
