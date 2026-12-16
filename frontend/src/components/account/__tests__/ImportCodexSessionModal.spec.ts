import { defineComponent, nextTick } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import zhResources from '@/i18n/locales/zh/admin/resources'
import zhAccounts from '@/i18n/locales/zh/admin/accounts'

const { importCodexSessionMock, showErrorMock } = vi.hoisted(() => ({
  importCodexSessionMock: vi.fn(),
  showErrorMock: vi.fn()
}))

vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: showErrorMock }) }))
vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: { importCodexSession: importCodexSessionMock },
    proxies: { testProxy: vi.fn() }
  }
}))
vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => {
      try {
        return actual.useI18n()
      } catch {
        return { t: (key: string) => key }
      }
    }
  }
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

const ProxySelectorStub = defineComponent({
  props: {
    modelValue: { type: Number as () => number | null, default: null },
    proxies: { type: Array, default: () => [] },
    size: { type: String, default: 'md' },
    dropdownMinWidth: { type: Number, default: 0 }
  },
  emits: ['update:modelValue'],
  template: '<div class="proxy-selector-stub">{{ modelValue ?? "direct" }}</div>'
})

const sampleProxies = [
  { id: 5, name: 'US-Proxy', protocol: 'http', host: '1.1.1.1', port: 8080, account_count: 3 },
  { id: 8, name: 'JP-Proxy', protocol: 'socks5h', host: '2.2.2.2', port: 1080, account_count: 0 }
]

const mountModal = (options: { useRealProxySelector?: boolean } = {}) =>
  mount(ImportCodexSessionModal, {
    attachTo: options.useRealProxySelector ? document.body : undefined,
    props: {
      show: false,
      proxies: sampleProxies as never,
      groups: [{ id: 9 }] as never
    },
    global: {
      plugins: options.useRealProxySelector
        ? [
            createI18n({
              legacy: false,
              locale: 'zh',
              missingWarn: false,
              fallbackWarn: false,
              messages: { zh: { admin: { proxies: zhResources.proxies, accounts: zhAccounts.accounts } } }
            })
          ]
        : [],
      stubs: {
        BaseDialog: BaseDialogStub,
        ...(options.useRealProxySelector ? { Icon: true, Transition: true } : { ProxySelector: ProxySelectorStub }),
        GroupSelector: true,
        Select: true,
        ModelWhitelistSelector: ModelWhitelistSelectorStub
      }
    }
  })

