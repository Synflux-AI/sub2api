<template>
  <section class="mt-3 border-t border-gray-200 pt-3 dark:border-dark-600" data-testid="image-pixel-pricing">
    <label class="block text-xs font-medium text-gray-500 dark:text-gray-400">
      {{ t('admin.channels.imagePricing.title') }}
    </label>
    <p class="mt-1 text-xs text-gray-400">{{ t('admin.channels.imagePricing.hint') }}</p>

    <div v-for="kind in tierKinds" :key="kind" class="mt-3">
      <div class="flex items-center justify-between">
        <label class="text-xs text-gray-500 dark:text-gray-400">
          {{ t(`admin.channels.imagePricing.${kind === 'pixel_tiers' ? 'pixelTiers' : 'layerPixelTiers'}`) }}
        </label>
        <button
          type="button"
          class="text-xs text-primary-600 hover:text-primary-700"
          :data-testid="`add-${kind}`"
          @click="addTier(kind)"
        >
          + {{ t('admin.channels.form.addTier') }}
        </button>
      </div>
      <p v-if="kind === 'layer_pixel_tiers'" class="mt-0.5 text-xs text-gray-400">
        {{ t('admin.channels.imagePricing.layerPixelTiersHint') }}
      </p>
      <div
        v-for="(tier, index) in modelValue[kind]"
        :key="index"
        class="mt-2 grid grid-cols-1 gap-2 sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_minmax(0,1fr)_2rem] sm:items-end"
        :data-testid="`${kind}-row`"
      >
        <label class="min-w-0 text-xs text-gray-400">
          {{ t('admin.channels.imagePricing.maxPixels') }}
          <input
            :value="tier.max_pixels"
            type="number"
            step="1"
            min="1"
            class="input mt-0.5 text-sm"
            placeholder="4194304"
            @input="updateTier(kind, index, 'max_pixels', ($event.target as HTMLInputElement).value)"
          />
        </label>
        <label class="min-w-0 text-xs text-gray-400">
          {{ t('admin.channels.imagePricing.price') }}
          <input
            :value="tier.price"
            type="number"
            step="any"
            min="0"
            class="input mt-0.5 text-sm"
            @input="updateTier(kind, index, 'price', ($event.target as HTMLInputElement).value)"
          />
        </label>
        <label class="min-w-0 text-xs text-gray-400">
          {{ t('admin.channels.imagePricing.label') }}
          <input
            :value="tier.label"
            type="text"
            maxlength="16"
            class="input mt-0.5 text-sm"
            placeholder="2K"
            @input="updateTier(kind, index, 'label', ($event.target as HTMLInputElement).value)"
          />
        </label>
        <button
          type="button"
          class="self-end pb-2 text-gray-400 hover:text-red-500"
          :aria-label="t('common.delete')"
          @click="removeTier(kind, index)"
        >
          ×
        </button>
      </div>
    </div>

    <div class="mt-3 grid grid-cols-1 gap-2 sm:grid-cols-2">
      <label class="text-xs text-gray-400">
        {{ t('admin.channels.imagePricing.referencePrice') }}
        <input
          :value="modelValue.reference_price"
          type="number"
          step="any"
          min="0"
          class="input mt-0.5 text-sm"
          data-testid="image-reference-price"
          @input="update({ reference_price: ($event.target as HTMLInputElement).value })"
        />
      </label>
      <label class="text-xs text-gray-400">
        {{ t('admin.channels.imagePricing.referenceFreeCount') }}
        <input
          :value="modelValue.reference_free_count"
          type="number"
          step="1"
          min="0"
          class="input mt-0.5 text-sm"
          data-testid="image-reference-free-count"
          @input="update({ reference_free_count: ($event.target as HTMLInputElement).value })"
        />
      </label>
    </div>
  </section>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import type { ImagePixelTierFormEntry, ImagePricingFormEntry } from './types'

type TierKind = 'pixel_tiers' | 'layer_pixel_tiers'

const props = defineProps<{ modelValue: ImagePricingFormEntry }>()
const emit = defineEmits<{ 'update:modelValue': [value: ImagePricingFormEntry] }>()
const { t } = useI18n()

const tierKinds: TierKind[] = ['pixel_tiers', 'layer_pixel_tiers']

function update(patch: Partial<ImagePricingFormEntry>) {
  emit('update:modelValue', { ...props.modelValue, ...patch })
}

function addTier(kind: TierKind) {
  update({ [kind]: [...props.modelValue[kind], { max_pixels: null, price: null, label: '' }] })
}

function removeTier(kind: TierKind, index: number) {
  update({ [kind]: props.modelValue[kind].filter((_, i) => i !== index) })
}

function updateTier(kind: TierKind, index: number, field: keyof ImagePixelTierFormEntry, value: string) {
  const tiers = props.modelValue[kind].map((tier, i) => (i === index ? { ...tier, [field]: value } : tier))
  update({ [kind]: tiers })
}
</script>
