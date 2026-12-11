import { defineComponent } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const { importCodexSessionMock } = vi.hoisted(() => ({ importCodexSessionMock: vi.fn() }))

vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn() }) }))
vi.mock('@/api/admin', () => ({ adminAPI: { accounts: { importCodexSession: importCodexSessionMock } } }))
vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

import ImportCodexSessionModal from '../ImportCodexSessionModal.vue'

const BaseDialogStub = defineComponent({
  props: { show: { type: Boolean, default: false } },
  template: '<div v-if="show"><slot /><slot name="footer" /></div>'
})

const ModelWhitelistSelectorStub = defineComponent({
  props: { modelValue: { type: Array, default: () => [] } },
  emits: ['update:modelValue'],
  template: '<div data-testid="manual-models">{{ modelValue.join(",") }}</div>'
})

const mountModal = () =>
  mount(ImportCodexSessionModal, {
    props: { show: false, proxies: [{ id: 5 }] as never, groups: [{ id: 9 }] as never },
    global: {
      stubs: {
        BaseDialog: BaseDialogStub,
        ProxySelector: true,
        GroupSelector: true,
        Select: true,
        ModelWhitelistSelector: ModelWhitelistSelectorStub
      }
    }
  })

describe('ImportCodexSessionModal', () => {
  beforeEach(() => {
    localStorage.clear()
    importCodexSessionMock.mockReset()
  })

  it('restores saved prefs without stale ids, syncs upstream models and shows an edit entry per account', async () => {
    localStorage.setItem(
      'codex-json-import-prefs',
      JSON.stringify({ proxy_id: 404, group_ids: [9, 404], concurrency: 8, codex_fingerprint_mode: 'device', sync_upstream_models: true })
    )
    importCodexSessionMock.mockResolvedValue({
      total: 1, created: 1, updated: 0, skipped: 0, failed: 0,
      items: [{ index: 1, name: 'a@x.com', action: 'created', account_id: 42, synced_models_count: 12 }]
    })
    const wrapper = mountModal()
    await wrapper.setProps({ show: true })

    await wrapper.find('button.btn-secondary.btn-sm').trigger('click')
    await wrapper.find('textarea').setValue(JSON.stringify([{ accessToken: 't', email: 'a@x.com' }]))
    expect((wrapper.find('input[type="text"]').element as HTMLInputElement).value).toBe('a@x.com')

    await wrapper.find('form').trigger('submit')
    await flushPromises()

    expect(importCodexSessionMock).toHaveBeenCalledWith(
      expect.objectContaining({
        name: 'a@x.com',
        proxy_id: null,
        group_ids: [9],
        concurrency: 8,
        extra: { codex_fingerprint_mode: 'device' },
        sync_upstream_models: true,
        credential_extras: undefined
      }),
      { itemCount: 1 }
    )
    expect(wrapper.find('[data-testid="codex-import-result"]').text()).toContain('a@x.com')
    await wrapper.find('[data-testid="codex-import-result"] button').trigger('click')
    expect(wrapper.emitted('edit')).toEqual([[42]])
    expect(wrapper.emitted('imported')).toHaveLength(1)
  })

  it('lists non model-sync warnings and lets the same file be picked again', async () => {
    importCodexSessionMock.mockResolvedValue({
      total: 1, created: 0, updated: 1, skipped: 0, failed: 0,
      items: [{ index: 1, name: 'a@x.com', action: 'updated', account_id: 7, model_sync_error: '同步上游模型失败：上游请求超时（15s）' }],
      warnings: [
        { index: 1, name: 'a@x.com', message: '同步上游模型失败：上游请求超时（15s），账号已导入，可在编辑账号中重试' },
        { index: 1, name: 'a@x.com', message: '已有账号包含 refresh_token，本次 accessToken-only 导入已保留自动续期凭据' }
      ]
    })
    const wrapper = mountModal()
    await wrapper.setProps({ show: true })

    const input = wrapper.find('input[type="file"]')
    const json = JSON.stringify({ accessToken: 't', email: 'a@x.com' })
    const file = Object.assign(new File([json], 'auth.json', { type: 'application/json' }), { text: async () => json })
    Object.defineProperty(input.element, 'files', { value: [file] })
    Object.defineProperty(input.element, 'value', { value: 'C:\\fakepath\\auth.json', writable: true })
    await input.trigger('change')
    await flushPromises()
    expect((input.element as HTMLInputElement).value).toBe('')
    expect(wrapper.find('[data-testid="codex-import-count"]').exists()).toBe(true)

    await wrapper.find('form').trigger('submit')
    await flushPromises()
    const warnings = wrapper.find('[data-testid="codex-import-warnings"]')
    expect(warnings.text()).toContain('refresh_token')
    expect(warnings.text()).not.toContain('同步上游模型失败')
  })

  it('passes parsed batch count to importCodexSession for dynamic timeout scaling', async () => {
    importCodexSessionMock.mockResolvedValue({
      total: 15, created: 15, updated: 0, skipped: 0, failed: 0, items: []
    })
    const wrapper = mountModal()
    await wrapper.setProps({ show: true })

    const batch = Array.from({ length: 15 }, (_, idx) => ({ accessToken: `t-${idx}`, email: `u${idx}@x.com` }))
    await wrapper.find('button.btn-secondary.btn-sm').trigger('click')
    await wrapper.find('textarea').setValue(JSON.stringify(batch))

    await wrapper.find('form').trigger('submit')
    await flushPromises()

    expect(importCodexSessionMock).toHaveBeenCalledWith(
      expect.objectContaining({ sync_upstream_models: true }),
      { itemCount: 15 }
    )
  })

  it('clears manualModels when reopening the modal or clicking continue import', async () => {
    localStorage.setItem(
      'codex-json-import-prefs',
      JSON.stringify({ proxy_id: null, group_ids: [], concurrency: 3, codex_fingerprint_mode: 'device', sync_upstream_models: false })
    )
    importCodexSessionMock.mockResolvedValue({
      total: 1, created: 1, updated: 0, skipped: 0, failed: 0,
      items: [{ index: 1, name: 'first@x.com', action: 'created', account_id: 1 }]
    })
    const wrapper = mountModal()
    await wrapper.setProps({ show: true })

    await wrapper.find('button.btn-secondary.btn-sm').trigger('click')
    await wrapper.find('textarea').setValue(JSON.stringify({ accessToken: 't1', email: 'first@x.com' }))
    wrapper.findComponent(ModelWhitelistSelectorStub).vm.$emit('update:modelValue', ['gpt-5', 'gpt-5-codex'])
    await flushPromises()

    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(importCodexSessionMock).toHaveBeenNthCalledWith(
      1,
      expect.objectContaining({
        sync_upstream_models: false,
        credential_extras: { model_mapping: { 'gpt-5': 'gpt-5', 'gpt-5-codex': 'gpt-5-codex' } }
      }),
      { itemCount: 1 }
    )

    // 点击「继续导入」应清空 manualModels
    const continueButton = wrapper.findAll('button').find((b) => b.text() === 'admin.accounts.codexJsonImport.continue')
    expect(continueButton).toBeDefined()
    await continueButton!.trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="manual-models"]').text()).toBe('')

    await wrapper.find('textarea').setValue(JSON.stringify({ accessToken: 't2', email: 'second@x.com' }))
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(importCodexSessionMock).toHaveBeenNthCalledWith(
      2,
      expect.objectContaining({
        sync_upstream_models: false,
        credential_extras: undefined
      }),
      { itemCount: 1 }
    )

    // 关闭弹窗再打开也应清空 manualModels
    const continueButtonAgain = wrapper.findAll('button').find((b) => b.text() === 'admin.accounts.codexJsonImport.continue')
    expect(continueButtonAgain).toBeDefined()
    await continueButtonAgain!.trigger('click')
    await flushPromises()
    wrapper.findComponent(ModelWhitelistSelectorStub).vm.$emit('update:modelValue', ['o3'])
    await flushPromises()
    expect(wrapper.find('[data-testid="manual-models"]').text()).toBe('o3')

    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })
    await flushPromises()
    expect(wrapper.find('[data-testid="manual-models"]').text()).toBe('')
  })
})

