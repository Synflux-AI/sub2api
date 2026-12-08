<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  OPENAI_IMAGE_QUALITIES,
  OPENAI_IMAGE_SIZE_TIERS,
  countOpenAIImageCapabilityCells,
  createFullOpenAIImageCapabilityMatrix,
  isFullOpenAIImageCapabilityMatrix,
  normalizeOpenAIImageCapabilityMatrix,
  openAIImageRowHasAutoCostRisk,
  type OpenAIImageCapabilityMatrix,
  type OpenAIImageQuality,
  type OpenAIImageSizeTier
} from './openaiImageCapabilities'

const props = defineProps<{
  disabled?: boolean
  hideLabel?: boolean
  testIdPrefix?: string
}>()
const model = defineModel<OpenAIImageCapabilityMatrix>({ default: () => createFullOpenAIImageCapabilityMatrix() })
const { t } = useI18n()

const prefix = computed(() => props.testIdPrefix ?? 'openai-image-capability')
const totalChecked = computed(() => countOpenAIImageCapabilityCells(model.value))
const isAllChecked = computed(() => isFullOpenAIImageCapabilityMatrix(model.value))

const isChecked = (tier: OpenAIImageSizeTier, quality: OpenAIImageQuality) =>
  model.value[tier]?.includes(quality) ?? false

const rowCount = (tier: OpenAIImageSizeTier) => model.value[tier]?.length ?? 0
const columnCount = (quality: OpenAIImageQuality) =>
  OPENAI_IMAGE_SIZE_TIERS.filter(tier => isChecked(tier, quality)).length

const rowState = (tier: OpenAIImageSizeTier) => {
  const count = rowCount(tier)
  return { checked: count === OPENAI_IMAGE_QUALITIES.length, indeterminate: count > 0 && count < OPENAI_IMAGE_QUALITIES.length }
}
const columnState = (quality: OpenAIImageQuality) => {
  const count = columnCount(quality)
  return { checked: count === OPENAI_IMAGE_SIZE_TIERS.length, indeterminate: count > 0 && count < OPENAI_IMAGE_SIZE_TIERS.length }
}

const isLastChecked = (tier: OpenAIImageSizeTier, quality: OpenAIImageQuality) =>
  totalChecked.value === 1 && isChecked(tier, quality)

const cloneMatrix = (): Record<OpenAIImageSizeTier, OpenAIImageQuality[]> => ({
  '1K': [...(model.value['1K'] ?? [])],
  '2K': [...(model.value['2K'] ?? [])],
  '4K': [...(model.value['4K'] ?? [])]
})

// 应用变更；结果为空矩阵时拒绝并把复选框恢复为当前状态（至少保留一格）。
const commit = (next: Record<OpenAIImageSizeTier, OpenAIImageQuality[]>, restore: () => void) => {
  const normalized = normalizeOpenAIImageCapabilityMatrix(next)
  if (countOpenAIImageCapabilityCells(normalized) === 0) {
    restore()
    return
  }
  model.value = normalized
}

const toggleCell = (tier: OpenAIImageSizeTier, quality: OpenAIImageQuality, event: Event) => {
  const input = event.target as HTMLInputElement
  const next = cloneMatrix()
  next[tier] = input.checked ? [...next[tier], quality] : next[tier].filter(item => item !== quality)
  commit(next, () => {
    input.checked = isChecked(tier, quality)
  })
}

const toggleRow = (tier: OpenAIImageSizeTier, event: Event) => {
  const input = event.target as HTMLInputElement
  const next = cloneMatrix()
  // 整行已勾满时取消整行；否则补满整行。
  next[tier] = rowState(tier).checked ? [] : [...OPENAI_IMAGE_QUALITIES]
  commit(next, () => {
    const state = rowState(tier)
    input.checked = state.checked
    input.indeterminate = state.indeterminate
  })
}

const toggleColumn = (quality: OpenAIImageQuality, event: Event) => {
  const input = event.target as HTMLInputElement
  const next = cloneMatrix()
  const enable = !columnState(quality).checked
  for (const tier of OPENAI_IMAGE_SIZE_TIERS) {
    next[tier] = enable ? [...next[tier], quality] : next[tier].filter(item => item !== quality)
  }
  commit(next, () => {
    const state = columnState(quality)
    input.checked = state.checked
    input.indeterminate = state.indeterminate
  })
}

const selectAll = () => {
  if (props.disabled) return
  model.value = createFullOpenAIImageCapabilityMatrix()
}

