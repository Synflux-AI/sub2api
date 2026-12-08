import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import OpenAIImageCapabilityMatrixField from '../OpenAIImageCapabilityMatrixField.vue'
import {
  applyOpenAIImageCapabilitiesToExtra,
  createFullOpenAIImageCapabilityMatrix,
  openAIImageCapabilitiesBulkPayload,
  openAIImageCapabilitiesPayload,
  openAIImageRowHasAutoCostRisk,
  readOpenAIImageCapabilities,
  type OpenAIImageCapabilityMatrix
} from '../openaiImageCapabilities'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key })
  }
})

const ALL = ['auto', 'low', 'medium', 'high', 'xhigh', 'max']
const full = () => createFullOpenAIImageCapabilityMatrix()

describe('openaiImageCapabilities helpers', () => {
  it('reads a missing configuration as unlimited', () => {
    expect(readOpenAIImageCapabilities(undefined)).toEqual(full())
    expect(readOpenAIImageCapabilities({})).toEqual(full())
  })

  it('derives full rows from the legacy size tier key', () => {
    expect(readOpenAIImageCapabilities({ openai_image_size_tiers: ['4k', ' 1K'] })).toEqual({ '1K': ALL, '2K': [], '4K': ALL })
    expect(readOpenAIImageCapabilities({ openai_image_size_tiers: [] })).toEqual(full())
    expect(readOpenAIImageCapabilities({ openai_image_size_tiers: ['1K', '2K', '4K'] })).toEqual(full())
  })

  it('prefers the new key over the legacy key', () => {
    expect(
      readOpenAIImageCapabilities({
        openai_image_capabilities: { '2K': ['low', 'auto', 'bogus'] },
        openai_image_size_tiers: ['1K']
      })
    ).toEqual({ '1K': [], '2K': ['auto', 'low'], '4K': [] })
    expect(readOpenAIImageCapabilities({ openai_image_capabilities: {}, openai_image_size_tiers: ['1K'] })).toEqual(full())
  })

  it('omits both keys when every cell is checked and writes a sparse matrix otherwise', () => {
    expect(openAIImageCapabilitiesPayload(full())).toBeNull()

    const extra: Record<string, unknown> = { openai_image_size_tiers: ['4K'], openai_image_capabilities: { '1K': ['low'] } }
    applyOpenAIImageCapabilitiesToExtra(extra, full())
    expect(extra).not.toHaveProperty('openai_image_size_tiers')
    expect(extra).not.toHaveProperty('openai_image_capabilities')

    const legacy: Record<string, unknown> = { openai_image_size_tiers: ['4K'] }
    applyOpenAIImageCapabilitiesToExtra(legacy, { '1K': ['low', 'auto'], '2K': [], '4K': ['max'] })
    expect(legacy).toEqual({ openai_image_capabilities: { '1K': ['auto', 'low'], '4K': ['max'] } })
  })

  it('sends an empty object for unlimited in bulk edit', () => {
    expect(openAIImageCapabilitiesBulkPayload(full())).toEqual({})
    expect(openAIImageCapabilitiesBulkPayload({ '1K': [], '2K': ['high'], '4K': [] })).toEqual({ '2K': ['high'] })
  })

  it('flags rows that check auto without every other quality', () => {
    expect(openAIImageRowHasAutoCostRisk(['auto', 'low'])).toBe(true)
    expect(openAIImageRowHasAutoCostRisk(ALL as never)).toBe(false)
    expect(openAIImageRowHasAutoCostRisk(['low'])).toBe(false)
  })
})

const mountField = (initial: OpenAIImageCapabilityMatrix = full()) => {
  const wrapper = mount(OpenAIImageCapabilityMatrixField, {
    props: {
      modelValue: initial,
      'onUpdate:modelValue': (value: OpenAIImageCapabilityMatrix) => wrapper.setProps({ modelValue: value })
    }
  })
  return wrapper
}
const input = (wrapper: ReturnType<typeof mountField>, id: string) =>
  wrapper.get(`[data-testid="openai-image-capability-${id}"]`).element as HTMLInputElement

