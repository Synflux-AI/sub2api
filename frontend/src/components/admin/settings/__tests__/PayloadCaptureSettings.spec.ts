import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import PayloadCaptureSettings from '../PayloadCaptureSettings.vue'
import zhSettings from '@/i18n/locales/zh/admin/settings'
import enSettings from '@/i18n/locales/en/admin/settings'

const mocks = vi.hoisted(() => ({
  get: vi.fn(),
  update: vi.fn(),
  showSuccess: vi.fn(),
  showError: vi.fn()
}))

vi.mock('@/api/admin/settings', () => ({
  getPayloadCaptureSettings: mocks.get,
  updatePayloadCaptureSettings: mocks.update
}))
vi.mock('@/stores', () => ({
  useAppStore: () => ({ showSuccess: mocks.showSuccess, showError: mocks.showError })
}))

const KiB = 1024
const MiB = 1048576

function makeResponse(
  statsOverride: Record<string, unknown> = {},
  settingsOverride: Record<string, unknown> = {}
) {
  return {
    settings: {
      enabled: true,
      sample_percent: 50,
      max_request_body_bytes: 10 * MiB,
      max_response_body_bytes: 512 * KiB,
      memory_max_bytes: 128 * MiB,
      spool_max_total_bytes: 5 * 1024 * MiB,
      spool_max_age_hours: 24,
      spool_rotate_bytes: 256 * MiB,
      retention_days: 7,
      headers_enabled: true,
      redact_headers: 'x-vendor-sig',
      preserve_inline_base64: false,
      ...settingsOverride
    },
    bounds: {
      sample_percent: { min: 1, max: 100 },
      max_request_body_bytes: { min: KiB, max: 16 * MiB },
      max_response_body_bytes: { min: KiB, max: 8 * MiB },
      memory_max_bytes: { min: 16 * MiB, max: 512 * MiB },
      spool_max_total_bytes: { min: 256 * MiB, max: 50 * 1024 * MiB },
      spool_max_age_hours: { min: 1, max: 72 },
      spool_rotate_bytes: { min: 16 * MiB, max: 1024 * MiB },
      retention_days: { min: 1, max: 90 }
    },
    stats: {
      captured: 12,
      request_truncated: 1,
      response_truncated: 2,
      dropped: { queue_full: 3 },
      spool_evicted_files: 0,
      spool_expired_files: 0,
      memory_used_bytes: 2 * MiB,
      spool_bytes: 3 * MiB,
      spool_dir_ok: true,
      ...statsOverride
    },
    spool_dir: '/app/payload-spool',
    max_line_bytes: 24 * MiB + 16 * KiB
  }
}

const mountCard = () =>
  mount(PayloadCaptureSettings, {
    global: {
      plugins: [
        createI18n({
          legacy: false,
          locale: 'zh',
          messages: {
            zh: { admin: zhSettings, common: { loading: '...', saving: '...', save: 'Save' } },
            en: { admin: enSettings }
          }
        })
      ]
    }
  })

let wrapper: ReturnType<typeof mountCard> | null = null

beforeEach(() => {
  vi.clearAllMocks()
  mocks.get.mockResolvedValue(makeResponse())
  mocks.update.mockImplementation(async () => makeResponse())
})
afterEach(() => {
  wrapper?.unmount()
  wrapper = null
})

