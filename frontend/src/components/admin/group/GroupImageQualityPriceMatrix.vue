<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { GroupImageCapabilities, ImageQuality, ImageSizeTier } from '@/types'
import {
  IMAGE_PRICE_SIZE_TIERS,
  createImageQualityPriceForm,
  getDefaultImagePreviewPrice,
  imagePriceQualitiesForPlatform,
  imagePriceTiersForPlatform,
  imagePriceTierKey,
  isEmptyImagePriceCell,
  isImagePriceCellEditable,
  type ImageQualityPriceForm
} from '@/views/admin/groupsImagePricing'

const props = withDefaults(
  defineProps<{
    platform: string
    // null：全部可编辑（新建分组、尚未加载或加载失败）
    capabilities?: GroupImageCapabilities | null
    // 用于最终价格预览的有效倍率
    multiplier?: number
    testIdPrefix?: string
  }>(),
  { capabilities: null, multiplier: 1, testIdPrefix: 'group-image-price' }
)
const model = defineModel<ImageQualityPriceForm>({ required: true })
const { t } = useI18n()

// OpenAI/composite 分组展示完整质量列；其他平台只按 auto/不传 计价，只展示每个尺寸一个单价。
const qualities = computed(() => imagePriceQualitiesForPlatform(props.platform))
// Gemini 分组多出 8K 一行，其他平台为 1K/2K/4K。
const tiers = computed(() => imagePriceTiersForPlatform(props.platform))
const qualityMatrix = computed(() => qualities.value.length > 1)

const editable = (tier: ImageSizeTier, quality: ImageQuality) =>
  isImagePriceCellEditable(props.capabilities, tier, quality)

const cellValue = (tier: ImageSizeTier, quality: ImageQuality) => model.value?.[tier]?.[quality] ?? null

// 不可编辑或未展示格子的值不会被改动，整个矩阵（含已保存但当前显示为 - 的价格）原样回传。
const updateCell = (tier: ImageSizeTier, quality: ImageQuality, event: Event) => {
  const raw = (event.target as HTMLInputElement).value
  const next = createImageQualityPriceForm()
  for (const rowTier of IMAGE_PRICE_SIZE_TIERS) {
    next[rowTier] = { ...next[rowTier], ...(model.value?.[rowTier] ?? {}) }
  }
  // 保留原始字符串，避免输入中途（如 "0."）被数字化后重置光标；提交时统一解析校验。
  next[tier][quality] = raw.trim() === '' ? null : raw
  model.value = next
}

const formatPrice = (value: number) => `$${value.toFixed(6).replace(/0+$/, '').replace(/\.$/, '')}`

const effectiveMultiplier = computed(() => (Number.isFinite(props.multiplier) ? props.multiplier : 1))

// 倍率为 1 时实收等于单价，不显示预览；倍率不为 1 时显示「×倍率 = 实收」。
const showFinalPreview = computed(() => effectiveMultiplier.value !== 1)

const formatMultiplier = (value: number) => value.toFixed(4).replace(/0+$/, '').replace(/\.$/, '')

const finalPreview = (tier: ImageSizeTier, quality: ImageQuality): string => {
  const raw = cellValue(tier, quality)
  let base: number | null = null
  if (!isEmptyImagePriceCell(raw)) {
    const parsed = Number(raw)
    base = Number.isFinite(parsed) && parsed >= 0 ? parsed : null
  } else {
    base = getDefaultImagePreviewPrice(props.platform, imagePriceTierKey(tier))
  }
  if (base === null) return ''
  return `×${formatMultiplier(effectiveMultiplier.value)} = ${formatPrice(base * effectiveMultiplier.value)}`
}

const cellPlaceholder = (tier: ImageSizeTier): string => {
  const price = getDefaultImagePreviewPrice(props.platform, imagePriceTierKey(tier))
  return price === null ? '' : t('admin.groups.imagePricing.defaultPlaceholder', { price: formatPrice(price) })
}

const hasUnsupportedCells = computed(() =>
  tiers.value.some(tier => qualities.value.some(quality => !editable(tier, quality)))
)

const qualityLabel = (quality: ImageQuality) => {
  if (!qualityMatrix.value) return t('admin.groups.imagePricing.unitPriceColumn')
  return quality === 'auto' ? t('admin.groups.imagePricing.autoColumn') : quality
}
</script>

<template>
  <div>
    <p
      v-if="showFinalPreview"
      class="mb-2 text-xs text-gray-500 dark:text-gray-400"
      :data-testid="`${testIdPrefix}-final-hint`"
    >
      {{ t('admin.groups.imagePricing.finalPreviewHint', { multiplier: formatMultiplier(effectiveMultiplier) }) }}
    </p>
    <div class="overflow-x-auto rounded-lg border border-gray-200 dark:border-dark-600">
      <table class="w-full table-fixed text-sm">
        <thead class="bg-gray-50 dark:bg-dark-700">
          <tr>
            <th class="w-24 whitespace-nowrap px-3 py-2 text-left text-xs font-medium text-gray-500 dark:text-gray-400">
              {{ t(qualityMatrix ? 'admin.groups.imagePricing.sizeQuality' : 'admin.groups.imagePricing.sizeColumn') }}
            </th>
            <th
              v-for="quality in qualities"
              :key="quality"
              class="whitespace-nowrap px-2 py-2 text-center text-xs font-medium text-gray-600 dark:text-gray-300"
            >
              {{ qualityLabel(quality) }}
            </th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="tier in tiers" :key="tier" class="border-t border-gray-100 dark:border-dark-600">
            <th class="whitespace-nowrap px-3 py-2 text-left text-xs font-medium text-gray-700 dark:text-gray-200">{{ tier }} ($)</th>
            <td v-for="quality in qualities" :key="quality" class="px-1.5 py-1.5 text-center align-top">
              <template v-if="editable(tier, quality)">
                <input
                  type="number"
                  step="0.001"
                  min="0"
                  class="input mx-auto block w-full max-w-[7rem] px-2 py-1 text-xs"
                  :data-testid="`${testIdPrefix}-${tier}-${quality}`"
                  :value="cellValue(tier, quality) ?? ''"
                  :placeholder="cellPlaceholder(tier)"
                  @input="updateCell(tier, quality, $event)"
                />
                <div
                  v-if="showFinalPreview && finalPreview(tier, quality)"
                  class="mt-0.5 text-[10px] text-gray-400 dark:text-gray-500"
                  :data-testid="`${testIdPrefix}-${tier}-${quality}-final`"
                >
                  {{ finalPreview(tier, quality) }}
                </div>
              </template>
              <span
                v-else
                class="inline-block py-1 text-gray-400 dark:text-gray-500"
                :data-testid="`${testIdPrefix}-${tier}-${quality}-unsupported`"
                :title="t('admin.groups.imagePricing.unsupportedCell')"
              >-</span>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
    <p v-if="qualityMatrix" class="mt-2 text-xs text-gray-500 dark:text-gray-400">
      {{ t('admin.groups.imagePricing.matrixHint') }}
    </p>
    <p v-if="hasUnsupportedCells" class="mt-1 text-xs text-gray-500 dark:text-gray-400">
      {{ t('admin.groups.imagePricing.unsupportedCellHint') }}
    </p>
  </div>
</template>
