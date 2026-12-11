import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, shallowMount } from '@vue/test-utils'
import ProxiesView from '../ProxiesView.vue'

const { listProxies, getAllWithCount, testProxyBandwidth, showSuccess, showWarning, showError } = vi.hoisted(() => ({
  listProxies: vi.fn(),
  getAllWithCount: vi.fn(),
  testProxyBandwidth: vi.fn(),
  showSuccess: vi.fn(),
  showWarning: vi.fn(),
  showError: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: { proxies: { list: listProxies, getAllWithCount, testProxyBandwidth } }
}))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError, showSuccess, showWarning })
}))
vi.mock('vue-i18n', async () => ({
  ...(await vi.importActual<typeof import('vue-i18n')>('vue-i18n')),
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) =>
      params ? `${key}:${Object.values(params).join(',')}` : key
  })
}))

const proxyRow = (overrides: Record<string, unknown> = {}) => ({
  id: 1,
  name: 'proxy-1',
  protocol: 'http',
  host: 'proxy.example.com',
  port: 8080,
  username: null,
  status: 'active',
  account_count: 1,
  expires_at: null,
  fallback_mode: 'none',
  backup_proxy_id: null,
  expiry_warn_days: 0,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
  active_conns: 3,
  tx_bytes: 2048,
  rx_bytes: 4096,
  tx_bps: 2048,
  rx_bps: 6 * 1024 * 1024,
  peak_1m_tx_bps: 4096,
  peak_1m_rx_bps: 8 * 1024 * 1024,
  peak_5m_tx_bps: 8192,
  peak_5m_rx_bps: 10 * 1024 * 1024,
  upload_p50_ms: 50,
  upload_p95_ms: 120,
  upload_sample_count: 10,
  ...overrides
})

const mountView = () =>
  shallowMount(ProxiesView, {
    global: {
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: {
          template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>'
        },
        DataTable: {
          props: ['data', 'columns'],
          template: `
            <div>
              <span v-for="col in columns" :key="col.key" data-test="column-label">{{ col.label }}</span>
              <div v-for="row in data" :key="row.id">
                <div data-test="bandwidth"><slot name="cell-bandwidth" :row="row" /></div>
                <div data-test="latency"><slot name="cell-latency" :row="row" :value="row.latency_ms" /></div>
                <div data-test="actions"><slot name="cell-actions" :row="row" /></div>
              </div>
            </div>`
        },
        BaseDialog: {
          props: ['show', 'title'],
          template: '<div v-if="show" data-test="dialog"><h3>{{ title }}</h3><slot /><slot name="footer" /></div>'
        },
        Pagination: { template: '<div />' },
        Select: {
          props: ['modelValue', 'options'],
          emits: ['update:modelValue', 'change'],
          template: '<select />'
        }
      }
    }
  })

let wrapper: ReturnType<typeof mountView> | undefined

beforeEach(() => {
  vi.clearAllMocks()
  getAllWithCount.mockResolvedValue([])
})

afterEach(() => wrapper?.unmount())

const mountWith = async (row: Record<string, unknown>) => {
  listProxies.mockResolvedValue({ items: [row], total: 1, pages: 1 })
  wrapper = mountView()
  await flushPromises()
  return wrapper
}

