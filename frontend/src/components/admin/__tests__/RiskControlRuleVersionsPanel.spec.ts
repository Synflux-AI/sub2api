import { beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, h } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'

import RiskControlRuleVersionsPanel from '../RiskControlRuleVersionsPanel.vue'
import type { ContentModerationRuleVersion } from '@/api/admin/riskControl'

const {
  listRuleVersions,
  createRuleVersion,
  activateRuleVersion,
  testAPIKeys,
  clearFlaggedHashes,
  showError,
  showSuccess,
} = vi.hoisted(() => ({
  listRuleVersions: vi.fn(),
  createRuleVersion: vi.fn(),
  activateRuleVersion: vi.fn(),
  testAPIKeys: vi.fn(),
  clearFlaggedHashes: vi.fn(),
  showError: vi.fn(),
  showSuccess: vi.fn(),
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    riskControl: {
      listRuleVersions,
      createRuleVersion,
      activateRuleVersion,
      testAPIKeys,
      clearFlaggedHashes,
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
      t: (key: string, params?: Record<string, string | number>) =>
        params ? `${key}:${JSON.stringify(params)}` : key,
    }),
  }
})

const BaseDialogStub = defineComponent({
  props: { show: Boolean, title: String },
  emits: ['close'],
  setup(props, { slots }) {
    return () =>
      props.show
        ? h('div', { 'data-test': 'confirm-dialog' }, [slots.default?.(), slots.footer?.()])
        : null
  },
})

const CATEGORIES = [
  'harassment',
  'harassment/threatening',
  'hate',
  'hate/threatening',
  'illicit',
  'illicit/violent',
  'self-harm',
  'self-harm/intent',
  'self-harm/instructions',
  'sexual',
  'sexual/minors',
  'violence',
  'violence/graphic',
]

function makeRules(suffix: string): Record<string, string> {
  return Object.fromEntries(CATEGORIES.map((c) => [c, `${c} rule ${suffix}`]))
}

function makeVersions(): ContentModerationRuleVersion[] {
  return [
    {
      id: 2,
      engine: 'typesafe',
      version_code: 'v2',
      common_prefix: 'prefix v2',
      rules: makeRules('v2'),
      note: 'custom v2',
      created_by: 'admin@example.com',
      is_active: true,
      is_builtin: false,
      created_at: '2026-12-18T10:00:00Z',
    },
    {
      id: 0,
      engine: 'typesafe',
      version_code: 'content-audit-13-zh-v1',
      common_prefix: 'prefix builtin',
      rules: makeRules('v1'),
      note: '',
      created_by: '',
      is_active: false,
      is_builtin: true,
      created_at: null,
    },
  ]
}

function mountPanel() {
  return mount(RiskControlRuleVersionsPanel, {
    props: {
      thresholds: Object.fromEntries(CATEGORIES.map((c) => [c, 0.8])),
    },
    global: {
      stubs: {
        BaseDialog: BaseDialogStub,
        Icon: true,
      },
    },
  })
}

