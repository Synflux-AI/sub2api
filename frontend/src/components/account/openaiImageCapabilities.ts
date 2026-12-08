// OpenAI 账号生图能力：尺寸档位 × 质量 支持矩阵（Issue #382）。
// 存储于账号 extra.openai_image_capabilities，形如 {"1K":["auto","low"],"2K":["low"]}；
// 缺少的尺寸表示不支持。新键不存在时按旧键 openai_image_size_tiers 推导。

export const OPENAI_IMAGE_SIZE_TIERS = ['1K', '2K', '4K'] as const
export type OpenAIImageSizeTier = (typeof OPENAI_IMAGE_SIZE_TIERS)[number]

// 列顺序固定；auto 表示 quality=auto 或请求未传 quality。
export const OPENAI_IMAGE_QUALITIES = ['auto', 'low', 'medium', 'high', 'xhigh', 'max'] as const
export type OpenAIImageQuality = (typeof OPENAI_IMAGE_QUALITIES)[number]

export const OPENAI_IMAGE_CAPABILITIES_EXTRA_KEY = 'openai_image_capabilities'
export const OPENAI_IMAGE_SIZE_TIERS_EXTRA_KEY = 'openai_image_size_tiers'

// 每个尺寸一行，值为已勾选的质量（按列顺序）；空数组表示该尺寸不支持。
export type OpenAIImageCapabilityMatrix = Record<OpenAIImageSizeTier, OpenAIImageQuality[]>

export const OPENAI_IMAGE_CAPABILITY_CELL_COUNT = OPENAI_IMAGE_SIZE_TIERS.length * OPENAI_IMAGE_QUALITIES.length

export function createFullOpenAIImageCapabilityMatrix(): OpenAIImageCapabilityMatrix {
  return {
    '1K': [...OPENAI_IMAGE_QUALITIES],
    '2K': [...OPENAI_IMAGE_QUALITIES],
    '4K': [...OPENAI_IMAGE_QUALITIES]
  }
}

function createEmptyMatrix(): OpenAIImageCapabilityMatrix {
  return { '1K': [], '2K': [], '4K': [] }
}

function normalizeQualities(values: readonly unknown[]): OpenAIImageQuality[] {
  const normalized = values
    .filter((item): item is string => typeof item === 'string')
    .map(item => item.trim().toLowerCase())
  return OPENAI_IMAGE_QUALITIES.filter(quality => normalized.includes(quality))
}

// 按固定行列顺序规范化矩阵（去重、去掉未知值）。
export function normalizeOpenAIImageCapabilityMatrix(
  matrix: Partial<Record<string, readonly unknown[]>> | null | undefined
): OpenAIImageCapabilityMatrix {
  const result = createEmptyMatrix()
  for (const tier of OPENAI_IMAGE_SIZE_TIERS) {
    const row = matrix?.[tier]
    result[tier] = Array.isArray(row) ? normalizeQualities(row) : []
  }
  return result
}

export function countOpenAIImageCapabilityCells(matrix: OpenAIImageCapabilityMatrix): number {
  return OPENAI_IMAGE_SIZE_TIERS.reduce((sum, tier) => sum + (matrix[tier]?.length ?? 0), 0)
}

export function isFullOpenAIImageCapabilityMatrix(matrix: OpenAIImageCapabilityMatrix): boolean {
  return countOpenAIImageCapabilityCells(matrix) === OPENAI_IMAGE_CAPABILITY_CELL_COUNT
}

function readLegacySizeTiers(extra: Record<string, unknown> | null | undefined): OpenAIImageSizeTier[] {
  const raw = extra?.[OPENAI_IMAGE_SIZE_TIERS_EXTRA_KEY]
  const values = Array.isArray(raw)
    ? raw.filter((item): item is string => typeof item === 'string').map(item => item.trim().toUpperCase())
    : []
  const tiers = OPENAI_IMAGE_SIZE_TIERS.filter(tier => values.includes(tier))
  return tiers.length > 0 ? tiers : [...OPENAI_IMAGE_SIZE_TIERS]
}

// 读取账号 extra 中的支持矩阵：
// - 新键存在：空对象或 18 格全满 = 不限；否则精确按配置（无有效格时视为不限，避免出现全空矩阵）。
// - 新键不存在：按旧键尺寸档位推导，允许的尺寸整行勾满；旧键缺省/为空/三档全选 = 不限。
export function readOpenAIImageCapabilities(extra: unknown): OpenAIImageCapabilityMatrix {
  const record = extra && typeof extra === 'object' ? (extra as Record<string, unknown>) : null
  if (record && Object.prototype.hasOwnProperty.call(record, OPENAI_IMAGE_CAPABILITIES_EXTRA_KEY)) {
    const raw = record[OPENAI_IMAGE_CAPABILITIES_EXTRA_KEY]
    if (raw && typeof raw === 'object' && !Array.isArray(raw)) {
      const matrix = normalizeOpenAIImageCapabilityMatrix(raw as Record<string, unknown[]>)
      if (countOpenAIImageCapabilityCells(matrix) > 0) {
        return matrix
      }
    }
    return createFullOpenAIImageCapabilityMatrix()
  }
  const tiers = readLegacySizeTiers(record)
  const result = createEmptyMatrix()
  for (const tier of tiers) {
    result[tier] = [...OPENAI_IMAGE_QUALITIES]
  }
  return result
}

// 写入用的稀疏矩阵：只包含有勾选的尺寸；全选（不限）返回 null。
export function openAIImageCapabilitiesPayload(
  matrix: OpenAIImageCapabilityMatrix
): Partial<Record<OpenAIImageSizeTier, OpenAIImageQuality[]>> | null {
  const normalized = normalizeOpenAIImageCapabilityMatrix(matrix)
  const count = countOpenAIImageCapabilityCells(normalized)
  if (count === 0 || count === OPENAI_IMAGE_CAPABILITY_CELL_COUNT) {
    return null
  }
  const payload: Partial<Record<OpenAIImageSizeTier, OpenAIImageQuality[]>> = {}
  for (const tier of OPENAI_IMAGE_SIZE_TIERS) {
    if (normalized[tier].length > 0) {
      payload[tier] = normalized[tier]
    }
  }
  return payload
}

// 创建/编辑：全选时删除新旧两个键；否则写新键并删除旧键。
export function applyOpenAIImageCapabilitiesToExtra(
  extra: Record<string, unknown>,
  matrix: OpenAIImageCapabilityMatrix
): void {
  const payload = openAIImageCapabilitiesPayload(matrix)
  delete extra[OPENAI_IMAGE_SIZE_TIERS_EXTRA_KEY]
  if (payload) {
    extra[OPENAI_IMAGE_CAPABILITIES_EXTRA_KEY] = payload
  } else {
    delete extra[OPENAI_IMAGE_CAPABILITIES_EXTRA_KEY]
  }
}

// 批量编辑：后端按 {} 视为不限，且新键优先于旧键，因此全选时发送空对象。
export function openAIImageCapabilitiesBulkPayload(
  matrix: OpenAIImageCapabilityMatrix
): Partial<Record<OpenAIImageSizeTier, OpenAIImageQuality[]>> {
  return openAIImageCapabilitiesPayload(matrix) ?? {}
}

// 某行勾选了 auto 但未勾满其余质量：auto 请求可能实际产生未勾选档位的费用。
export function openAIImageRowHasAutoCostRisk(qualities: readonly OpenAIImageQuality[]): boolean {
  if (!qualities.includes('auto')) return false
  return OPENAI_IMAGE_QUALITIES.some(quality => quality !== 'auto' && !qualities.includes(quality))
}
