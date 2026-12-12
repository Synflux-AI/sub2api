import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import ImagePixelPricingSection from '../ImagePixelPricingSection.vue'
import {
  apiImagePricingToForm,
  createDefaultImagePricingForm,
  formImagePricingToAPI,
  validateImagePricing,
  type ImagePricingFormEntry,
} from '../types'

vi.mock('vue-i18n', async importOriginal => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key }),
}))

const t = (key: string) => key

describe('image pricing converters', () => {
  it('empty form maps to null', () => {
    expect(formImagePricingToAPI(createDefaultImagePricingForm())).toBeNull()
    expect(formImagePricingToAPI(undefined)).toBeNull()
  })

  it('round-trips configured pricing', () => {
    const api = {
      pixel_tiers: [{ max_pixels: 2621440, price: 0.012, label: 'S' }, { max_pixels: 8294400, price: 0.047 }],
      layer_pixel_tiers: [{ max_pixels: 1048576, price: 0.006 }],
      reference_price: 0.002,
      reference_free_count: 1,
    }
    expect(formImagePricingToAPI(apiImagePricingToForm(api))).toEqual(api)
  })

  it('omits empty optional fields', () => {
    const form: ImagePricingFormEntry = {
      pixel_tiers: [{ max_pixels: '100', price: '0.5', label: ' ' }],
      layer_pixel_tiers: [],
      reference_price: '',
      reference_free_count: '0',
    }
    expect(formImagePricingToAPI(form)).toEqual({ pixel_tiers: [{ max_pixels: 100, price: 0.5 }] })
  })
})

describe('validateImagePricing', () => {
  const base = (): ImagePricingFormEntry => ({
    pixel_tiers: [{ max_pixels: 100, price: 1, label: '' }, { max_pixels: 200, price: 2, label: '' }],
    layer_pixel_tiers: [],
    reference_price: null,
    reference_free_count: null,
  })

  it('accepts valid and empty configs', () => {
    expect(validateImagePricing(base(), t)).toBeNull()
    expect(validateImagePricing(createDefaultImagePricingForm(), t)).toBeNull()
  })

  it('rejects bad tiers and extras', () => {
    const descending = base()
    descending.pixel_tiers[1].max_pixels = 50
    expect(validateImagePricing(descending, t)).toBe('admin.channels.imagePricing.validation.ascending')
    const zero = base()
    zero.pixel_tiers[0].max_pixels = 0
    expect(validateImagePricing(zero, t)).toBe('admin.channels.imagePricing.validation.maxPixels')
    const negative = base()
    negative.pixel_tiers[0].price = -1
    expect(validateImagePricing(negative, t)).toBe('admin.channels.imagePricing.validation.price')
    const badFree = base()
    badFree.reference_free_count = '1.5'
    expect(validateImagePricing(badFree, t)).toBe('admin.channels.imagePricing.validation.freeCount')
    const extrasOnly = createDefaultImagePricingForm()
    extrasOnly.reference_price = '0.1'
    expect(validateImagePricing(extrasOnly, t)).toBe('admin.channels.imagePricing.validation.pixelTiersRequired')
  })
})

describe('ImagePixelPricingSection', () => {
  it('adds, edits and removes tiers', async () => {
    const wrapper = mount(ImagePixelPricingSection, { props: { modelValue: createDefaultImagePricingForm() } })
    await wrapper.get('[data-testid="add-pixel_tiers"]').trigger('click')
    let emitted = wrapper.emitted('update:modelValue')!.at(-1)![0] as ImagePricingFormEntry
    expect(emitted.pixel_tiers).toHaveLength(1)

    await wrapper.setProps({ modelValue: emitted })
    const inputs = wrapper.findAll('[data-testid="pixel_tiers-row"] input')
    await inputs[0].setValue('4194304')
    emitted = wrapper.emitted('update:modelValue')!.at(-1)![0] as ImagePricingFormEntry
    expect(emitted.pixel_tiers[0].max_pixels).toBe('4194304')

    await wrapper.setProps({ modelValue: emitted })
    await wrapper.get('[data-testid="pixel_tiers-row"] button').trigger('click')
    emitted = wrapper.emitted('update:modelValue')!.at(-1)![0] as ImagePricingFormEntry
    expect(emitted.pixel_tiers).toHaveLength(0)
  })
})