describe('RiskControlRuleVersionsPanel', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    listRuleVersions.mockResolvedValue({
      engine: 'typesafe',
      active_version: 'v2',
      builtin_version: 'content-audit-13-zh-v1',
      versions: makeVersions(),
    })
  })

  it('starts collapsed showing active version and expands on click', async () => {
    const wrapper = mountPanel()
    await flushPromises()

    expect(wrapper.get('[data-test="active-rule-version"]').text()).toBe('v2')
    expect(wrapper.find('[data-test="rule-tab-editor"]').exists()).toBe(false)

    await wrapper.get('[data-test="toggle-rule-versions-btn"]').trigger('click')
    expect(wrapper.find('[data-test="rule-tab-editor"]').exists()).toBe(true)
    expect((wrapper.get('[data-test="rule-common-prefix"]').element as HTMLTextAreaElement).value).toBe('prefix v2')
  })

  it('publishes a new rule version and emits hashes-cleared when requested', async () => {
    createRuleVersion.mockResolvedValue({
      version: { ...makeVersions()[0], id: 3, version_code: 'v3' },
      active_version: 'v3',
      cleared_flagged_hashes: 5,
    })

    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.get('[data-test="toggle-rule-versions-btn"]').trigger('click')

    await wrapper.get('[data-test="rule-version-code"]').setValue('v3')
    await wrapper.get('[data-test="rule-version-note"]').setValue('relax harassment')
    await wrapper.get('[data-test="rule-input-harassment"]').setValue('updated harassment rule')
    await wrapper.get('[data-test="rule-clear-hashes-checkbox"]').setValue(true)

    await wrapper.get('[data-test="publish-rule-version-btn"]').trigger('click')
    await flushPromises()

    expect(createRuleVersion).toHaveBeenCalledWith(
      expect.objectContaining({
        engine: 'typesafe',
        version_code: 'v3',
        note: 'relax harassment',
        activate: true,
        clear_flagged_hashes: true,
        common_prefix: 'prefix v2',
        rules: expect.objectContaining({ harassment: 'updated harassment rule' }),
      })
    )
    expect(wrapper.emitted('hashes-cleared')).toHaveLength(1)
  })

  it('shows recovery alert when publish fails with clear_flagged_hashes and allows manual hash clear', async () => {
    createRuleVersion.mockRejectedValue(new Error('cache clear failed'))
    clearFlaggedHashes.mockResolvedValue({ deleted: 7 })

    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.get('[data-test="toggle-rule-versions-btn"]').trigger('click')
    await wrapper.get('[data-test="rule-clear-hashes-checkbox"]').setValue(true)
    await wrapper.get('[data-test="publish-rule-version-btn"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-test="cache-clear-recovery-alert"]').exists()).toBe(true)

    await wrapper.get('[data-test="manual-clear-hashes-btn"]').trigger('click')
    await flushPromises()

    expect(clearFlaggedHashes).toHaveBeenCalledTimes(1)
    expect(wrapper.find('[data-test="cache-clear-recovery-alert"]').exists()).toBe(false)
    expect(wrapper.emitted('hashes-cleared')).toHaveLength(1)
  })

  it('runs dry-run compare with rule_override and compare_with_active and renders side-by-side scores', async () => {
    testAPIKeys.mockResolvedValue({
      items: [],
      image_count: 0,
      active_result: {
        rules_version: 'v2',
        flagged: true,
        highest_category: 'harassment',
        highest_score: 0.92,
        composite_score: 0.92,
        category_scores: { harassment: 0.92 },
        thresholds: { harassment: 0.8 },
      },
      audit_result: {
        rules_version: 'draft',
        flagged: false,
        highest_category: 'harassment',
        highest_score: 0.35,
        composite_score: 0.35,
        category_scores: { harassment: 0.35 },
        thresholds: { harassment: 0.8 },
      },
    })

    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.get('[data-test="toggle-rule-versions-btn"]').trigger('click')
    await wrapper.get('[data-test="dry-run-prompt"]').setValue('sample audit text')
    await wrapper.get('[data-test="dry-run-compare-btn"]').trigger('click')
    await flushPromises()

    expect(testAPIKeys).toHaveBeenCalledWith(
      expect.objectContaining({
        engine: 'typesafe',
        prompt: 'sample audit text',
        compare_with_active: true,
        rule_override: expect.objectContaining({ common_prefix: 'prefix v2' }),
      })
    )
    const resultEl = wrapper.get('[data-test="dry-run-result"]')
    expect(resultEl.text()).toContain('92.0%')
    expect(resultEl.text()).toContain('35.0%')
    expect(resultEl.text()).toContain('admin.riskControl.ruleVersions.dryRunRemovedHit')
  })

  it('supports diff, load as draft, and requires secondary confirmation before activating a version', async () => {
    activateRuleVersion.mockResolvedValue({
      version: makeVersions()[1],
      active_version: 'content-audit-13-zh-v1',
      cleared_flagged_hashes: 2,
    })

    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.get('[data-test="toggle-rule-versions-btn"]').trigger('click')
    await wrapper.get('[data-test="rule-tab-history"]').trigger('click')

    // Diff against active version
    await wrapper.get('[data-test="diff-btn-content-audit-13-zh-v1"]').trigger('click')
    expect(wrapper.get('[data-test="rule-diff-panel"]').text()).toContain('prefix builtin')

    // Clicking activate opens confirmation dialog without calling API immediately
    await wrapper.get('[data-test="activate-btn-content-audit-13-zh-v1"]').trigger('click')
    expect(activateRuleVersion).not.toHaveBeenCalled()
    expect(wrapper.find('[data-test="confirm-dialog"]').exists()).toBe(true)

    await wrapper.get('[data-test="confirm-clear-hashes-checkbox"]').setValue(true)
    await wrapper.get('[data-test="confirm-activate-btn"]').trigger('click')
    await flushPromises()

    expect(activateRuleVersion).toHaveBeenCalledWith('content-audit-13-zh-v1', {
      engine: 'typesafe',
      clear_flagged_hashes: true,
    })
    expect(wrapper.emitted('hashes-cleared')).toHaveLength(1)

    // Load historical version as draft
    await wrapper.get('[data-test="load-draft-btn-content-audit-13-zh-v1"]').trigger('click')
    expect((wrapper.get('[data-test="rule-common-prefix"]').element as HTMLTextAreaElement).value).toBe('prefix builtin')
  })

  it('reports dry-run error when HTTP 200 returns missing audit/active result', async () => {
    testAPIKeys.mockResolvedValue({
      items: [{ index: 0, key_hash: 'k1', masked: 'sk-***', status: 'error', last_error: 'upstream 401 unauthorized' }],
      image_count: 0,
    })

    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.get('[data-test="toggle-rule-versions-btn"]').trigger('click')
    await wrapper.get('[data-test="dry-run-prompt"]').setValue('sample text')
    await wrapper.get('[data-test="dry-run-compare-btn"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-test="dry-run-result"]').exists()).toBe(false)
    expect(wrapper.get('[data-test="dry-run-error"]').text()).toContain('upstream 401 unauthorized')
    expect(showError).toHaveBeenCalledWith('upstream 401 unauthorized')
  })

  it('rejects reserved version codes "draft" and fallback builtin baseline even before versions finish loading', async () => {
    listRuleVersions.mockReturnValue(new Promise(() => {}))

    const wrapper = mountPanel()
    await wrapper.get('[data-test="toggle-rule-versions-btn"]').trigger('click')
    await wrapper.get('[data-test="rule-common-prefix"]').setValue('prefix')
    for (const cat of CATEGORIES) {
      await wrapper.get(`[data-test="rule-input-${cat}"]`).setValue(`rule ${cat}`)
    }

    const publishBtn = wrapper.get('[data-test="publish-rule-version-btn"]')
    await wrapper.get('[data-test="rule-version-code"]').setValue('draft')
    expect((publishBtn.element as HTMLButtonElement).disabled).toBe(true)

    await wrapper.get('[data-test="rule-version-code"]').setValue('content-audit-13-zh-v1')
    expect((publishBtn.element as HTMLButtonElement).disabled).toBe(true)

    await wrapper.get('[data-test="rule-version-code"]').setValue('v2')
    expect((publishBtn.element as HTMLButtonElement).disabled).toBe(false)
  })

  it('closes confirm dialog on activate cache-clear failure so recovery alert is visible', async () => {
    activateRuleVersion.mockRejectedValue(new Error('cache clear timeout'))

    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.get('[data-test="toggle-rule-versions-btn"]').trigger('click')
    await wrapper.get('[data-test="rule-tab-history"]').trigger('click')

    await wrapper.get('[data-test="activate-btn-content-audit-13-zh-v1"]').trigger('click')
    expect(wrapper.find('[data-test="confirm-dialog"]').exists()).toBe(true)

    await wrapper.get('[data-test="confirm-clear-hashes-checkbox"]').setValue(true)
    await wrapper.get('[data-test="confirm-activate-btn"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-test="confirm-dialog"]').exists()).toBe(false)
    expect(wrapper.find('[data-test="cache-clear-recovery-alert"]').exists()).toBe(true)
  })

  it('supports high-risk 5 preset, optional common_prefix, preserving disabled rule text, and min-1 guard', async () => {
    createRuleVersion.mockResolvedValue({
      version: { ...makeVersions()[0], id: 4, version_code: 'v4', common_prefix: '', enabled_categories: ['illicit', 'illicit/violent', 'self-harm/instructions', 'sexual/minors', 'violence/graphic'] },
      active_version: 'v4',
      cleared_flagged_hashes: 0,
    })

    const wrapper = mountPanel()
    await flushPromises()
    expect(wrapper.get('[data-test="active-rule-enabled-count"]').text()).toContain('13/13')

    await wrapper.get('[data-test="toggle-rule-versions-btn"]').trigger('click')
    await wrapper.get('[data-test="rule-input-harassment"]').setValue('custom harassment kept')
    await wrapper.get('[data-test="rule-common-prefix"]').setValue('')

    // Switch to High-risk 5 preset
    await wrapper.get('[data-test="preset-high-risk-5-btn"]').trigger('click')
    expect(wrapper.get('[data-test="enabled-categories-count"]').text()).toContain('"enabled":5')
    expect(wrapper.find('[data-test="rule-input-harassment"]').exists()).toBe(false)
    expect(wrapper.find('[data-test="rule-input-sexual/minors"]').exists()).toBe(true)

    // Publish with empty common_prefix and 5 enabled categories succeeds
    const publishBtn = wrapper.get('[data-test="publish-rule-version-btn"]')
    expect((publishBtn.element as HTMLButtonElement).disabled).toBe(false)
    await publishBtn.trigger('click')
    await flushPromises()

    expect(createRuleVersion).toHaveBeenCalledWith(
      expect.objectContaining({
        common_prefix: '',
        enabled_categories: ['illicit', 'illicit/violent', 'self-harm/instructions', 'sexual/minors', 'violence/graphic'],
        rules: expect.objectContaining({ harassment: 'custom harassment kept' }),
      })
    )

    // Re-enabling All 13 restores harassment textarea with preserved text
    await wrapper.get('[data-test="preset-all-13-btn"]').trigger('click')
    expect(wrapper.get('[data-test="enabled-categories-count"]').text()).toContain('"enabled":13')
    expect((wrapper.get('[data-test="rule-input-harassment"]').element as HTMLTextAreaElement).value).toBe('harassment rule v2')

    // Disabling down to 1 locks the last remaining toggle
    for (const cat of CATEGORIES.slice(1)) {
      await wrapper.get(`[data-test="rule-toggle-${cat}"]`).setValue(false)
    }
    expect(wrapper.get('[data-test="enabled-categories-count"]').text()).toContain('"enabled":1')
    expect((wrapper.get('[data-test="rule-toggle-harassment"]').element as HTMLInputElement).disabled).toBe(true)
  })

  it('shows disabled dimensions, token savings in dry-run, and dimension counts + toggle diff in history', async () => {
    const highRisk5 = ['illicit', 'illicit/violent', 'self-harm/instructions', 'sexual/minors', 'violence/graphic']
    listRuleVersions.mockResolvedValue({
      engine: 'typesafe',
      active_version: 'v2',
      builtin_version: 'content-audit-13-zh-v1',
      versions: [
        { ...makeVersions()[0], enabled_categories: highRisk5 },
        { ...makeVersions()[1], enabled_categories: [...CATEGORIES] },
      ],
    })
    testAPIKeys.mockResolvedValue({
      items: [],
      image_count: 0,
      active_result: {
        rules_version: 'content-audit-13-zh-v1',
        enabled_categories: [...CATEGORIES],
        input_tokens: 1380,
        flagged: false,
        highest_category: 'illicit',
        highest_score: 0.2,
        composite_score: 0.2,
        category_scores: Object.fromEntries(CATEGORIES.map((c) => [c, 0.2])),
        thresholds: Object.fromEntries(CATEGORIES.map((c) => [c, 0.8])),
      },
      audit_result: {
        rules_version: 'draft',
        enabled_categories: highRisk5,
        input_tokens: 290,
        flagged: false,
        highest_category: 'illicit',
        highest_score: 0.2,
        composite_score: 0.2,
        category_scores: Object.fromEntries(highRisk5.map((c) => [c, 0.2])),
        thresholds: Object.fromEntries(CATEGORIES.map((c) => [c, 0.8])),
      },
    })

    const wrapper = mountPanel()
    await flushPromises()

    expect(wrapper.get('[data-test="active-rule-enabled-count"]').text()).toContain('5/13')

    await wrapper.get('[data-test="toggle-rule-versions-btn"]').trigger('click')
    await wrapper.get('[data-test="dry-run-prompt"]').setValue('token compare sample')
    await wrapper.get('[data-test="dry-run-compare-btn"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-test="dry-run-tokens-summary"]').text()).toContain('1,380 → 290 tokens (-79%)')
    expect(wrapper.get('[data-test="dry-run-result"]').text()).toContain('admin.riskControl.ruleVersions.dryRunDisabled')

    // History tab shows 5/13 vs 13/13 and Diff highlights enabled/disabled changes
    await wrapper.get('[data-test="rule-tab-history"]').trigger('click')
    expect(wrapper.get('[data-test="version-dims-v2"]').text()).toBe('5/13')
    expect(wrapper.get('[data-test="version-dims-content-audit-13-zh-v1"]').text()).toBe('13/13')

    await wrapper.get('[data-test="diff-btn-content-audit-13-zh-v1"]').trigger('click')
    expect(wrapper.get('[data-test="rule-diff-panel"]').text()).toContain('admin.riskControl.ruleVersions.diffDimEnabled')
  })
})
