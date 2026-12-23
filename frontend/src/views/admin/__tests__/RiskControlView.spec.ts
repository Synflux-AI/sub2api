import { beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, h } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import type { DOMWrapper, VueWrapper } from '@vue/test-utils'

import RiskControlView from '../RiskControlView.vue'
import type { ContentModerationAPIKeyStatus, ContentModerationConfig, ContentModerationLog, UpdateContentModerationConfig } from '@/api/admin/riskControl'

const {
  getConfig,
  updateConfig,
  searchAccounts,
  getStatus,
  listLogs,
  getGroups,
  getProxies,
  testAPIKeys,
  showError,
  showSuccess,
} = vi.hoisted(() => ({
  getConfig: vi.fn(),
  updateConfig: vi.fn(),
  searchAccounts: vi.fn(),
  getStatus: vi.fn(),
  listLogs: vi.fn(),
  getGroups: vi.fn(),
  getProxies: vi.fn(),
  testAPIKeys: vi.fn(),
  showError: vi.fn(),
  showSuccess: vi.fn(),
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    riskControl: {
      getConfig,
      updateConfig,
      searchAccounts,
      getStatus,
      listLogs,
      testAPIKeys,
      deleteFlaggedHash: vi.fn(),
      clearFlaggedHashes: vi.fn(),
      unbanUser: vi.fn(),
      listRuleVersions: vi.fn().mockResolvedValue({
        engine: 'typesafe',
        active_version: 'content-audit-13-zh-v1',
        builtin_version: 'content-audit-13-zh-v1',
        versions: [],
      }),
      createRuleVersion: vi.fn(),
      activateRuleVersion: vi.fn(),
    },
    groups: {
      getAll: getGroups,
    },
    proxies: {
      getAll: getProxies,
    },
  },
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError,
    showSuccess,
  }),
}))

vi.mock('@/utils/apiError', () => ({
  extractApiErrorMessage: (_err: unknown, fallback: string) => fallback,
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      locale: { value: 'zh' },
      t: (key: string, params?: Record<string, string | number>) => {
        if (key === 'admin.riskControl.preBlockAPIKeyLoadSummary') {
          return `同步并发 ${params?.active} / 可用 Key ${params?.available}，累计 ${params?.total} 次，worker：${params?.workerActive} / ${params?.workerTotal}`
        }
        return key.replace(/\{(\w+)\}/g, (_, token) => String(params?.[token] ?? `{${token}}`))
      },
    }),
  }
})

const baseConfig = (): ContentModerationConfig => ({
  enabled: true,
  mode: 'pre_block',
  base_url: 'https://api.openai.com',
  model: 'omni-moderation-latest',
  proxy_id: null,
  api_key_configured: false,
  api_key_masked: '',
  api_key_count: 0,
  api_key_masks: [],
  api_key_statuses: [],
  timeout_ms: 3000,
  sample_rate: 100,
  excluded_account_ids: [],
  excluded_accounts: [],
  all_groups: true,
  group_ids: [],
  record_non_hits: false,
  worker_count: 4,
  queue_size: 32768,
  block_status: 403,
  block_message: '内容审计命中风险规则，请调整输入后重试',
  email_on_hit: true,
  auto_ban_enabled: true,
  ban_threshold: 10,
  violation_window_hours: 720,
  retry_count: 2,
  hit_retention_days: 180,
  non_hit_retention_days: 3,
  pre_hash_check_enabled: false,
  blocked_keywords: [],
  keyword_blocking_mode: 'keyword_and_api',
  thresholds: {
    harassment: 0.98,
    sexual: 0.65,
  },
  model_filter: {
    type: 'all',
    models: [],
  },
})

const runtimeStatus = () => ({
  enabled: true,
  risk_control_enabled: true,
  mode: 'pre_block',
  worker_count: 4,
  max_workers: 32,
  active_workers: 0,
  idle_workers: 4,
  queue_size: 32768,
  queue_length: 0,
  queue_usage_percent: 0,
  enqueued: 0,
  dropped: 0,
  processed: 0,
  errors: 0,
  pre_block_active: 0,
  pre_block_checked: 0,
  pre_block_allowed: 0,
  pre_block_blocked: 0,
  pre_block_errors: 0,
  pre_block_avg_latency_ms: 0,
  audit_api_calls: 0,
  audit_cache_hits: 0,
  audit_input_tokens: 0,
  audit_output_tokens: 0,
  audit_cost_usd: 0,
  pre_block_api_key_active: 0,
  pre_block_api_key_available_count: 0,
  pre_block_api_key_total_calls: 0,
  pre_block_api_key_loads: [],
  api_key_statuses: [],
  flagged_hash_count: 0,
  last_cleanup_deleted_hit: 0,
  last_cleanup_deleted_non_hit: 0,
})

const AppLayoutStub = { template: '<div><slot /></div>' }
const BaseDialogStub = defineComponent({
  props: {
    show: {
      type: Boolean,
      default: false,
    },
  },
  template: '<div v-if="show"><slot /><slot name="footer" /></div>',
})
const ModelWhitelistSelectorStub = defineComponent({
  props: {
    modelValue: {
      type: Array,
      default: () => [],
    },
  },
  emits: ['update:modelValue'],
  setup(props, { emit }) {
    const onInput = (event: Event) => {
      const value = (event.target as HTMLInputElement).value
      emit(
        'update:modelValue',
        value
          .split(/[,\n]/)
          .map((item) => item.trim())
          .filter(Boolean)
      )
    }
    return () =>
      h('input', {
        'data-test': 'model-filter-input',
        value: (props.modelValue as string[]).join('\n'),
        onInput,
      })
  },
})

function findButtonByText(wrapper: VueWrapper, text: string): DOMWrapper<HTMLButtonElement> {
  const button = wrapper.findAll<HTMLButtonElement>('button').find((item) => item.text().includes(text))
  if (!button) {
    throw new Error(`button not found: ${text}`)
  }
  return button
}

