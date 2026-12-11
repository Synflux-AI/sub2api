import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'

import GeminiImageSizeTiersField from '../GeminiImageSizeTiersField.vue'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

describe('GeminiImageSizeTiersField', () => {
  it('renders 1K/2K/4K/8K checkboxes', () => {
    const wrapper = mount(GeminiImageSizeTiersField, { props: { modelValue: ['1K', '2K', '4K', '8K'] } })
    for (const tier of ['1K', '2K', '4K', '8K']) {
      expect((wrapper.find(`[data-testid="gemini-image-size-tier-${tier}"]`).element as HTMLInputElement).checked).toBe(true)
    }
  })

  it('emits tiers in fixed order when toggling', async () => {
    const wrapper = mount(GeminiImageSizeTiersField, { props: { modelValue: ['8K'] } })
    await wrapper.find('[data-testid="gemini-image-size-tier-1K"]').setValue(true)
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toEqual(['1K', '8K'])
  })

  it('keeps at least one tier selected', async () => {
    const wrapper = mount(GeminiImageSizeTiersField, { props: { modelValue: ['4K'] } })
    const input = wrapper.find('[data-testid="gemini-image-size-tier-4K"]')
    await input.setValue(false)
    expect(wrapper.emitted('update:modelValue')).toBeUndefined()
    expect((input.element as HTMLInputElement).checked).toBe(true)
  })
})