describe('ImportCodexSessionModal', () => {
  beforeEach(() => {
    localStorage.clear()
    document.body.innerHTML = ''
    importCodexSessionMock.mockReset()
    showErrorMock.mockReset()
  })

  afterEach(() => {
    document.body.innerHTML = ''
    vi.restoreAllMocks()
  })

  it('ignores legacy proxy_id and migrates legacy default priority 50 to 1, strips stale group ids, and sends per-item proxy_id', async () => {
    localStorage.setItem(
      'codex-json-import-prefs',
      JSON.stringify({ proxy_id: 5, priority: 50, group_ids: [9, 404], concurrency: 8, codex_fingerprint_mode: 'device', sync_upstream_models: true })
    )
    importCodexSessionMock.mockResolvedValue({
      total: 1, created: 1, updated: 0, skipped: 0, failed: 0,
      items: [{ index: 1, name: 'a@x.com', action: 'created', account_id: 42, synced_models_count: 12 }]
    })
    const wrapper = mountModal()
    await wrapper.setProps({ show: true })

    // 默认优先级为 1，旧缓存中的 proxy_id 不会被恢复为默认代理
    expect((wrapper.get('[data-testid="codex-import-priority"]').element as HTMLInputElement).value).toBe('1')
    expect(wrapper.get('[data-testid="codex-import-single-proxy"]').text()).toBe('direct')

    await wrapper.find('button.btn-secondary.btn-sm').trigger('click')
    await wrapper.find('textarea').setValue(JSON.stringify([{ accessToken: 't', email: 'a@x.com' }]))
    expect((wrapper.find('input[type="text"]').element as HTMLInputElement).value).toBe('a@x.com')

    await wrapper.find('form').trigger('submit')
    await flushPromises()

    const [payload, opts] = importCodexSessionMock.mock.calls[0]
    expect(payload).toEqual(
      expect.objectContaining({
        name: 'a@x.com',
        priority: 1,
        group_ids: [9],
        concurrency: 8,
        extra: { codex_fingerprint_mode: 'device' },
        sync_upstream_models: true,
        credential_extras: undefined,
        item_overrides: [{ index: 1, proxy_id: 0 }]
      })
    )
    expect(payload.proxy_id).toBeUndefined()
    expect(opts).toEqual({ itemCount: 1 })
    expect(JSON.parse(localStorage.getItem('codex-json-import-prefs') || '{}')).not.toHaveProperty('proxy_id')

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

  it('defaults single account name to email with one-click switch back to JSON name, and supports batch per-item config', async () => {
    const jwt = (claims: Record<string, unknown>) =>
      `h.${btoa(JSON.stringify(claims)).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')}.s`

    const wrapper = mountModal()
    await wrapper.setProps({ show: true })
    await wrapper.find('button.btn-secondary.btn-sm').trigger('click')

    // 单条：从 auth.json 的 id_token 中提取名称和邮箱，默认预填 email，并支持一键切回 JSON 原 name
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
    expect((wrapper.find('input[type="text"]').element as HTMLInputElement).value).toBe('alice@example.com')

    await wrapper.get('[data-testid="codex-import-use-name"]').trigger('click')
    expect((wrapper.find('input[type="text"]').element as HTMLInputElement).value).toBe('Alice Codex')
    await wrapper.get('[data-testid="codex-import-use-email"]').trigger('click')
    expect((wrapper.find('input[type="text"]').element as HTMLInputElement).value).toBe('alice@example.com')

    // 批量：无顶部默认代理，展示逐条配置表格，每条独立代理默认直连、默认优先级 1，默认预填 email（无 email 回退 name）
    const batchExport = {
      type: 'sub2api-data',
      version: 1,
      proxies: [],
      accounts: [
        { name: 'Acc One', platform: 'openai', type: 'oauth', credentials: { email: 'one@example.com', refresh_token: 'rt-1' } },
        { name: 'Acc Two Only Name', platform: 'openai', type: 'oauth', credentials: { refresh_token: 'rt-2' } },
        { name: 'Acc Three', platform: 'openai', type: 'oauth', credentials: { id_token: jwt({ email: 'three@example.com' }), refresh_token: 'rt-3' } }
      ]
    }
    await wrapper.find('textarea').setValue(JSON.stringify(batchExport))
    await flushPromises()

    expect(wrapper.find('[data-testid="codex-import-single-proxy"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="codex-import-batch-table"]').exists()).toBe(true)
    expect((wrapper.get('[data-testid="codex-import-item-name-1"]').element as HTMLInputElement).value).toBe('one@example.com')
    expect((wrapper.get('[data-testid="codex-import-item-name-2"]').element as HTMLInputElement).value).toBe('Acc Two Only Name')
    expect((wrapper.get('[data-testid="codex-import-item-name-3"]').element as HTMLInputElement).value).toBe('three@example.com')
    expect((wrapper.get('[data-testid="codex-import-item-priority-1"]').element as HTMLInputElement).value).toBe('1')
    expect(wrapper.get('[data-testid="codex-import-item-proxy-1"]').text()).toBe('direct')
    expect(wrapper.get('[data-testid="codex-import-item-proxy-2"]').text()).toBe('direct')
    expect(wrapper.get('[data-testid="codex-import-item-proxy-3"]').text()).toBe('direct')

    // 修改顶部默认优先级，仅同步未手动覆盖的条目
    await wrapper.get('[data-testid="codex-import-item-priority-2"]').setValue('15')
    await wrapper.get('[data-testid="codex-import-priority"]').setValue('30')
    await flushPromises()

    expect((wrapper.get('[data-testid="codex-import-item-priority-1"]').element as HTMLInputElement).value).toBe('30')
    expect((wrapper.get('[data-testid="codex-import-item-priority-2"]').element as HTMLInputElement).value).toBe('15')
    expect((wrapper.get('[data-testid="codex-import-item-priority-3"]').element as HTMLInputElement).value).toBe('30')

    // 条目 2 清空优先级不应强行回填，提交时校验报错
    await wrapper.get('[data-testid="codex-import-item-priority-2"]').setValue('')
    expect((wrapper.get('[data-testid="codex-import-item-priority-2"]').element as HTMLInputElement).value).toBe('')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(importCodexSessionMock).not.toHaveBeenCalled()
    expect(showErrorMock).toHaveBeenCalledWith('admin.accounts.codexJsonImport.itemPriorityInvalid')

    // 填入合法优先级，同时为条目 1 选代理 5、条目 2 保持直连并改名/改优先级、条目 3 选代理 8
    const rowProxySelectors = wrapper.findAllComponents(ProxySelectorStub)
    expect(rowProxySelectors).toHaveLength(3)
    rowProxySelectors[0].vm.$emit('update:modelValue', 5)
    await wrapper.get('[data-testid="codex-import-item-name-2"]').setValue('Custom Two')
    await wrapper.get('[data-testid="codex-import-item-priority-2"]').setValue('0')
    rowProxySelectors[2].vm.$emit('update:modelValue', 8)
    await flushPromises()

    importCodexSessionMock.mockResolvedValue({
      total: 3, created: 3, updated: 0, skipped: 0, failed: 0, items: []
    })
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    const [batchPayload, batchOpts] = importCodexSessionMock.mock.calls[0]
    expect(batchPayload).toEqual(
      expect.objectContaining({
        name: '',
        priority: 30,
        item_overrides: [
          { index: 1, proxy_id: 5 },
          { index: 2, name: 'Custom Two', proxy_id: 0, priority: 0 },
          { index: 3, proxy_id: 8 }
        ]
      })
    )
    expect(batchPayload.proxy_id).toBeUndefined()
    expect(batchOpts).toEqual({ itemCount: 3 })
  })

  it('renders real ProxySelector dropdown with account_count badges via teleport in both single and batch modes', async () => {
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue({
      x: 420,
      y: 220,
      top: 220,
      bottom: 252,
      left: 420,
      right: 620,
      width: 200,
      height: 32,
      toJSON: () => ({})
    })
    importCodexSessionMock.mockResolvedValue({
      total: 2, created: 2, updated: 0, skipped: 0, failed: 0, items: []
    })

    const wrapper = mountModal({ useRealProxySelector: true })
    await wrapper.setProps({ show: true })
    await wrapper.find('button.btn-secondary.btn-sm').trigger('click')

    // 单条模式：打开代理下拉可看到挂载账号数徽章并选中代理 5，提交时逐号下发
    await wrapper.find('textarea').setValue(JSON.stringify({ accessToken: 't1', email: 'solo@example.com' }))
    await flushPromises()
    await wrapper.get('[data-testid="codex-import-single-proxy"] .select-trigger').trigger('click')
    await nextTick()

    let dropdown = document.body.querySelector<HTMLElement>('.select-dropdown')
    expect(dropdown).not.toBeNull()
    expect(dropdown!.style.position).toBe('fixed')
    const singleBadges = Array.from(dropdown!.querySelectorAll<HTMLElement>('[data-test="proxy-account-count"]'))
    expect(singleBadges.map((el) => el.textContent?.trim())).toEqual(['3 个账号', '0 个账号'])
    expect(singleBadges[0].getAttribute('title')).toBe('当前绑定此代理的账号数')

    // 选中 US-Proxy（id: 5）
    const singleOptions = dropdown!.querySelectorAll<HTMLElement>('.select-option')
    singleOptions[1].click()
    await nextTick()
    expect(wrapper.get('[data-testid="codex-import-single-proxy"] .select-value').text()).toContain('US-Proxy')

    expect(wrapper.get('[data-testid="codex-import-single-proxy"] .select-value').classes()).toContain('[overflow-wrap:anywhere]')

    await wrapper.find('textarea').setValue(
      JSON.stringify([
        { accessToken: 't1', email: 'first@example.com' },
        { accessToken: 't2', email: 'second@example.com' }
      ])
    )
    await flushPromises()
    expect(wrapper.find('[data-testid="codex-import-single-proxy"]').exists()).toBe(false)

    const row2Trigger = wrapper.get('[data-testid="codex-import-item-proxy-2"] .select-trigger')
    expect(row2Trigger.classes()).toContain('select-trigger-sm')
    await row2Trigger.trigger('click')
    await nextTick()

    dropdown = document.body.querySelector<HTMLElement>('.select-dropdown')
    expect(dropdown).not.toBeNull()
    expect(dropdown!.style.position).toBe('fixed')
    expect(dropdown!.style.width).toBe('560px')
    expect(dropdown!.querySelector('.select-option .font-medium')?.classList.contains('[overflow-wrap:anywhere]')).toBe(true)
    expect(row2Trigger.get('.select-value').classes()).toContain('[overflow-wrap:anywhere]')
    const batchBadges = Array.from(dropdown!.querySelectorAll<HTMLElement>('[data-test="proxy-account-count"]'))
    expect(batchBadges.map((el) => el.textContent?.trim())).toEqual(['3 个账号', '0 个账号'])

    // 为第 2 行选中 JP-Proxy（id: 8），第 1 行保持直连（0）
    const batchOptions = dropdown!.querySelectorAll<HTMLElement>('.select-option')
    batchOptions[2].click()
    await nextTick()

    await wrapper.find('form').trigger('submit')
    await flushPromises()

    const [payload] = importCodexSessionMock.mock.calls[0]
    expect(payload.proxy_id).toBeUndefined()
    expect(payload.priority).toBe(1)
    expect(payload.item_overrides).toEqual([
      { index: 1, proxy_id: 0 },
      { index: 2, proxy_id: 8 }
    ])
    wrapper.unmount()
  })

  it('supports multi-file upload with BOM and validates cleared top priority on submit', async () => {
    const wrapper = mountModal()
    await wrapper.setProps({ show: true })

    const input = wrapper.find('input[type="file"]')
    const json1 = JSON.stringify({ accessToken: 't1', email: 'f1@example.com' })
    const json2 = `\uFEFF${JSON.stringify({ accessToken: 't2', name: 'File Two' })}`
    const file1 = Object.assign(new File([json1], 'a.json', { type: 'application/json' }), { text: async () => json1 })
    const file2 = Object.assign(new File([json2], 'b.json', { type: 'application/json' }), { text: async () => json2 })
    Object.defineProperty(input.element, 'files', { value: [file1, file2] })
    await input.trigger('change')
    await flushPromises()

    expect(wrapper.find('[data-testid="codex-import-batch-table"]').exists()).toBe(true)
    expect((wrapper.get('[data-testid="codex-import-item-name-1"]').element as HTMLInputElement).value).toBe('f1@example.com')
    expect((wrapper.get('[data-testid="codex-import-item-name-2"]').element as HTMLInputElement).value).toBe('File Two')

    // 清空顶部优先级不强行回填，提交时拦截
    const topPriority = wrapper.get('[data-testid="codex-import-priority"]')
    await topPriority.setValue('')
    expect((topPriority.element as HTMLInputElement).value).toBe('')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(importCodexSessionMock).not.toHaveBeenCalled()
    expect(showErrorMock).toHaveBeenCalledWith('admin.accounts.codexJsonImport.priorityInvalid')
  })

  it('defaults schedulable to false, persists last choice, and restores it on reopen', async () => {
    // 旧缓存不含 schedulable 时默认关闭（不立即调度）
    localStorage.setItem(
      'codex-json-import-prefs',
      JSON.stringify({ priority: 1, concurrency: 60, codex_fingerprint_mode: 'device', sync_upstream_models: true })
    )
    importCodexSessionMock.mockResolvedValue({
      total: 1, created: 1, updated: 0, skipped: 0, failed: 0,
      items: [{ index: 1, name: 'a@x.com', action: 'created', account_id: 11 }]
    })
    const wrapper = mountModal()
    await wrapper.setProps({ show: true })

    const toggle = wrapper.get('[data-testid="codex-import-schedulable"]')
    expect(toggle.attributes('aria-checked')).toBe('false')

    await wrapper.find('button.btn-secondary.btn-sm').trigger('click')
    await wrapper.find('textarea').setValue(JSON.stringify({ accessToken: 't1', email: 'a@x.com' }))
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    expect(importCodexSessionMock).toHaveBeenNthCalledWith(
      1,
      expect.objectContaining({ schedulable: false }),
      { itemCount: 1 }
    )
    expect(JSON.parse(localStorage.getItem('codex-json-import-prefs') || '{}').schedulable).toBe(false)

    // 关闭再打开，开启调度后导入，应记住开启状态
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })
    await flushPromises()

    const reopenedToggle = wrapper.get('[data-testid="codex-import-schedulable"]')
    expect(reopenedToggle.attributes('aria-checked')).toBe('false')
    await reopenedToggle.trigger('click')
    expect(reopenedToggle.attributes('aria-checked')).toBe('true')

    await wrapper.find('textarea').setValue(JSON.stringify({ accessToken: 't2', email: 'b@x.com' }))
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    expect(importCodexSessionMock).toHaveBeenNthCalledWith(
      2,
      expect.objectContaining({ schedulable: true }),
      { itemCount: 1 }
    )
    expect(JSON.parse(localStorage.getItem('codex-json-import-prefs') || '{}').schedulable).toBe(true)

    // 再次打开弹窗应恢复上次的开启状态
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })
    await flushPromises()
    expect(wrapper.get('[data-testid="codex-import-schedulable"]').attributes('aria-checked')).toBe('true')
  })
})