describe('PayloadCaptureSettings', () => {
  it('renders bounds as input min/max', async () => {
    wrapper = mountCard()
    await flushPromises()
    const req = wrapper.get('[data-testid="pc-max-request-body"]')
    expect(req.attributes('min')).toBe('1')
    expect(req.attributes('max')).toBe('16384')
    const mem = wrapper.get('[data-testid="pc-memory-max"]')
    expect(mem.attributes('min')).toBe('16')
    expect(mem.attributes('max')).toBe('512')
    const pct = wrapper.get('[data-testid="pc-sample-percent"]')
    expect(pct.attributes('min')).toBe('1')
    expect(pct.attributes('max')).toBe('100')
    expect(wrapper.get('[data-testid="pc-retention-days"]').attributes('max')).toBe('90')
  })

  it('submits KiB/MiB converted to bytes', async () => {
    wrapper = mountCard()
    await flushPromises()
    await wrapper.get('[data-testid="pc-max-request-body"]').setValue('2048')
    await wrapper.get('[data-testid="pc-memory-max"]').setValue('64')
    await wrapper.get('[data-testid="pc-save"]').trigger('click')
    await flushPromises()
    expect(mocks.update).toHaveBeenCalledTimes(1)
    const body = mocks.update.mock.calls[0][0]
    expect(body.max_request_body_bytes).toBe(2048 * KiB)
    expect(body.memory_max_bytes).toBe(64 * MiB)
    expect(body.max_response_body_bytes).toBe(512 * KiB)
    expect(body.spool_max_total_bytes).toBe(5 * 1024 * MiB)
    expect(body.sample_percent).toBe(50)
    expect(mocks.showSuccess).toHaveBeenCalled()
  })

  it('submits the default 1024 KiB request cap as 1048576', async () => {
    wrapper = mountCard()
    await flushPromises()
    await wrapper.get('[data-testid="pc-max-request-body"]').setValue('1024')
    await wrapper.get('[data-testid="pc-save"]').trigger('click')
    await flushPromises()
    expect(mocks.update.mock.calls[0][0].max_request_body_bytes).toBe(1048576)
  })

  it('submits header capture toggle and redact list', async () => {
    wrapper = mountCard()
    await flushPromises()
    const redact = wrapper.get('[data-testid="pc-redact-headers"]')
    expect((redact.element as HTMLInputElement).value).toBe('x-vendor-sig')
    await redact.setValue('x-vendor-sig, x-internal-auth')
    await wrapper.get('[data-testid="pc-save"]').trigger('click')
    await flushPromises()
    const body = mocks.update.mock.calls[0][0]
    expect(body.headers_enabled).toBe(true)
    expect(body.redact_headers).toBe('x-vendor-sig, x-internal-auth')
  })

  it('hides redact list when header capture is off and still submits the stored list', async () => {
    mocks.get.mockResolvedValue(makeResponse({}, { headers_enabled: false }))
    wrapper = mountCard()
    await flushPromises()
    expect(wrapper.find('[data-testid="pc-redact-headers"]').exists()).toBe(false)
    await wrapper.get('[data-testid="pc-save"]').trigger('click')
    await flushPromises()
    const body = mocks.update.mock.calls[0][0]
    expect(body.headers_enabled).toBe(false)
    expect(body.redact_headers).toBe('x-vendor-sig')
  })

  it('defaults header capture on when an older backend omits the fields', async () => {
    const legacy = makeResponse()
    const { headers_enabled: _h, redact_headers: _r, ...settings } = legacy.settings
    mocks.get.mockResolvedValue({ ...legacy, settings })
    wrapper = mountCard()
    await flushPromises()
    expect(wrapper.find('[data-testid="pc-redact-headers"]').exists()).toBe(true)
  })

  it('submits the stored preserve_inline_base64 value', async () => {
    mocks.get.mockResolvedValue(makeResponse({}, { preserve_inline_base64: true }))
    wrapper = mountCard()
    await flushPromises()
    expect(wrapper.find('[data-testid="pc-preserve-inline-base64"]').exists()).toBe(true)
    await wrapper.get('[data-testid="pc-save"]').trigger('click')
    await flushPromises()
    expect(mocks.update.mock.calls[0][0].preserve_inline_base64).toBe(true)
  })

  it('defaults preserve_inline_base64 off when an older backend omits it', async () => {
    const legacy = makeResponse()
    const { preserve_inline_base64: _p, ...settings } = legacy.settings
    mocks.get.mockResolvedValue({ ...legacy, settings })
    wrapper = mountCard()
    await flushPromises()
    await wrapper.get('[data-testid="pc-save"]').trigger('click')
    await flushPromises()
    expect(mocks.update.mock.calls[0][0].preserve_inline_base64).toBe(false)
  })

  it('shows error toast when save fails', async () => {
    mocks.update.mockRejectedValueOnce(new Error('boom'))
    wrapper = mountCard()
    await flushPromises()
    await wrapper.get('[data-testid="pc-save"]').trigger('click')
    await flushPromises()
    expect(mocks.showError).toHaveBeenCalled()
    expect(mocks.showSuccess).not.toHaveBeenCalled()
  })

  it('shows spool dir warning when spool_dir_ok is false', async () => {
    mocks.get.mockResolvedValue(makeResponse({ spool_dir_ok: false }))
    wrapper = mountCard()
    await flushPromises()
    const warn = wrapper.get('[data-testid="pc-spool-warning"]')
    expect(warn.text()).toContain('/app/payload-spool')
    expect(warn.text()).toContain('挂载 volume')
  })

  it('hides spool dir warning when spool_dir_ok is true and shows readable stats', async () => {
    wrapper = mountCard()
    await flushPromises()
    expect(wrapper.find('[data-testid="pc-spool-warning"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="pc-stats"]').text()).toContain('3 MB')
  })
})

describe('PayloadCapture i18n', () => {
  it('zh and en keep identical payloadCapture keys', () => {
    expect(Object.keys(enSettings.settings.payloadCapture).sort()).toEqual(
      Object.keys(zhSettings.settings.payloadCapture).sort()
    )
    expect(zhSettings.settings.payloadCapture.retentionHint).toBe(
      '留存天数只影响之后写入的数据，缩短不会删除已写入数据'
    )
    expect(zhSettings.settings.payloadCapture.memoryHint).toBe(
      '内存上限与 gateway.request_body_memory_budget_bytes 相加为开启后的内存上界增量'
    )
  })
})
