// Gemini 账号生图尺寸档位（1K/2K/4K/8K）。
// 存储于账号 extra.gemini_image_size_tiers，形如 ["1K","2K"]；缺省、空列表或四档全选表示不限。
// 选号时按请求 generationConfig.imageConfig.imageSize 只调度允许该档位的账号，未传尺寸不受限制。

export const GEMINI_IMAGE_SIZE_TIERS = ['1K', '2K', '4K', '8K'] as const

export type GeminiImageSizeTier = (typeof GEMINI_IMAGE_SIZE_TIERS)[number]

export const GEMINI_IMAGE_SIZE_TIERS_EXTRA_KEY = 'gemini_image_size_tiers'

export function normalizeGeminiImageSizeTiers(tiers: readonly string[]): GeminiImageSizeTier[] {
  const normalized = tiers.map(item => item.trim().toUpperCase())
  return GEMINI_IMAGE_SIZE_TIERS.filter(tier => normalized.includes(tier))
}

// 返回账号允许的档位（按 1K/2K/4K/8K 排序）；未配置、空列表或无有效档位视为四档全允许。
export function readGeminiImageSizeTiers(extra: unknown): GeminiImageSizeTier[] {
  const raw = (extra as Record<string, unknown> | null | undefined)?.[GEMINI_IMAGE_SIZE_TIERS_EXTRA_KEY]
  const values = Array.isArray(raw) ? raw.filter((item): item is string => typeof item === 'string') : []
  const tiers = normalizeGeminiImageSizeTiers(values)
  return tiers.length > 0 ? tiers : [...GEMINI_IMAGE_SIZE_TIERS]
}

// 四档全选即不限：返回 null，表示 extra 中不写该键（批量编辑以空列表清除）。
export function geminiImageSizeTiersPayload(tiers: readonly string[]): GeminiImageSizeTier[] | null {
  const normalized = normalizeGeminiImageSizeTiers(tiers)
  if (normalized.length === 0 || normalized.length === GEMINI_IMAGE_SIZE_TIERS.length) {
    return null
  }
  return normalized
}

export function applyGeminiImageSizeTiersToExtra(extra: Record<string, unknown>, tiers: readonly string[]): void {
  const payload = geminiImageSizeTiersPayload(tiers)
  if (payload) {
    extra[GEMINI_IMAGE_SIZE_TIERS_EXTRA_KEY] = payload
  } else {
    delete extra[GEMINI_IMAGE_SIZE_TIERS_EXTRA_KEY]
  }
}