describe('admin RiskControlView', () => {
  beforeEach(() => {
    getConfig.mockReset()
    updateConfig.mockReset()
    searchAccounts.mockReset()
    getStatus.mockReset()
    listLogs.mockReset()
    getGroups.mockReset()
    showError.mockReset()
    showSuccess.mockReset()
    testAPIKeys.mockReset()

    getConfig.mockResolvedValue(baseConfig())
    getStatus.mockResolvedValue(runtimeStatus())
    listLogs.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20, pages: 1 })
    getGroups.mockResolvedValue([])
    getProxies.mockResolvedValue([])
    updateConfig.mockImplementation(async (payload: UpdateContentModerationConfig) => ({
      ...baseConfig(),
      ...payload,
      model_filter: payload.model_filter ?? baseConfig().model_filter,
      api_key_configured: false,
      api_key_masked: '',
      api_key_count: 0,
      api_key_masks: [],
      api_key_statuses: [],
    }))
  })

  it.each(['openai', 'typesafe'] as const)('shows the selected draft engine keys while %s remains active', async (activeEngine) => {
    const openaiKey: ContentModerationAPIKeyStatus = {
      index: 1, key_hash: 'openai-hash', masked: '********oa01', status: 'frozen',
      failure_count: 1, success_count: 0, last_error: '', last_latency_ms: 100,
      last_http_status: 429, last_tested: false, configured: true,
    }
    const typesafeKey: ContentModerationAPIKeyStatus = { ...openaiKey, key_hash: 'typesafe-hash', masked: '********ts02', status: 'ok', failure_count: 0, success_count: 1, last_http_status: 200 }
    const profiles = {
      openai: { ...baseConfig(), engine: 'openai' as const, api_key_configured: true, api_key_count: 1, api_key_statuses: [openaiKey] },
      typesafe: { ...baseConfig(), engine: 'typesafe' as const, api_key_configured: true, api_key_count: 1, api_key_statuses: [typesafeKey] },
    }
    const otherEngine = activeEngine === 'openai' ? 'typesafe' : 'openai'
    getConfig.mockResolvedValue({ ...profiles[activeEngine], engine_configs: profiles })
    getStatus.mockResolvedValue({ ...runtimeStatus(), engine: activeEngine, api_key_statuses: profiles[activeEngine].api_key_statuses })
    const wrapper = mount(RiskControlView, { global: { stubs: { AppLayout: AppLayoutStub, BaseDialog: BaseDialogStub, Icon: true, Select: true, Toggle: true, Pagination: true, ModelWhitelistSelector: ModelWhitelistSelectorStub, ProxySelector: true } } })
    await flushPromises()
    await findButtonByText(wrapper, 'admin.riskControl.openSettings').trigger('click')
    const engine = () => wrapper.findComponent('[data-test="audit-engine-select"]')
    const keyPanel = () => wrapper.get('[data-test="audit-key-statuses"]')
    expect(keyPanel().text()).toContain(profiles[activeEngine].api_key_statuses[0].masked)
    engine().vm.$emit('update:modelValue', otherEngine)
    await flushPromises()
    expect(keyPanel().text()).toContain(profiles[otherEngine].api_key_statuses[0].masked)
    expect(keyPanel().text()).not.toContain(profiles[activeEngine].api_key_statuses[0].masked)
    expect(keyPanel().text()).toContain(otherEngine === 'openai' ? 'admin.riskControl.apiKeyStatusFrozen' : 'admin.riskControl.apiKeyStatusOk')
    await findButtonByText(wrapper, 'admin.riskControl.refreshStatus').trigger('click')
    await flushPromises()
    expect(keyPanel().text()).toContain(profiles[otherEngine].api_key_statuses[0].masked)
    expect(keyPanel().text()).not.toContain(profiles[activeEngine].api_key_statuses[0].masked)
    engine().vm.$emit('update:modelValue', activeEngine)
    await flushPromises()
    expect(keyPanel().text()).toContain(profiles[activeEngine].api_key_statuses[0].masked)
    expect(keyPanel().text()).not.toContain(profiles[otherEngine].api_key_statuses[0].masked)
    expect(updateConfig).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('renders image safety rejections as log-only hits, not audit errors', async () => {
    const row: ContentModerationLog = {
      engine_meta: null, id: 1, request_id: 'req-1', user_id: 100, user_email: 'u@example.com',
      api_key_id: 9, api_key_name: 'key', group_id: 7, group_name: 'img', endpoint: '/v1/images/generations',
      provider: 'openai', model: 'gpt-image-2', mode: 'risk_control_log_only', action: 'image_safety', flagged: true,
      highest_category: 'image_safety', highest_score: 1, matched_keyword: '', category_scores: {}, threshold_snapshot: {},
      input_excerpt: 'draw something', upstream_latency_ms: null,
      error: 'upstream_status=400\nYour request was rejected by the safety system.',
      violation_count: 0, auto_banned: false, email_sent: false, user_status: 'active', queue_delay_ms: null,
      created_at: '2026-11-27T00:00:00Z',
    }
    listLogs.mockResolvedValue({ items: [row], total: 1, page: 1, page_size: 20, pages: 1 })
    const wrapper = mount(RiskControlView, { global: { stubs: { AppLayout: AppLayoutStub, BaseDialog: BaseDialogStub, Icon: true, Select: true, Toggle: true, Pagination: true, ModelWhitelistSelector: ModelWhitelistSelectorStub, ProxySelector: true } } })
    await flushPromises()

    const badge = wrapper.findAll('span.rounded-md').find((el) => el.text() === 'admin.riskControl.action.imageSafety')
    expect(badge).toBeDefined()
    expect(badge!.classes()).toContain('bg-pink-100')
    expect(badge!.classes()).not.toContain('bg-amber-100')
  })

  it('renders claude_safeguard and openai_safety badges and shows both prompt and upstream detail in modal', async () => {
    const safeguardRow: ContentModerationLog = {
      engine_meta: null, id: 11, request_id: 'req-sg', user_id: 100, user_email: 'u@example.com',
      api_key_id: 9, api_key_name: 'key', group_id: 7, group_name: 'claude', endpoint: '/v1/messages',
      provider: 'anthropic', model: 'claude-opus-4-6', mode: 'post_upstream', action: 'claude_safeguard', flagged: true,
      highest_category: 'claude_safeguard:cyber', highest_score: 1, matched_keyword: '', category_scores: {}, threshold_snapshot: {},
      input_excerpt: 'audit https://target.example.com/api/login', upstream_latency_ms: null,
      error: 'This request triggered cyber-related safeguards.',
      violation_count: 1, auto_banned: false, email_sent: true, user_status: 'active', queue_delay_ms: null,
      created_at: '2026-12-19T00:00:00Z',
    }
    const oaiSafetyRow: ContentModerationLog = {
      ...safeguardRow,
      id: 12,
      request_id: 'req-oai',
      endpoint: '/v1/responses',
      provider: 'openai',
      model: 'gpt-5.4',
      mode: 'risk_control_log_only',
      action: 'openai_safety',
      highest_category: 'openai_safety:invalid_prompt',
      input_excerpt: 'flagged reasoning prompt',
      error: 'upstream_status=400 code=invalid_prompt\nYour prompt was flagged as potentially violating our usage policy.',
      violation_count: 0,
      email_sent: false,
    }
    listLogs.mockResolvedValue({ items: [safeguardRow, oaiSafetyRow], total: 2, page: 1, page_size: 20, pages: 1 })
    const wrapper = mount(RiskControlView, { global: { stubs: { AppLayout: AppLayoutStub, BaseDialog: BaseDialogStub, Icon: true, Select: true, Toggle: true, Pagination: true, ModelWhitelistSelector: ModelWhitelistSelectorStub, ProxySelector: true } } })
    await flushPromises()

    const sgBadge = wrapper.findAll('span.rounded-md').find((el) => el.text() === 'admin.riskControl.action.claudeSafeguard')
    expect(sgBadge).toBeDefined()
    expect(sgBadge!.classes()).toContain('bg-red-100')

    const oaiBadge = wrapper.findAll('span.rounded-md').find((el) => el.text() === 'admin.riskControl.action.openaiSafety')
    expect(oaiBadge).toBeDefined()
    expect(oaiBadge!.classes()).toContain('bg-pink-100')

    await findButtonByText(wrapper, 'audit https://target.example.com/api/login').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('audit https://target.example.com/api/login')
    expect(wrapper.get('[data-test="input-detail-upstream-error"]').text()).toContain('This request triggered cyber-related safeguards.')
    wrapper.unmount()
  })

  it('shows an empty key panel for an unconfigured draft engine', async () => {
    getStatus.mockResolvedValue({ ...runtimeStatus(), api_key_statuses: [{ masked: '********oa01', configured: true, status: 'ok' }] })
    const wrapper = mount(RiskControlView, { global: { stubs: { AppLayout: AppLayoutStub, BaseDialog: BaseDialogStub, Icon: true, Select: true, Toggle: true, Pagination: true, ModelWhitelistSelector: ModelWhitelistSelectorStub, ProxySelector: true } } })
    await flushPromises()
    await findButtonByText(wrapper, 'admin.riskControl.openSettings').trigger('click')
    wrapper.findComponent('[data-test="audit-engine-select"]').vm.$emit('update:modelValue', 'typesafe')
    await flushPromises()
    expect(wrapper.get('[data-test="audit-key-statuses"]').text()).toContain('admin.riskControl.apiKeyHealthEmpty')
    expect(wrapper.get('[data-test="audit-key-statuses"]').text()).not.toContain('********oa01')
    expect(updateConfig).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it.each([undefined, false, true])('saves auto ban safely when the server returns %s', async (enabled) => {
    getConfig.mockResolvedValue({ ...baseConfig(), auto_ban_enabled: enabled })
    const wrapper = mount(RiskControlView, { global: { stubs: { AppLayout: AppLayoutStub, BaseDialog: BaseDialogStub, Icon: true, Select: true, Toggle: true, Pagination: true, ModelWhitelistSelector: ModelWhitelistSelectorStub, ProxySelector: true } } })
    await flushPromises()
    await findButtonByText(wrapper, 'admin.riskControl.openSettings').trigger('click')
    await findButtonByText(wrapper, 'admin.riskControl.saveConfig').trigger('click')
    await flushPromises()
    expect(updateConfig).toHaveBeenCalledWith(expect.objectContaining({ auto_ban_enabled: enabled ?? false, ban_scope: 'api_key' }))
  })

  it('allows disabling multi-key escalation with zero', async () => {
    const wrapper = mount(RiskControlView, { global: { stubs: { AppLayout: AppLayoutStub, BaseDialog: BaseDialogStub, Icon: true, Select: true, Toggle: true, Pagination: true, ModelWhitelistSelector: ModelWhitelistSelectorStub, ProxySelector: true } } })
    await flushPromises()
    await findButtonByText(wrapper, 'admin.riskControl.openSettings').trigger('click')
    await findButtonByText(wrapper, 'admin.riskControl.tabs.response').trigger('click')
    const escalationInput = wrapper.findAll('input[type="number"]').find(input => input.element.parentElement?.textContent?.includes('multi_key_escalation_threshold'))
    expect(escalationInput).toBeDefined()
    expect(escalationInput!.attributes('min')).toBe('0')
    expect(wrapper.text()).toContain('admin.riskControl.multiKeyEscalationDisabledHint')
    await escalationInput!.setValue('0')
    await findButtonByText(wrapper, 'admin.riskControl.saveConfig').trigger('click')
    await flushPromises()
    expect(updateConfig).toHaveBeenCalledWith(expect.objectContaining({ multi_key_escalation_threshold: 0 }))
    wrapper.unmount()
  })

  it('defaults cooldown off and validates seconds before saving', async () => {
    const wrapper = mount(RiskControlView, { global: { stubs: { AppLayout: AppLayoutStub, BaseDialog: BaseDialogStub, Icon: true, Select: true, Toggle: true, Pagination: true, ModelWhitelistSelector: ModelWhitelistSelectorStub, ProxySelector: true } } })
    await flushPromises()
    await findButtonByText(wrapper, 'admin.riskControl.openSettings').trigger('click')
    await findButtonByText(wrapper, 'admin.riskControl.tabs.response').trigger('click')
    expect(wrapper.find('[data-test="cooldown-ttl"]').exists()).toBe(false)
    wrapper.findComponent('[data-test="cooldown-toggle"]').vm.$emit('update:modelValue', true)
    await flushPromises()
    const ttl = wrapper.get<HTMLInputElement>('[data-test="cooldown-ttl"]')
    expect(ttl.element.value).toBe('3600')
    for (const value of ['0', '86401', '1.5', '']) {
      await ttl.setValue(value)
      await findButtonByText(wrapper, 'admin.riskControl.saveConfig').trigger('click')
      expect(updateConfig).not.toHaveBeenCalled()
    }
    await ttl.setValue('600')
    await findButtonByText(wrapper, 'admin.riskControl.saveConfig').trigger('click')
    await flushPromises()
    expect(updateConfig).toHaveBeenCalledWith(expect.objectContaining({ session_cooldown_enabled: true, session_cooldown_ttl_seconds: 600 }))
    wrapper.unmount()
  })

  it('defaults email_on_auto_ban on when omitted and saves toggled false value', async () => {
    const wrapper = mount(RiskControlView, { global: { stubs: { AppLayout: AppLayoutStub, BaseDialog: BaseDialogStub, Icon: true, Select: true, Toggle: true, Pagination: true, ModelWhitelistSelector: ModelWhitelistSelectorStub, ProxySelector: true } } })
    await flushPromises()
    await findButtonByText(wrapper, 'admin.riskControl.openSettings').trigger('click')
    await findButtonByText(wrapper, 'admin.riskControl.tabs.response').trigger('click')
    const toggle = wrapper.findComponent('[data-test="email-on-auto-ban-toggle"]')
    expect(toggle.exists()).toBe(true)
    expect(toggle.props('modelValue')).toBe(true)
    toggle.vm.$emit('update:modelValue', false)
    await flushPromises()
    await findButtonByText(wrapper, 'admin.riskControl.saveConfig').trigger('click')
    await flushPromises()
    expect(updateConfig).toHaveBeenCalledWith(expect.objectContaining({ email_on_auto_ban: false }))
    wrapper.unmount()
  })

  it('preserves both engine drafts and saves thresholds independently', async () => {
    const wrapper = mount(RiskControlView, { global: { stubs: { AppLayout: AppLayoutStub, BaseDialog: BaseDialogStub, Icon: true, Select: true, Toggle: true, Pagination: true, ModelWhitelistSelector: ModelWhitelistSelectorStub, ProxySelector: true } } })
    await flushPromises()
    await findButtonByText(wrapper, 'admin.riskControl.openSettings').trigger('click')
    await wrapper.get('[data-test="audit-base-url"]').setValue('https://openai-edited.example')
    await findButtonByText(wrapper, 'admin.riskControl.tabs.riskThresholds').trigger('click')
    await wrapper.get('[data-test="risk-threshold-sexual"]').setValue('73')
    await findButtonByText(wrapper, 'admin.riskControl.tabs.basic').trigger('click')
    const engine = () => wrapper.findComponent('[data-test="audit-engine-select"]')
    engine().vm.$emit('update:modelValue', 'typesafe')
    await flushPromises()
    expect((wrapper.get('[data-test="audit-model"]').element as HTMLInputElement).value).toBe('jev-latest')
    await wrapper.get('[data-test="audit-base-url"]').setValue('https://typesafe-edited.example')
    await findButtonByText(wrapper, 'admin.riskControl.tabs.riskThresholds').trigger('click')
    expect((wrapper.get('[data-test="risk-threshold-sexual"]').element as HTMLInputElement).value).toBe('65')
    await wrapper.get('[data-test="risk-threshold-sexual"]').setValue('91')
    await findButtonByText(wrapper, 'admin.riskControl.tabs.basic').trigger('click')
    engine().vm.$emit('update:modelValue', 'openai')
    await flushPromises()
    expect((wrapper.get('[data-test="audit-base-url"]').element as HTMLInputElement).value).toBe('https://openai-edited.example')
    await findButtonByText(wrapper, 'admin.riskControl.saveConfig').trigger('click')
    await flushPromises()
    expect(updateConfig).toHaveBeenCalledWith(expect.objectContaining({ engine: 'openai', engine_configs: {
      openai: expect.objectContaining({ base_url: 'https://openai-edited.example', thresholds: expect.objectContaining({ sexual: 0.73 }) }),
      typesafe: expect.objectContaining({ base_url: 'https://typesafe-edited.example', thresholds: expect.objectContaining({ sexual: 0.91 }) }),
    } }))
    expect(showError).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('tests the draft engine without switching the active engine', async () => {
    testAPIKeys.mockResolvedValue({ items: [{ status: 'ok', configured: false }], image_count: 0 })
    const wrapper = mount(RiskControlView, { global: { stubs: { AppLayout: AppLayoutStub, BaseDialog: BaseDialogStub, Icon: true, Select: true, Toggle: true, Pagination: true, ModelWhitelistSelector: ModelWhitelistSelectorStub, ProxySelector: true } } })
    await flushPromises()
    await findButtonByText(wrapper, 'admin.riskControl.openSettings').trigger('click')
    wrapper.findComponent('[data-test="audit-engine-select"]').vm.$emit('update:modelValue', 'typesafe')
    await flushPromises()
    await wrapper.get('textarea[autocomplete="new-password"]').setValue('test-only-key')
    await findButtonByText(wrapper, 'admin.riskControl.testInputApiKeys').trigger('click')
    await flushPromises()
    expect(testAPIKeys).toHaveBeenCalledWith(expect.objectContaining({ engine: 'typesafe', api_keys: ['test-only-key'], model: 'jev-latest', thresholds: expect.objectContaining({ sexual: 0.65 }) }))
    expect(updateConfig).not.toHaveBeenCalled()
    expect(wrapper.get('[data-test="active-audit-engine"]').text()).not.toContain('TypeSafe AI')
    wrapper.unmount()
  })

  it.each(['openai', 'typesafe'] as const)('restores the shared defaults for %s without replacing saved thresholds on load', async (engine) => {
    getConfig.mockResolvedValue({ ...baseConfig(), engine, thresholds: { sexual: 0.8, harassment: 0.8 } })
    const wrapper = mount(RiskControlView, { global: { stubs: { AppLayout: AppLayoutStub, BaseDialog: BaseDialogStub, Icon: true, Select: true, Toggle: true, Pagination: true, ModelWhitelistSelector: ModelWhitelistSelectorStub, ProxySelector: true } } })
    await flushPromises()
    await findButtonByText(wrapper, 'admin.riskControl.openSettings').trigger('click')
    await findButtonByText(wrapper, 'admin.riskControl.tabs.riskThresholds').trigger('click')
    expect((wrapper.get('[data-test="risk-threshold-sexual"]').element as HTMLInputElement).value).toBe('80')
    await findButtonByText(wrapper, 'admin.riskControl.riskThresholdReset').trigger('click')
    const defaults = {
      harassment: 98, 'harassment/threatening': 90, hate: 65, 'hate/threatening': 65,
      illicit: 95, 'illicit/violent': 95, 'self-harm': 65, 'self-harm/intent': 85,
      'self-harm/instructions': 65, sexual: 65, 'sexual/minors': 65, violence: 95, 'violence/graphic': 95,
    }
    for (const [category, value] of Object.entries(defaults)) {
      expect((wrapper.get(`[data-test="risk-threshold-${category}"]`).element as HTMLInputElement).value).toBe(String(value))
    }
    if (engine === 'typesafe') expect(wrapper.text()).toContain('admin.riskControl.typeSafeThresholds')
    expect(updateConfig).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('saves the selected model filter mode and models', async () => {
    getConfig.mockResolvedValueOnce({
      ...baseConfig(),
      user_filter: { mode: 'include', user_ids: [12] },
      user_filter_users: [{ id: 12, email: 'audit@example.org', username: 'audit' }],
      excluded_user_ids: [34],
      excluded_users: [{ id: 34, email: 'skip@example.org', username: 'skip' }],
      ban_scope: 'api_key',
    })
    const wrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: true,
          Select: true,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
        },
      },
    })

    await flushPromises()

    await findButtonByText(wrapper, 'admin.riskControl.openSettings').trigger('click')
    await findButtonByText(wrapper, 'admin.riskControl.tabs.scope').trigger('click')
    await findButtonByText(wrapper, 'admin.riskControl.modelFilterInclude').trigger('click')
    await wrapper.get('[data-test="model-filter-input"]').setValue('gpt-5.5, gpt-5.4')
    expect(wrapper.text()).toContain('audit@example.org')
    expect(wrapper.text()).toContain('skip@example.org')
    await findButtonByText(wrapper, 'admin.riskControl.addRule').trigger('click')
    await wrapper.findAll('input[placeholder="admin.riskControl.ruleName"]')[1].setValue('second')
    await findButtonByText(wrapper, 'admin.riskControl.saveConfig').trigger('click')
    await flushPromises()

    expect(updateConfig).toHaveBeenCalledWith(expect.objectContaining({
      scope_rules: [
        expect.objectContaining({ user_filter: { mode: 'include', user_ids: [12] } }),
        expect.objectContaining({ name: 'second', user_filter: { mode: 'all', user_ids: [] } }),
      ],
      excluded_user_ids: [34],
      ban_scope: 'api_key',
      model_filter: {
        type: 'include',
        models: ['gpt-5.5', 'gpt-5.4'],
      },
    }))
    expect(showError).not.toHaveBeenCalled()
  })

  it('submits edited risk control thresholds when saving moderation config', async () => {
    const wrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: true,
          Select: true,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
        },
      },
    })

    await flushPromises()

    await findButtonByText(wrapper, 'admin.riskControl.openSettings').trigger('click')
    await findButtonByText(wrapper, 'admin.riskControl.tabs.riskThresholds').trigger('click')
    await wrapper.get('[data-test="risk-threshold-sexual"]').setValue('72')
    await wrapper.get('[data-test="risk-threshold-harassment"]').setValue('99')
    await findButtonByText(wrapper, 'admin.riskControl.saveConfig').trigger('click')
    await flushPromises()

    expect(updateConfig).toHaveBeenCalledWith(expect.objectContaining({
      thresholds: expect.objectContaining({
        sexual: 0.72,
        harassment: 0.99,
      }),
    }))
    expect(showError).not.toHaveBeenCalled()
  })

  it('describes worker runtime as async audit and pre-block record processing', async () => {
    getStatus.mockResolvedValue({
      ...runtimeStatus(),
      mode: 'observe',
      processed: 12,
      queue_length: 2,
    })

    const wrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: true,
          Select: true,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
        },
      },
    })

    await flushPromises()

    expect(wrapper.text()).toContain('admin.riskControl.workerStatusHint')
    expect(wrapper.text()).not.toContain('admin.riskControl.preBlockSyncStatus')
    expect(wrapper.text()).toContain('admin.riskControl.records')
    expect(wrapper.text()).toContain('12')
    expect(wrapper.text()).toContain('2 / 32,768')
  })

  it('shows pre-block synchronous moderation metrics separately from worker queue', async () => {
    getStatus.mockResolvedValue({
      ...runtimeStatus(),
      pre_block_active: 2,
      pre_block_checked: 128,
      pre_block_allowed: 120,
      pre_block_blocked: 8,
      pre_block_errors: 1,
      pre_block_avg_latency_ms: 86,
      pre_block_api_key_active: 2,
      pre_block_api_key_available_count: 2,
      pre_block_api_key_total_calls: 128,
      active_workers: 3,
      worker_count: 7,
      pre_block_api_key_loads: [
        {
          index: 0,
          key_hash: 'hash-one',
          masked: 'sk-...one',
          status: 'ok',
          active: 1,
          total: 72,
          success: 70,
          errors: 2,
          avg_latency_ms: 84,
          last_latency_ms: 80,
          last_http_status: 200,
        },
        {
          index: 1,
          key_hash: 'hash-two',
          masked: 'sk-...two',
          status: 'ok',
          active: 1,
          total: 56,
          success: 56,
          errors: 0,
          avg_latency_ms: 90,
          last_latency_ms: 92,
          last_http_status: 200,
        },
      ],
    })

    const wrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: true,
          Select: true,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
        },
      },
    })

    await flushPromises()

    expect(wrapper.text()).toContain('admin.riskControl.preBlockSyncStatus')
    expect(wrapper.text()).toContain('admin.riskControl.preBlockSyncHint')
    expect(wrapper.text()).not.toContain('admin.riskControl.workerStatus')
    expect(wrapper.text()).toContain('admin.riskControl.records')
    expect(wrapper.text()).toContain('128')
    expect(wrapper.text()).toContain('120')
    expect(wrapper.text()).toContain('8')
    expect(wrapper.text()).toContain('86 ms')
    expect(wrapper.text()).toContain('admin.riskControl.preBlockAPIKeyLoad')
    expect(wrapper.text()).toContain('sk-...one')
    expect(wrapper.text()).toContain('sk-...two')
    expect(wrapper.text()).toContain('72')
    expect(wrapper.text()).toContain('56')
    expect(wrapper.text()).toContain('同步并发 2 / 可用 Key 2，累计 128 次，worker：3 / 7')

    const runtimeCards = wrapper.get('[data-test="pre-block-runtime-cards"]')
    const syncCard = wrapper.get('[data-test="pre-block-sync-card"]')
    const apiKeyLoadCard = wrapper.get('[data-test="pre-block-api-key-load-card"]')

    expect(runtimeCards.classes()).toEqual(expect.arrayContaining([
      'grid',
      'grid-cols-1',
      'xl:grid-cols-[minmax(0,520px)_minmax(0,1fr)]',
    ]))
    expect(syncCard.element.parentElement).toBe(runtimeCards.element)
    expect(apiKeyLoadCard.element.parentElement).toBe(runtimeCards.element)
    expect(syncCard.classes()).toContain('card')
    expect(apiKeyLoadCard.classes()).toContain('card')
    expect(syncCard.get('h2').text()).toBe('admin.riskControl.preBlockSyncStatus')
    expect(syncCard.text()).toContain('admin.riskControl.preBlockSyncHint')
    expect(apiKeyLoadCard.get('h2').text()).toBe('admin.riskControl.preBlockAPIKeyLoad')
    expect(apiKeyLoadCard.text()).toContain('admin.riskControl.preBlockAPIKeyLoadHint')
    expect(wrapper.get('[data-test="pre-block-api-key-load-list"]').classes()).toEqual(expect.arrayContaining([
      'max-h-[280px]',
      'overflow-y-auto',
    ]))
  })

  it('loads and saves excluded_account_ids under scope settings', async () => {
    getConfig.mockResolvedValue({
      ...baseConfig(),
      all_groups: false,
      group_ids: [1, 2],
      excluded_account_ids: [101],
      excluded_accounts: [
        { id: 101, name: 'Anthropic-OAuth-1', platform: 'anthropic', type: 'oauth' },
      ],
    })
    searchAccounts.mockResolvedValue([
      { id: 101, name: 'Anthropic-OAuth-1', platform: 'anthropic', type: 'oauth' },
      { id: 202, name: 'OpenAI-APIKey-2', platform: 'openai', type: 'apikey' },
    ])
    updateConfig.mockImplementation(async (payload: UpdateContentModerationConfig) => ({
      ...baseConfig(),
      all_groups: payload.all_groups ?? false,
      group_ids: payload.group_ids ?? [],
      excluded_account_ids: payload.excluded_account_ids ?? [],
      excluded_accounts: [
        { id: 101, name: 'Anthropic-OAuth-1', platform: 'anthropic', type: 'oauth' },
        { id: 202, name: 'OpenAI-APIKey-2', platform: 'openai', type: 'apikey' },
      ],
    }))

    const wrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: true,
          Select: true,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
        },
      },
    })

    await flushPromises()
    expect(wrapper.get('[data-test="excluded-accounts-overview"]').text()).toContain('Anthropic-OAuth-1')

    await findButtonByText(wrapper, 'admin.riskControl.openSettings').trigger('click')
    await findButtonByText(wrapper, 'admin.riskControl.tabs.scope').trigger('click')

    const searchInput = wrapper.get('[data-test="excluded-account-search"]')
    await searchInput.trigger('focus')
    await flushPromises()

    expect(searchAccounts).toHaveBeenCalledWith({
      search: undefined,
      all_groups: false,
      group_ids: [1, 2],
      limit: 20,
    })

    await wrapper.get('[data-test="excluded-account-option-202"]').trigger('click')
    await findButtonByText(wrapper, 'admin.riskControl.saveConfig').trigger('click')
    await flushPromises()

    expect(updateConfig).toHaveBeenCalledWith(
      expect.objectContaining({
        all_groups: false,
        group_ids: [1, 2],
        scope_rules: [],
        excluded_account_ids: [101, 202],
      })
    )
    wrapper.unmount()
  })

  it('shows rule versions panel only when active engine is typesafe', async () => {
    const openaiWrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: true,
          Select: true,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
        },
      },
    })
    await flushPromises()
    expect(openaiWrapper.find('[data-test="rule-versions-panel"]').exists()).toBe(false)
    openaiWrapper.unmount()

    getConfig.mockResolvedValue({ ...baseConfig(), engine: 'typesafe' })
    getStatus.mockResolvedValue({ ...runtimeStatus(), engine: 'typesafe' })
    const typesafeWrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: true,
          Select: true,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
        },
      },
    })
    await flushPromises()
    expect(typesafeWrapper.find('[data-test="rule-versions-panel"]').exists()).toBe(true)
    typesafeWrapper.unmount()
  })

  it('keeps saved TypeSafe thresholds isolated when switching settings draft to OpenAI and canceling', async () => {
    const typeSafeConfig: ContentModerationConfig = {
      ...baseConfig(),
      engine: 'typesafe',
      thresholds: { harassment: 0.72, sexual: 0.65 },
      engine_configs: {
        openai: { ...baseConfig(), engine: 'openai', thresholds: { harassment: 0.99, sexual: 0.65 } },
        typesafe: { ...baseConfig(), engine: 'typesafe', thresholds: { harassment: 0.72, sexual: 0.65 } },
      },
    }
    getConfig.mockResolvedValue(typeSafeConfig)
    getStatus.mockResolvedValue({ ...runtimeStatus(), engine: 'typesafe' })

    const SelectStub = defineComponent({
      props: { modelValue: [String, Number, Boolean] },
      emits: ['update:modelValue'],
      setup(props, { emit, attrs }) {
        return () =>
          h('select', {
            ...attrs,
            value: props.modelValue,
            onChange: (e: Event) => emit('update:modelValue', (e.target as HTMLSelectElement).value),
          }, [
            h('option', { value: 'openai' }, 'OpenAI'),
            h('option', { value: 'typesafe' }, 'TypeSafe AI'),
          ])
      },
    })

    const wrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: true,
          Select: SelectStub,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
        },
      },
    })
    await flushPromises()

    const panel = wrapper.findComponent({ name: 'RiskControlRuleVersionsPanel' })
    expect(panel.props('thresholds').harassment).toBeCloseTo(0.72)

    await findButtonByText(wrapper, 'admin.riskControl.openSettings').trigger('click')
    await wrapper.get('[data-test="audit-engine-select"]').setValue('openai')
    await findButtonByText(wrapper, 'common.cancel').trigger('click')
    await flushPromises()

    expect(panel.props('thresholds').harassment).toBeCloseTo(0.72)
    wrapper.unmount()
  })

  it('defaults status query to today range and reloads ranged pre-block counters when range changes', async () => {
    getStatus
      .mockResolvedValueOnce({
        ...runtimeStatus(),
        pre_block_active: 3,
        pre_block_checked: 120,
        pre_block_allowed: 100,
        pre_block_blocked: 15,
        pre_block_errors: 5,
        pre_block_avg_latency_ms: 42,
        audit_api_calls: 45,
        audit_cache_hits: 75,
        audit_input_tokens: 1000,
        audit_output_tokens: 0,
        audit_cost_usd: 0.000042,
        stats_scope: 'range',
      })
      .mockResolvedValueOnce({
        ...runtimeStatus(),
        pre_block_active: 2,
        pre_block_checked: 850,
        pre_block_allowed: 800,
        pre_block_blocked: 40,
        pre_block_errors: 10,
        pre_block_avg_latency_ms: 68,
        audit_api_calls: 310,
        audit_cache_hits: 540,
        audit_input_tokens: 1_000_000,
        audit_output_tokens: 120,
        audit_cost_usd: 0.042,
        stats_scope: 'range',
      })

    const DateRangePickerStub = defineComponent({
      name: 'DateRangePicker',
      props: {
        startDate: { type: String, required: true },
        endDate: { type: String, required: true },
      },
      emits: ['update:startDate', 'update:endDate', 'change'],
      template: '<div data-test="status-date-range-picker">{{ startDate }}~{{ endDate }}</div>',
    })

    const wrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          DateRangePicker: DateRangePickerStub,
          Icon: true,
          Select: true,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
        },
      },
    })
    await flushPromises()

    // Initial load uses today's local [startOfDay, startOfNextDay) ISO bounds.
    expect(getStatus).toHaveBeenCalledTimes(1)
    const initialParams = getStatus.mock.calls[0][0] as { from?: string; to?: string }
    expect(initialParams.from).toBeTruthy()
    expect(initialParams.to).toBeTruthy()
    const now = new Date()
    const expectedStart = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 0, 0, 0, 0).toISOString()
    const expectedEnd = new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1, 0, 0, 0, 0).toISOString()
    expect(initialParams.from).toBe(expectedStart)
    expect(initialParams.to).toBe(expectedEnd)

    const gridTextInitial = wrapper.get('[data-test="pre-block-metric-grid"]').text()
    expect(gridTextInitial).toContain('120')
    expect(gridTextInitial).toContain('15')
    expect(gridTextInitial).toContain('5')
    expect(gridTextInitial).toContain('admin.riskControl.preBlockRealtimeBadge')

    const usageGridInitial = wrapper.get('[data-test="audit-usage-metric-grid"]').text()
    expect(usageGridInitial).toContain('45')
    expect(usageGridInitial).toContain('75')
    expect(usageGridInitial).toContain('1,000')
    expect(usageGridInitial).toContain('$0.000042')

    // Change range to a 7-day window and verify getStatus is re-called and UI updates.
    const picker = wrapper.findComponent(DateRangePickerStub)
    picker.vm.$emit('change', { startDate: '2026-12-01', endDate: '2026-12-07', preset: '7days' })
    await flushPromises()

    expect(getStatus).toHaveBeenCalledTimes(2)
    const secondParams = getStatus.mock.calls[1][0] as { from?: string; to?: string }
    expect(secondParams.from).toBe(new Date(2026, 11, 1, 0, 0, 0, 0).toISOString())
    expect(secondParams.to).toBe(new Date(2026, 11, 8, 0, 0, 0, 0).toISOString())

    const gridTextUpdated = wrapper.get('[data-test="pre-block-metric-grid"]').text()
    expect(gridTextUpdated).toContain('850')
    expect(gridTextUpdated).toContain('40')
    expect(gridTextUpdated).toContain('10')
    expect(gridTextUpdated).toContain('68 ms')

    const usageGridUpdated = wrapper.get('[data-test="audit-usage-metric-grid"]').text()
    expect(usageGridUpdated).toContain('310')
    expect(usageGridUpdated).toContain('540')
    expect(usageGridUpdated).toContain('1,000,120')
    expect(usageGridUpdated).toContain('$0.0420')
    wrapper.unmount()
  })

  it('displays per-log audit token and cost usage in input detail dialog when present', async () => {
    const row: ContentModerationLog = {
      engine_meta: {
        engine: 'typesafe',
        model: 'jev-1.13.0',
        rules_version: 'content-audit-13-zh-v1',
        skipped_images: 0,
        input_tokens: 250,
        output_tokens: 0,
        cost_usd: 0.0000105,
      },
      id: 42,
      request_id: 'req-42',
      user_id: 7,
      user_email: 'u@example.com',
      api_key_id: 3,
      api_key_name: 'key-1',
      group_id: 1,
      group_name: 'default',
      endpoint: '/v1/responses',
      provider: 'openai',
      model: 'gpt-5',
      mode: 'pre_block',
      action: 'block',
      flagged: true,
      highest_category: 'sexual',
      highest_score: 0.91,
      matched_keyword: '',
      category_scores: { sexual: 0.91 },
      threshold_snapshot: { sexual: 0.65 },
      input_excerpt: 'flagged excerpt',
      upstream_latency_ms: 88,
      error: '',
      violation_count: 1,
      auto_banned: false,
      email_sent: false,
      user_status: 'active',
      queue_delay_ms: null,
      created_at: '2026-12-19T00:00:00Z',
    }
    listLogs.mockResolvedValue({ items: [row], total: 1, page: 1, page_size: 20, pages: 1 })
    const wrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: true,
          Select: true,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
        },
      },
    })
    await flushPromises()

    await findButtonByText(wrapper, 'flagged excerpt').trigger('click')
    await flushPromises()

    const usageEl = wrapper.get('[data-test="audit-engine-usage"]')
    expect(usageEl.text()).toContain('admin.riskControl.auditUsageInputTokens')
    expect(usageEl.text()).toContain('admin.riskControl.auditUsageCost')
    wrapper.unmount()
  })

  it('disables drag handle when only one scope rule exists and enables it for multiple rules', async () => {
    const VueDraggableStub = defineComponent({
      name: 'VueDraggable',
      props: {
        modelValue: { type: Array, default: () => [] },
        disabled: { type: Boolean, default: false },
        handle: { type: String, default: '' },
      },
      emits: ['update:modelValue'],
      template: '<div data-test="scope-draggable" :data-disabled="String(disabled)" :data-handle="handle"><slot /></div>',
    })

    const mountView = () =>
      mount(RiskControlView, {
        global: {
          stubs: {
            AppLayout: AppLayoutStub,
            BaseDialog: BaseDialogStub,
            Icon: true,
            Select: true,
            Toggle: true,
            Pagination: true,
            ModelWhitelistSelector: ModelWhitelistSelectorStub,
            ProxySelector: true,
            VueDraggable: VueDraggableStub,
          },
        },
      })

    const singleWrapper = mountView()
    await flushPromises()
    await findButtonByText(singleWrapper, 'admin.riskControl.openSettings').trigger('click')
    await findButtonByText(singleWrapper, 'admin.riskControl.tabs.scope').trigger('click')

    expect(singleWrapper.findAll('[data-test="scope-rule-drag-handle"]')).toHaveLength(0)
    expect(singleWrapper.get('[data-test="scope-draggable"]').attributes('data-disabled')).toBe('true')
    expect(singleWrapper.get('[data-test="scope-draggable"]').attributes('data-handle')).toBe('.scope-rule-drag-handle')

    await findButtonByText(singleWrapper, 'admin.riskControl.addRule').trigger('click')
    expect(singleWrapper.findAll('[data-test="scope-rule-drag-handle"]')).toHaveLength(2)
    expect(singleWrapper.get('[data-test="scope-draggable"]').attributes('data-disabled')).toBe('false')
    singleWrapper.unmount()
  })

  it('submits reordered scope rules without local temporary keys and keeps rule fields intact', async () => {
    let capturedRules: Array<Record<string, unknown>> = []
    let emitReorder: ((value: Array<Record<string, unknown>>) => void) | null = null

    const VueDraggableStub = defineComponent({
      name: 'VueDraggable',
      props: {
        modelValue: { type: Array, default: () => [] },
        disabled: { type: Boolean, default: false },
        handle: { type: String, default: '' },
        ghostClass: { type: String, default: '' },
      },
      emits: ['update:modelValue'],
      setup(props, { emit, slots }) {
        emitReorder = (next) => emit('update:modelValue', next)
        return () => {
          capturedRules = props.modelValue as Array<Record<string, unknown>>
          return h(
            'div',
            {
              'data-test': 'scope-draggable',
              'data-handle': props.handle,
              'data-disabled': String(props.disabled),
              'data-ghost-class': props.ghostClass,
            },
            slots.default?.()
          )
        }
      },
    })

    getGroups.mockResolvedValue([
      { id: 1, name: 'group-a', platform: 'openai' },
      { id: 2, name: 'group-b', platform: 'anthropic' },
    ])
    getConfig.mockResolvedValue({
      ...baseConfig(),
      scope_rules: [
        {
          name: 'first-rule',
          all_groups: false,
          group_ids: [1],
          model_filter: { type: 'include', models: ['gpt-5'] },
          user_filter: { mode: 'include', user_ids: [12] },
        },
        {
          name: 'second-rule',
          all_groups: false,
          group_ids: [2],
          model_filter: { type: 'exclude', models: ['claude-3'] },
          user_filter: { mode: 'exclude', user_ids: [34] },
        },
      ],
      scope_rule_users: [
        { id: 12, email: 'first@example.org', username: 'first' },
        { id: 34, email: 'second@example.org', username: 'second' },
      ],
    })

    const wrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: true,
          Select: true,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
          VueDraggable: VueDraggableStub,
        },
      },
    })

    await flushPromises()
    await findButtonByText(wrapper, 'admin.riskControl.openSettings').trigger('click')
    await findButtonByText(wrapper, 'admin.riskControl.tabs.scope').trigger('click')

    // 确认 VueDraggable 属性透传、非 button 拖拽手柄以及每条规则拥有独立稳定的本地 key
    expect(wrapper.get('[data-test="scope-draggable"]').attributes('data-ghost-class')).toBe('opacity-60')
    expect(wrapper.get('[data-test="scope-draggable"]').attributes('data-handle')).toBe('.scope-rule-drag-handle')
    expect(wrapper.get('[data-test="scope-rule-drag-handle"]').element.tagName).not.toBe('BUTTON')
    expect(capturedRules).toHaveLength(2)
    expect(capturedRules[0].key).not.toBe(capturedRules[1].key)
    const cardsBefore = wrapper.findAll('[data-test="scope-rule-card"]').map((card) => card.element)
    expect(cardsBefore).toHaveLength(2)
    const searchInputs = wrapper.findAll('[data-test="scope-rule-card"] input[type="search"]')
    expect(searchInputs).toHaveLength(2)
    await searchInputs[0].setValue('group-a')
    await searchInputs[1].setValue('group-b')

    const originalFirstKey = capturedRules[0].key
    const originalSecondKey = capturedRules[1].key
    expect(emitReorder).not.toBeNull()
    emitReorder!([capturedRules[1], capturedRules[0]])
    await flushPromises()

    expect(capturedRules[0].key).toBe(originalSecondKey)
    expect(capturedRules[1].key).toBe(originalFirstKey)
    const cardsAfter = wrapper.findAll('[data-test="scope-rule-card"]').map((card) => card.element)
    expect(cardsAfter[0]).toBe(cardsBefore[1])
    expect(cardsAfter[1]).toBe(cardsBefore[0])
    const reorderedNameInputs = wrapper.findAll<HTMLInputElement>('input[placeholder="admin.riskControl.ruleName"]')
    expect(reorderedNameInputs.map((el) => el.element.value)).toEqual(['second-rule', 'first-rule'])
    const reorderedSearchInputs = wrapper.findAll<HTMLInputElement>('[data-test="scope-rule-card"] input[type="search"]')
    expect(reorderedSearchInputs.map((el) => el.element.value)).toEqual(['group-b', 'group-a'])

    // 仅调整顺序后直接保存，应提交新顺序并剥离临时字段
    await findButtonByText(wrapper, 'admin.riskControl.saveConfig').trigger('click')
    await flushPromises()

    expect(updateConfig).toHaveBeenCalledTimes(1)
    const payload = updateConfig.mock.calls[0][0] as UpdateContentModerationConfig
    expect(payload.scope_rules).toEqual([
      {
        name: 'second-rule',
        all_groups: false,
        group_ids: [2],
        model_filter: { type: 'exclude', models: ['claude-3'] },
        user_filter: { mode: 'exclude', user_ids: [34] },
      },
      {
        name: 'first-rule',
        all_groups: false,
        group_ids: [1],
        model_filter: { type: 'include', models: ['gpt-5'] },
        user_filter: { mode: 'include', user_ids: [12] },
      },
    ])
    for (const rule of payload.scope_rules ?? []) {
      expect('key' in rule).toBe(false)
      expect('groupSearch' in rule).toBe(false)
    }
    expect(payload.all_groups).toBe(false)
    expect(payload.group_ids).toEqual([2])
    expect(payload.model_filter).toEqual({ type: 'exclude', models: ['claude-3'] })
    expect(payload.user_filter).toEqual({ mode: 'exclude', user_ids: [34] })

    // 重排后删除首条规则，应删除移动后的 second-rule
    await findButtonByText(wrapper, 'admin.riskControl.openSettings').trigger('click')
    await findButtonByText(wrapper, 'admin.riskControl.tabs.scope').trigger('click')
    const deleteButtons = wrapper.findAll('button[aria-label="common.delete"]')
    await deleteButtons[0].trigger('click')
    await flushPromises()

    const remainingNameInputs = wrapper.findAll<HTMLInputElement>('input[placeholder="admin.riskControl.ruleName"]')
    expect(remainingNameInputs.map((el) => el.element.value)).toEqual(['first-rule'])
    expect(wrapper.findAll('[data-test="scope-rule-drag-handle"]')).toHaveLength(0)
    wrapper.unmount()
  })
})
