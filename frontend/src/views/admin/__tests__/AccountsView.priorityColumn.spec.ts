import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

import AccountsView from '../AccountsView.vue'
import { getClaudeResetCredits } from '@/api/admin/claudeResetCredits'

vi.mock('@/api/admin/claudeResetCredits', () => ({ getClaudeResetCredits: vi.fn() }))

const { listAccounts } = vi.hoisted(() => ({
  listAccounts: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      list: listAccounts,
      listWithEtag: vi.fn(),
      getBatchTodayStats: vi.fn().mockResolvedValue({ stats: {} }),
      getUpstreamBillingProbeSettings: vi.fn().mockResolvedValue({ enabled: true, interval_minutes: 30 }),
      delete: vi.fn(),
      batchClearError: vi.fn(),
      batchRefresh: vi.fn(),
      toggleSchedulable: vi.fn()
    },
    proxies: { getAllWithCount: vi.fn().mockResolvedValue([]) },
    groups: { getAll: vi.fn().mockResolvedValue([]) }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn(), showInfo: vi.fn() })
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ token: 'test-token', isSimpleMode: false })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key })
  }
})

const DataTableStub = {
  props: ['columns'],
  emits: ['sort'],
  template: `
    <div data-test="data-table">
      <span v-for="column in columns" :key="column.key" :data-column="column.key">
        {{ column.sortable ? 'sortable' : 'fixed' }}
      </span>
      <button data-test="sort-priority" @click="$emit('sort', 'priority', 'desc')" />
    </div>
  `
}

function mountView(realTable = false) {
  return mount(AccountsView, {
    global: {
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: {
          template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>'
        },
        DataTable: realTable ? false : DataTableStub,
        AccountTableActions: { template: '<div><slot name="after" /></div>' },
        AccountTableFilters: true,
        AccountBulkActionsBar: true,
        Pagination: true,
        ConfirmDialog: true,
        AccountActionMenu: true,
        ImportDataModal: true,
        ReAuthAccountModal: true,
        AccountTestModal: true,
        AccountStatsModal: true,
        ScheduledTestsPanel: true,
        SyncFromCrsModal: true,
        TempUnschedStatusModal: true,
        ErrorPassthroughRulesModal: true,
        TLSFingerprintProfilesModal: true,
        CreateAccountModal: true,
        EditAccountModal: true,
        BulkEditAccountModal: true,
        PlatformTypeBadge: true,
        AccountCapacityCell: true,
        AccountStatusIndicator: true,
        AccountTodayStatsCell: true,
        AccountGroupsCell: true,
        AccountUsageCell: true,
        HelpTooltip: true,
        Icon: true,
        Teleport: true
      }
    }
  })
}

