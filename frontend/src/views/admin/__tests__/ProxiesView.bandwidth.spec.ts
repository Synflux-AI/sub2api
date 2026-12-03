import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, shallowMount } from '@vue/test-utils'
import ProxiesView from '../ProxiesView.vue'

const { listProxies, getAllWithCount } = vi.hoisted(() => ({
  listProxies: vi.fn(),
  getAllWithCount: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: { proxies: { list: listProxies, getAllWithCount } }
}))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn(), showWarning: vi.fn() })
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
              </div>
            </div>`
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
})
