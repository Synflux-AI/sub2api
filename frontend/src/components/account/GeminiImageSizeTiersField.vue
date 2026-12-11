<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { GEMINI_IMAGE_SIZE_TIERS, normalizeGeminiImageSizeTiers, type GeminiImageSizeTier } from './geminiImageSizeTiers'

const props = defineProps<{
  disabled?: boolean
  hideLabel?: boolean
  testIdPrefix?: string
}>()
const model = defineModel<GeminiImageSizeTier[]>({ default: () => [...GEMINI_IMAGE_SIZE_TIERS] })
const { t } = useI18n()

const isLastSelected = (tier: GeminiImageSizeTier) => model.value.length === 1 && model.value[0] === tier

// 至少保留一档：取消最后一档时恢复勾选。
const toggleTier = (tier: GeminiImageSizeTier, event: Event) => {
  const input = event.target as HTMLInputElement
  if (!input.checked && isLastSelected(tier)) {
    input.checked = true
    return
  }
  const next = input.checked ? [...model.value, tier] : model.value.filter(item => item !== tier)
  model.value = normalizeGeminiImageSizeTiers(next)
}

const testId = (tier: GeminiImageSizeTier) => `${props.testIdPrefix ?? 'gemini-image-size-tier'}-${tier}`
</script>

<template>
  <div>
    <label v-if="!hideLabel" class="input-label mb-2 block">{{ t('admin.accounts.gemini.imageSizeTiers') }}</label>
    <div class="grid grid-cols-4 gap-2">
      <label
        v-for="tier in GEMINI_IMAGE_SIZE_TIERS"
        :key="tier"
        class="flex items-center gap-2 rounded-lg border border-gray-200 px-3 py-2 text-sm dark:border-dark-600"
        :class="disabled ? 'cursor-not-allowed' : 'cursor-pointer'"
        :title="isLastSelected(tier) ? t('admin.accounts.gemini.imageSizeTiersAtLeastOne') : undefined"
      >
        <input
          type="checkbox"
          class="rounded border-gray-300 text-primary-600 focus:ring-primary-500 dark:border-dark-500"
          :data-testid="testId(tier)"
          :checked="model.includes(tier)"
          :disabled="disabled"
          @change="toggleTier(tier, $event)"
        />
        <span class="text-gray-700 dark:text-gray-200">{{ tier }}</span>
      </label>
    </div>
    <p class="input-hint">{{ t('admin.accounts.gemini.imageSizeTiersDesc') }}</p>
  </div>
</template>
