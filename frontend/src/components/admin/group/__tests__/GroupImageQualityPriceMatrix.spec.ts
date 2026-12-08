import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'

import GroupImageQualityPriceMatrix from '../GroupImageQualityPriceMatrix.vue'
import { createImageQualityPriceForm } from '@/views/admin/groupsImagePricing'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, unknown>) =>
        params ? `${key}:${Object.values(params).join(',')}` : key
    })
  }
})

const mountMatrix = (multiplier: number) => {
  const form = createImageQualityPriceForm()
  form['1K'].low = '0.2'
  return mount(GroupImageQualityPriceMatrix, {
    props: { platform: 'openai', capabilities: null, multiplier, modelValue: form }
  })
}

describe('GroupImageQualityPriceMatrix final price preview', () => {
  it('hides the preview when the multiplier is 1', () => {
    const wrapper = mountMatrix(1)
    expect(wrapper.find('[data-testid="group-image-price-final-hint"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="group-image-price-1K-low-final"]').exists()).toBe(false)
  })

  it('shows multiplier and final price when the multiplier is not 1', () => {
    const wrapper = mountMatrix(1.5)
    expect(wrapper.find('[data-testid="group-image-price-final-hint"]').text()).toContain('1.5')
    expect(wrapper.find('[data-testid="group-image-price-1K-low-final"]').text()).toBe('×1.5 = $0.3')
  })

  it('puts the default price into the placeholder', () => {
    const wrapper = mountMatrix(1)
    const placeholder = wrapper.find('[data-testid="group-image-price-1K-auto"]').attributes('placeholder')
    expect(placeholder).toMatch(/^admin\.groups\.imagePricing\.defaultPlaceholder:\$/)
  })
})