describe('OpenAIImageCapabilityMatrixField', () => {
  it('toggles single cells and marks row/column headers indeterminate', async () => {
    const wrapper = mountField()
    await wrapper.get('[data-testid="openai-image-capability-2K-high"]').setValue(false)

    expect(wrapper.props('modelValue')['2K']).toEqual(['auto', 'low', 'medium', 'xhigh', 'max'])
    expect(input(wrapper, 'row-2K').indeterminate).toBe(true)
    expect(input(wrapper, 'row-2K').checked).toBe(false)
    expect(input(wrapper, 'col-high').indeterminate).toBe(true)
    expect(input(wrapper, 'row-1K').checked).toBe(true)
    expect(input(wrapper, 'row-1K').indeterminate).toBe(false)
  })

  it('toggles whole rows and columns', async () => {
    const wrapper = mountField()
    await wrapper.get('[data-testid="openai-image-capability-row-4K"]').setValue(false)
    expect(wrapper.props('modelValue')['4K']).toEqual([])

    // 部分勾选的列（indeterminate），点击后补满整列
    expect(input(wrapper, 'col-max').indeterminate).toBe(true)
    await wrapper.get('[data-testid="openai-image-capability-col-max"]').setValue(true)
    expect(wrapper.props('modelValue')['4K']).toEqual(['max'])

    // 整列已勾满，点击后取消整列
    await wrapper.get('[data-testid="openai-image-capability-col-max"]').setValue(false)
    expect(wrapper.props('modelValue')).toEqual({
      '1K': ['auto', 'low', 'medium', 'high', 'xhigh'],
      '2K': ['auto', 'low', 'medium', 'high', 'xhigh'],
      '4K': []
    })

    await wrapper.get('[data-testid="openai-image-capability-col-low"]').setValue(true)
    expect(wrapper.props('modelValue')['4K']).toEqual(['low'])

    // 部分勾选的行，点击后补满整行
    await wrapper.get('[data-testid="openai-image-capability-row-4K"]').setValue(true)
    expect(wrapper.props('modelValue')['4K']).toEqual(ALL)
  })

  it('select all restores every cell', async () => {
    const wrapper = mountField({ '1K': ['low'], '2K': [], '4K': [] })
    await wrapper.get('[data-testid="openai-image-capability-select-all"]').trigger('click')
    expect(wrapper.props('modelValue')).toEqual(full())
  })

  it('keeps at least one cell checked', async () => {
    const wrapper = mountField({ '1K': [], '2K': ['medium'], '4K': [] })

    const last = wrapper.get('[data-testid="openai-image-capability-2K-medium"]')
    await last.setValue(false)
    expect((last.element as HTMLInputElement).checked).toBe(true)
    expect(wrapper.props('modelValue')['2K']).toEqual(['medium'])

    await wrapper.get('[data-testid="openai-image-capability-col-medium"]').setValue(false)
    expect(wrapper.props('modelValue')['2K']).toEqual(['medium'])

    const wrapperRow = mountField({ '1K': ['auto', 'low'], '2K': [], '4K': [] })
    await wrapperRow.get('[data-testid="openai-image-capability-row-1K"]').trigger('change')
    // 未勾满的行点击是补满，不会清空
    expect(wrapperRow.props('modelValue')['1K']).toEqual(ALL)
    await wrapperRow.get('[data-testid="openai-image-capability-row-1K"]').setValue(false)
    expect(wrapperRow.props('modelValue')['1K']).toEqual(ALL)
    expect(input(wrapperRow, 'row-1K').checked).toBe(true)
  })

  it('shows the auto cost hint only when auto is checked without a full row', async () => {
    const wrapper = mountField()
    expect(wrapper.find('[data-testid="openai-image-capability-auto-hint"]').exists()).toBe(false)

    await wrapper.get('[data-testid="openai-image-capability-1K-xhigh"]').setValue(false)
    expect(wrapper.find('[data-testid="openai-image-capability-auto-hint"]').exists()).toBe(true)

    await wrapper.get('[data-testid="openai-image-capability-1K-auto"]').setValue(false)
    expect(wrapper.find('[data-testid="openai-image-capability-auto-hint"]').exists()).toBe(false)
  })

  it('disables every checkbox when disabled', () => {
    const wrapper = mount(OpenAIImageCapabilityMatrixField, { props: { modelValue: full(), disabled: true } })
    const inputs = wrapper.findAll('input[type="checkbox"]')
    expect(inputs.length).toBe(18 + 3 + 6)
    expect(inputs.every(item => (item.element as HTMLInputElement).disabled)).toBe(true)
  })
})
