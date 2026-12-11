import { defineComponent } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const { importCodexSessionMock, showErrorMock } = vi.hoisted(() => ({
  importCodexSessionMock: vi.fn(),
  showErrorMock: vi.fn()
}))

vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: showErrorMock }) }))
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
    showErrorMock.mockReset()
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

  it('defaults concurrency to 60, falls back to 60 on invalid cache, and allows clearing concurrency to type 50', async () => {
    importCodexSessionMock.mockResolvedValue({
      total: 1, created: 1, updated: 0, skipped: 0, failed: 0,
      items: [{ index: 1, name: 'a@x.com', action: 'created', account_id: 10 }]
    })
    const wrapper = mountModal()
    await wrapper.setProps({ show: true })

    const concurrencyInput = wrapper.get('[data-testid="codex-import-concurrency"]')
    expect((concurrencyInput.element as HTMLInputElement).value).toBe('60')

    await wrapper.find('button.btn-secondary.btn-sm').trigger('click')
    await wrapper.find('textarea').setValue(JSON.stringify({ refresh_token: 'rt-1', email: 'a@x.com' }))

    // 清空输入框不应强行回填 1，且提交空值时应拦截并提示错误
    await concurrencyInput.setValue('')
    expect((concurrencyInput.element as HTMLInputElement).value).toBe('')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(importCodexSessionMock).not.toHaveBeenCalled()
    expect(showErrorMock).toHaveBeenCalledWith('admin.accounts.concurrencyInvalid')

    // 重新输入 50 不应变成 150
    await concurrencyInput.setValue('50')
    expect((concurrencyInput.element as HTMLInputElement).value).toBe('50')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(importCodexSessionMock).toHaveBeenCalledWith(
      expect.objectContaining({ concurrency: 50 }),
      { itemCount: 1 }
    )

    // 缓存中的非法并发数回退到默认 60
    localStorage.setItem('codex-json-import-prefs', JSON.stringify({ concurrency: 0 }))
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })
    await flushPromises()
    expect((wrapper.get('[data-testid="codex-import-concurrency"]').element as HTMLInputElement).value).toBe('60')
  })

  it('prominently displays parsed name and email for single and batch JSON imports', async () => {
    const jwt = (claims: Record<string, unknown>) =>
      `h.${btoa(JSON.stringify(claims)).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')}.s`

    const wrapper = mountModal()
    await wrapper.setProps({ show: true })
    await wrapper.find('button.btn-secondary.btn-sm').trigger('click')

    // 单条：从 auth.json 的 id_token 中提取名称和邮箱，并支持点击快捷选用邮箱作账号名
    const authJson = {
      tokens: {
        id_token: jwt({ name: 'Alice Codex', email: 'alice@example.com' }),
        refresh_token: 'rt-alice'
      }
    }
    await wrapper.find('textarea').setValue(JSON.stringify(authJson))
    await flushPromises()

    expect(wrapper.get('[data-testid="codex-import-preview-name"]').text()).toBe('Alice Codex')
    expect(wrapper.get('[data-testid="codex-import-preview-email"]').text()).toBe('alice@example.com')
    expect((wrapper.find('input[type="text"]').element as HTMLInputElement).value).toBe('Alice Codex')

    await wrapper.get('[data-testid="codex-import-use-email"]').trigger('click')
    expect((wrapper.find('input[type="text"]').element as HTMLInputElement).value).toBe('alice@example.com')

    // 批量：sub2api 导出格式展开后，预览列表展示每条的名称与邮箱
    const batchExport = {
      type: 'sub2api-data',
      version: 1,
      proxies: [],
      accounts: [
        { name: 'Acc One', platform: 'openai', type: 'oauth', credentials: { email: 'one@example.com', refresh_token: 'rt-1' } },
        { name: 'Acc Two', platform: 'openai', type: 'oauth', credentials: { id_token: jwt({ email: 'two@example.com' }), refresh_token: 'rt-2' } }
      ]
    }
    await wrapper.find('textarea').setValue(JSON.stringify(batchExport))
    await flushPromises()

    const items = wrapper.findAll('[data-testid="codex-import-preview-item"]')
    expect(items).toHaveLength(2)
    expect(items[0].text()).toContain('Acc One')
    expect(items[0].text()).toContain('one@example.com')
    expect(items[1].text()).toContain('Acc Two')
    expect(items[1].text()).toContain('two@example.com')
  })
})

