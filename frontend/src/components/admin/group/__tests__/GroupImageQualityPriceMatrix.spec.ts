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

  it('does not preview a made-up default price for empty cells', () => {
    const wrapper = mountMatrix(1.5)
    expect(wrapper.find('[data-testid="group-image-price-1K-auto-final"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="group-image-price-2K-high-final"]').exists()).toBe(false)
  })

  it.each(['openai', 'gemini', 'grok'])('does not put a fixed default price into the placeholder for %s groups', platform => {
    const wrapper = mount(GroupImageQualityPriceMatrix, {
      props: { platform, capabilities: null, modelValue: createImageQualityPriceForm() }
    })
    const placeholder = wrapper.find('[data-testid="group-image-price-1K-auto"]').attributes('placeholder')
    expect(placeholder).toBe('admin.groups.imagePricing.emptyPlaceholder')
    expect(placeholder).not.toMatch(/\$/)
  })
})

describe('GroupImageQualityPriceMatrix platform columns', () => {
  const mountFor = (platform: string) => {
    const form = createImageQualityPriceForm()
    form['1K'].auto = '0.02'
    form['1K'].high = '0.08'
    return mount(GroupImageQualityPriceMatrix, {
      props: { platform, capabilities: null, modelValue: form }
    })
  }

  it.each(['openai', 'composite'])('shows the full size × quality matrix for %s groups', platform => {
    const wrapper = mountFor(platform)
    expect(wrapper.findAll('thead th')).toHaveLength(7)
    expect(wrapper.find('[data-testid="group-image-price-1K-high"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('admin.groups.imagePricing.matrixHint')
  })

  it.each(['gemini', 'antigravity', 'grok'])('shows only one price per size for %s groups', platform => {
    const wrapper = mountFor(platform)
    expect(wrapper.findAll('thead th')).toHaveLength(2)
    expect(wrapper.find('thead').text()).toContain('admin.groups.imagePricing.unitPriceColumn')
    expect(wrapper.find('[data-testid="group-image-price-1K-auto"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="group-image-price-1K-high"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('admin.groups.imagePricing.matrixHint')
  })

  it('keeps hidden quality prices when editing a size-only platform', async () => {
    const wrapper = mountFor('gemini')
    await wrapper.find('[data-testid="group-image-price-1K-auto"]').setValue('0.03')
    const emitted = wrapper.emitted('update:modelValue')
    expect(emitted).toBeTruthy()
    const next = emitted![emitted!.length - 1][0] as ReturnType<typeof createImageQualityPriceForm>
    expect(next['1K'].auto).toBe('0.03')
    expect(next['1K'].high).toBe('0.08')
  })
})

describe('GroupImageQualityPriceMatrix size rows', () => {
  const mountFor = (platform: string) =>
    mount(GroupImageQualityPriceMatrix, {
      props: { platform, capabilities: null, modelValue: createImageQualityPriceForm() }
    })

  it('adds an 8K row for gemini groups', () => {
    const wrapper = mountFor('gemini')
    expect(wrapper.findAll('tbody tr')).toHaveLength(4)
    expect(wrapper.find('[data-testid="group-image-price-8K-auto"]').exists()).toBe(true)
  })

  it.each(['openai', 'composite', 'antigravity', 'grok'])('keeps 1K/2K/4K rows for %s groups', platform => {
    const wrapper = mountFor(platform)
    expect(wrapper.findAll('tbody tr')).toHaveLength(3)
    expect(wrapper.find('[data-testid^="group-image-price-8K"]').exists()).toBe(false)
  })
})