describe('admin AccountsView priority column preferences', () => {
  beforeEach(() => {
    localStorage.clear()
    listAccounts.mockReset().mockResolvedValue({
      items: [],
      total: 0,
      page: 1,
      page_size: 20,
      pages: 0
    })
  })

  it('shows filtered reset counts and queries Claude totals only on click without expanding', async () => {
    const rows = [
      { available_count: 2, credits: [{ expires_at: '2000-01-01' }, { expires_at: '2099-01-01' }] },
      { available_count: 0 },
      { available_count: 1, credits: [{ expires_at: '2000-01-01' }, { expires_at: 'invalid' }] },
      undefined
    ].map((snapshot, index) => ({
      id: index + 1, name: 'Demo', status: 'active', platform: 'openai', type: 'oauth',
      extra: { codex_reset_credit_snapshot: snapshot }
    }))
    listAccounts.mockResolvedValue({
      items: [...rows, { ...rows[0], id: 5, platform: 'anthropic' }], total: 5, page: 1, page_size: 20, pages: 1
    })
    const wrapper = mountView(true)
    await flushPromises()
    await wrapper.get('[data-testid="compact-list"]').trigger('click')
    const counts = wrapper.findAll('[data-account] [data-column="reset_count"]')
    expect(counts.map(cell => cell.text())).toEqual(['1', '0', '—', '—', 'admin.accounts.mobile.queryResets'])
    expect(getClaudeResetCredits).not.toHaveBeenCalled()
    const query = wrapper.get('[data-account="5"] [data-column="reset_count"] button')
    vi.mocked(getClaudeResetCredits).mockRejectedValueOnce(new Error('offline')).mockResolvedValueOnce({
      eligible: true, available_count: 0, fetched_at: '2026-01-01',
      credits: [1, 2].map(resets_left => ({ resets_left, label: '', clears: [], percent_used: {}, blocking: [], use_requires_limit: true, redeemable: false }))
    })
    await query.trigger('click')
    await flushPromises()
    expect(query.text()).toBe('admin.accounts.mobile.resetFailed')
    await query.trigger('click')
    await flushPromises()
    expect(getClaudeResetCredits).toHaveBeenCalledWith(5)
    expect(query.text()).toBe('3')
    expect(wrapper.find('.details').exists()).toBe(false)
    wrapper.unmount()
  })

  it('keeps the full compact name as the details button without a row icon', async () => {
    const name = 'ExampleAccount'.repeat(6)
    listAccounts.mockResolvedValue({
      items: [{ id: 1, name, status: 'active', platform: 'openai', type: 'apikey' }],
      total: 1, page: 1, page_size: 20, pages: 1
    })
    const wrapper = mountView(true)
    await flushPromises()
    await wrapper.get('[data-testid="compact-list"]').trigger('click')
    const button = wrapper.get('[data-account] [data-column="name"] button')
    expect(button.text()).toBe(name)
    expect(button.find('icon-stub, .truncate').exists()).toBe(false)
    await button.trigger('click')
    expect(button.attributes('aria-expanded')).toBe('true')
    expect(wrapper.find('.details').exists()).toBe(true)
    await button.trigger('click')
    expect(button.attributes('aria-expanded')).toBe('false')
    expect(wrapper.find('.details').exists()).toBe(false)
    wrapper.unmount()
  })

  it('keeps selection and server sorting when switching desktop layouts', async () => {
    listAccounts.mockResolvedValue({
      items: [{ id: 1, name: 'Demo', status: 'active', priority: 1, platform: 'openai', type: 'apikey' }],
      total: 1, page: 1, page_size: 20, pages: 1
    })
    const wrapper = mountView(true)
    await flushPromises()
    const toggle = wrapper.get('[data-testid="compact-list"]')
    await wrapper.get('tbody input[type="checkbox"]').setValue(true)
    await toggle.trigger('click')
    expect(listAccounts).toHaveBeenCalledTimes(1)
    expect(wrapper.get<HTMLInputElement>('[data-account] input').element.checked).toBe(true)
    expect(wrapper.find('[data-column="five_hour"] .sort').exists()).toBe(true)
    expect(wrapper.findAll('.sort icon-stub')).toHaveLength(1)
    expect(wrapper.get('[data-column="name"] .sort icon-stub').attributes('name')).toBe('arrowUp')
    await wrapper.get('[data-column="priority"] .sort').trigger('click')
    await flushPromises()
    expect(wrapper.findAll('.sort icon-stub')).toHaveLength(1)
    expect(wrapper.get('[data-column="priority"][aria-sort="ascending"] .sort icon-stub').attributes('name')).toBe('arrowUp')
    expect(listAccounts).toHaveBeenLastCalledWith(1, 20,
      expect.objectContaining({ sort_by: 'priority', sort_order: 'asc' }), expect.anything())
    await toggle.trigger('click')
    expect(wrapper.get('th[aria-sort="ascending"]').text()).toContain('admin.accounts.columns.priority')
    expect(listAccounts).toHaveBeenCalledTimes(2)
    wrapper.unmount()
  })

  it('shares six server sort keys and one active arrow across desktop layouts', async () => {
    localStorage.setItem('account-hidden-columns', '[]')
    listAccounts.mockResolvedValue({
      items: [{ id: 1, name: 'Demo', status: 'active', platform: 'openai', type: 'apikey' }],
      total: 1, page: 1, page_size: 20, pages: 1
    })
    const wrapper = mountView(true)
    await flushPromises()
    const toggle = wrapper.get('[data-testid="compact-list"]')
    for (const key of ['five_hour', 'seven_day', 'reset_count', 'capacity', 'platform_type', 'groups']) {
      const option = wrapper.find(`[data-sort="${key}"]`)
      const header = option.exists() ? option : wrapper.findAll('th').find(th => th.text().includes(
        'admin.accounts.columns.' + (key === 'platform_type' ? 'platformType' : key)
      ))!
      await header.trigger('click')
      await flushPromises()
      expect(listAccounts).toHaveBeenLastCalledWith(1, 20,
        expect.objectContaining({ sort_by: key, sort_order: 'asc' }), expect.anything())
      await toggle.trigger('click')
      const button = wrapper.get(`[data-column="${key}"] .sort`)
      expect(button.get('icon-stub').attributes('name')).toBe('arrowUp')
      await button.trigger('click')
      await flushPromises()
      expect(wrapper.findAll('.sort icon-stub')).toHaveLength(1)
      expect(button.get('icon-stub').attributes('name')).toBe('arrowDown')
      expect(listAccounts).toHaveBeenLastCalledWith(1, 20,
        expect.objectContaining({ sort_by: key, sort_order: 'desc' }), expect.anything())
      expect(JSON.parse(localStorage.getItem('account-table-sort')!)).toEqual({ key, order: 'desc' })
      await toggle.trigger('click')
      if (option.exists()) expect(wrapper.get(`[data-sort="${key}"] icon-stub`).attributes('name')).toBe('arrowDown')
    }
    wrapper.unmount()
  })

  it('shows priority as a sortable column for fresh preferences', async () => {
    const wrapper = mountView()
    await flushPromises()

    expect(wrapper.get('[data-column="priority"]').text()).toBe('sortable')

    await wrapper.get('[data-test="sort-priority"]').trigger('click')
    await flushPromises()

    expect(listAccounts).toHaveBeenLastCalledWith(
      1,
      20,
      expect.objectContaining({ sort_by: 'priority', sort_order: 'desc' }),
      expect.objectContaining({ signal: expect.any(AbortSignal) })
    )
  })

  it('preserves an existing preference that explicitly hides priority', async () => {
    localStorage.setItem('account-hidden-columns', JSON.stringify(['priority', 'today_stats']))
    localStorage.setItem('account-hidden-columns-version', 'scheduler-score-hidden-by-default')

    const wrapper = mountView()
    await flushPromises()

    expect(wrapper.find('[data-column="priority"]').exists()).toBe(false)
    expect(JSON.parse(localStorage.getItem('account-hidden-columns') || '[]')).toEqual([
      'priority',
      'today_stats'
    ])
  })

  it('keeps priority visible while migrating older saved preferences', async () => {
    localStorage.setItem('account-hidden-columns', JSON.stringify(['today_stats']))

    const wrapper = mountView()
    await flushPromises()

    expect(wrapper.get('[data-column="priority"]').text()).toBe('sortable')
    expect(JSON.parse(localStorage.getItem('account-hidden-columns') || '[]')).toEqual(
      expect.arrayContaining(['today_stats', 'scheduler_score'])
    )
    expect(JSON.parse(localStorage.getItem('account-hidden-columns') || '[]')).not.toContain('priority')
  })
})