describe('proxy bandwidth and upload latency columns', () => {
  it('renders the bandwidth column header', async () => {
    const view = await mountWith(proxyRow())
    const labels = view.findAll('[data-test="column-label"]').map((el) => el.text())
    expect(labels).toContain('admin.proxies.columns.bandwidth')
  })

  it('formats TX/RX rates, peaks and active connections', async () => {
    const view = await mountWith(proxyRow())
    const cell = view.get('[data-test="bandwidth"] > div')
    expect(cell.text()).toContain('2 KB/s')
    expect(cell.text()).toContain('6 MB/s')
    expect(cell.text()).toContain('admin.proxies.activeConnsCount:3')
    expect(cell.text()).toContain('admin.proxies.bandwidthPeak5m')
    expect(cell.attributes('title')).toContain('admin.proxies.totalTraffic')
  })

  it('uses semantic colors for bandwidth levels', async () => {
    const view = await mountWith(proxyRow())
    const rates = view.get('[data-test="bandwidth"]').findAll('.font-mono')
    const txColor = rates[0].element.parentElement?.className || ''
    const rxColor = rates[1].element.parentElement?.className || ''
    expect(txColor).toContain('text-emerald-600')
    expect(rxColor).toContain('text-red-600')
  })

  it('marks elevated bandwidth as amber and idle as gray', async () => {
    let view = await mountWith(proxyRow({ tx_bps: 3 * 1024 * 1024 }))
    expect(view.get('[data-test="bandwidth"]').findAll('.font-mono')[0].element.parentElement?.className).toContain('text-amber-600')
    view.unmount()

    view = await mountWith(proxyRow({ tx_bps: 0, rx_bps: 0 }))
    const rates = view.get('[data-test="bandwidth"]').findAll('.font-mono')
    expect(rates[0].text()).toContain('0 B/s')
    expect(rates[1].element.parentElement?.className).toContain('text-gray-400')
  })

  it('renders upload P95 with p50 and sample count in the tooltip', async () => {
    const view = await mountWith(proxyRow())
    const latency = view.get('[data-test="latency"]')
    expect(latency.text()).toContain('admin.proxies.uploadLatencyP95:120')
    const upload = latency.findAll('div').find((el) => el.attributes('title')?.includes('admin.proxies.uploadLatencyP50'))
    expect(upload?.classes()).toContain('text-emerald-600')
    expect(upload?.attributes('title')).toContain('admin.proxies.uploadLatencyP50:50')
    expect(upload?.attributes('title')).toContain('admin.proxies.uploadSamples:10')
  })

  it('marks slow upload p95 as amber and very slow as red', async () => {
    let view = await mountWith(proxyRow({ upload_p95_ms: 500 }))
    let upload = view.get('[data-test="latency"]').findAll('div').find((el) => el.attributes('title')?.includes('uploadLatencyP50'))
    expect(upload?.classes()).toContain('text-amber-600')
    view.unmount()

    view = await mountWith(proxyRow({ upload_p95_ms: 1500 }))
    upload = view.get('[data-test="latency"]').findAll('div').find((el) => el.attributes('title')?.includes('uploadLatencyP50'))
    expect(upload?.classes()).toContain('text-red-600')
  })

  it('renders cached bandwidth test summary with red alert for upload throttling', async () => {
    const view = await mountWith(
      proxyRow({
        bandwidth_status: 'critical',
        bandwidth_upload_bps: 180 * 1024,
        bandwidth_download_bps: 30 * 1024 * 1024,
        bandwidth_upload_ms: 5800,
        bandwidth_download_ms: 68,
        bandwidth_upload_status: 'critical',
        bandwidth_download_status: 'healthy',
        bandwidth_summary: '上行 180.0 KB/s（严重限速） / 下行 30.0 MB/s',
        bandwidth_checked_at: 1700000100
      })
    )
    const tested = view.get('[data-test="bandwidth-test-result"]')
    expect(tested.text()).toContain('180 KB/s')
    expect(tested.text()).toContain('30 MB/s')
    expect(tested.text()).toContain('admin.proxies.bandwidthStatusCritical')
    const spans = tested.findAll('.font-mono span')
    expect(spans[0].classes()).toContain('text-red-600')
    expect(spans[1].classes()).toContain('text-emerald-600')
  })

  it('triggers on-demand bandwidth test and displays upload throttling report dialog', async () => {
    testProxyBandwidth.mockResolvedValue({
      proxy_id: 1,
      success: true,
      status: 'critical',
      summary: '上行 200.0 KB/s（严重限速） / 下行 28.0 MB/s',
      target: 'speed.cloudflare.com',
      upload_success: true,
      upload_bytes: 1024 * 1024,
      upload_duration_ms: 5240,
      upload_bytes_per_sec: 200 * 1024,
      upload_status: 'critical',
      download_success: true,
      download_bytes: 2 * 1024 * 1024,
      download_duration_ms: 75,
      download_bytes_per_sec: 28 * 1024 * 1024,
      download_status: 'healthy',
      total_duration_ms: 5380,
      checked_at: 1700000200
    })

    const view = await mountWith(proxyRow())
    await view.get('[data-test="bandwidth-test-btn"]').trigger('click')
    await flushPromises()

    expect(testProxyBandwidth).toHaveBeenCalledWith(1)
    expect(showWarning).toHaveBeenCalledTimes(1)

    const dialog = view.get('[data-test="dialog"]')
    expect(dialog.text()).toContain('admin.proxies.bandwidthReportTitle')
    expect(dialog.text()).toContain('200 KB/s')
    expect(dialog.text()).toContain('28 MB/s')
    expect(dialog.find('[data-test="bandwidth-upload-alert"]').exists()).toBe(true)

    const tested = view.get('[data-test="bandwidth-test-result"]')
    expect(tested.text()).toContain('200 KB/s')
    expect(tested.text()).toContain('28 MB/s')
  })
})