const qualityLabel = (quality: OpenAIImageQuality) =>
  quality === 'auto' ? t('admin.accounts.openai.imageCapabilities.autoColumn') : quality

const autoRiskTiers = computed(() =>
  OPENAI_IMAGE_SIZE_TIERS.filter(tier => openAIImageRowHasAutoCostRisk(model.value[tier] ?? []))
)

const checkboxClass =
  'rounded border-gray-300 text-primary-600 focus:ring-primary-500 disabled:cursor-not-allowed dark:border-dark-500'
</script>

<template>
  <div>
    <div class="mb-2 flex items-center justify-between gap-2">
      <label v-if="!hideLabel" class="input-label mb-0 block">{{ t('admin.accounts.openai.imageCapabilities.title') }}</label>
      <span v-else />
      <button
        type="button"
        class="btn btn-secondary btn-sm px-2 py-1 text-xs"
        :data-testid="`${prefix}-select-all`"
        :disabled="disabled || isAllChecked"
        @click="selectAll"
      >
        {{ t('admin.accounts.openai.imageCapabilities.selectAll') }}
      </button>
    </div>
    <div class="overflow-x-auto rounded-lg border border-gray-200 dark:border-dark-600">
      <table class="min-w-full text-sm">
        <thead class="bg-gray-50 dark:bg-dark-700">
          <tr>
            <th class="px-2 py-2 text-left text-xs font-medium text-gray-500 dark:text-gray-400">
              {{ t('admin.accounts.openai.imageCapabilities.sizeQuality') }}
            </th>
            <th
              v-for="quality in OPENAI_IMAGE_QUALITIES"
              :key="quality"
              class="px-2 py-2 text-center text-xs font-medium text-gray-600 dark:text-gray-300"
            >
              <label class="inline-flex flex-col items-center gap-1" :class="disabled ? 'cursor-not-allowed' : 'cursor-pointer'">
                <span class="whitespace-nowrap">{{ qualityLabel(quality) }}</span>
                <input
                  type="checkbox"
                  :class="checkboxClass"
                  :data-testid="`${prefix}-col-${quality}`"
                  :checked="columnState(quality).checked"
                  :indeterminate="columnState(quality).indeterminate"
                  :disabled="disabled"
                  @change="toggleColumn(quality, $event)"
                />
              </label>
            </th>
          </tr>
        </thead>
        <tbody>
          <tr
            v-for="tier in OPENAI_IMAGE_SIZE_TIERS"
            :key="tier"
            class="border-t border-gray-100 dark:border-dark-600"
          >
            <th class="px-2 py-2 text-left text-xs font-medium text-gray-700 dark:text-gray-200">
              <label class="inline-flex items-center gap-2" :class="disabled ? 'cursor-not-allowed' : 'cursor-pointer'">
                <input
                  type="checkbox"
                  :class="checkboxClass"
                  :data-testid="`${prefix}-row-${tier}`"
                  :checked="rowState(tier).checked"
                  :indeterminate="rowState(tier).indeterminate"
                  :disabled="disabled"
                  @change="toggleRow(tier, $event)"
                />
                <span>{{ tier }}</span>
              </label>
            </th>
            <td v-for="quality in OPENAI_IMAGE_QUALITIES" :key="quality" class="px-2 py-2 text-center">
              <input
                type="checkbox"
                :class="checkboxClass"
                :data-testid="`${prefix}-${tier}-${quality}`"
                :checked="isChecked(tier, quality)"
                :disabled="disabled"
                :title="isLastChecked(tier, quality) ? t('admin.accounts.openai.imageCapabilities.atLeastOne') : undefined"
                @change="toggleCell(tier, quality, $event)"
              />
            </td>
          </tr>
        </tbody>
      </table>
    </div>
    <p
      v-if="autoRiskTiers.length > 0"
      class="mt-2 rounded-md bg-amber-50 px-3 py-2 text-xs text-amber-700 dark:bg-amber-900/20 dark:text-amber-300"
      :data-testid="`${prefix}-auto-hint`"
    >
      {{ t('admin.accounts.openai.imageCapabilities.autoCostHint', { tiers: autoRiskTiers.join(' / ') }) }}
    </p>
    <p class="input-hint">{{ t('admin.accounts.openai.imageCapabilities.description') }}</p>
    <p class="input-hint">{{ t('admin.accounts.openai.imageCapabilities.newQualityNote') }}</p>
  </div>
</template>
