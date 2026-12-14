import { ref } from 'vue'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { useMobileAccountList } from '../useMobileAccountList'

const accounts = vi.hoisted(() => ({ list: vi.fn(), getBatchUsage: vi.fn(), getBatchTodayStats: vi.fn() }))
vi.mock('@/api/admin', () => ({ adminAPI: { accounts } }))

describe('移动账号全量排序', () => {
  beforeEach(() => { vi.resetAllMocks() })

  it('跨页和切列复用快照，额度不请求上游，费用按批串行加载一次', async () => {
    const rows = Array.from({ length: 5003 }, (_, index) => ({
      id: index + 1, platform: 'openai', type: 'oauth', name: `账号 ${index}`,
      extra: { codex_7d_used_percent: index % 101, codex_5h_used_percent: index % 17 }
    }))
    let pending = 0
    let peak = 0
    const tick = async () => {
      peak = Math.max(peak, ++pending)
      await Promise.resolve()
      pending--
    }
    const filters = { search: '账号', platform: 'openai' }
    accounts.list.mockImplementation(async (page, size, query) => {
      expect(query).toMatchObject({ ...filters, lite: '1', sort_by: 'id', sort_order: 'asc' })
      await tick()
      return { items: rows.slice((page - 1) * size, page * size), total: rows.length, pages: Math.ceil(rows.length / size) }
    })
    accounts.getBatchTodayStats.mockImplementation(async (ids: number[]) => {
      expect(ids.length).toBeLessThanOrEqual(1000)
      await tick()
      return { stats: Object.fromEntries(ids.map(id => [id, { cost: id }])) }
    })
    const { sort, fetchPage } = useMobileAccountList(ref(new Map()), vi.fn())
    sort.value = { key: 'seven_day', order: 'desc' }
    const ids = []
    for (let page = 1; page <= Math.ceil(rows.length / 20); page++) {
      ids.push(...(await fetchPage(page, 20, filters)).items.map(row => row.id))
    }
    expect(ids).toEqual([...rows].sort((left, right) => right.extra.codex_7d_used_percent - left.extra.codex_7d_used_percent).map(row => row.id))
    sort.value = { key: 'five_hour', order: 'asc' }
    expect((await fetchPage(1, 2, filters)).items.map(row => row.id)).toEqual([1, 18])
    expect(accounts.getBatchTodayStats).not.toHaveBeenCalled()
    for (const order of ['desc', 'asc'] as const) {
      sort.value = { key: 'today_stats', order }
      expect((await fetchPage(1, 20, filters)).items[0].id).toBe(order === 'asc' ? 1 : 5003)
    }
    expect(accounts.list).toHaveBeenCalledTimes(6)
    expect(accounts.getBatchUsage).not.toHaveBeenCalled()
    expect(accounts.getBatchTodayStats).toHaveBeenCalledTimes(6)
    expect(peak).toBe(1)
  })

  it.each([null, 'id', 'name'])('筛选变化立即取消旧响应（%s）', async key => {
    const { sort, fetchPage, invalidate } = useMobileAccountList(ref(new Map()), vi.fn())
    sort.value = key ? { key, order: 'asc' } : null
    accounts.list.mockResolvedValue({ items: [{ id: 1 }], total: 1, pages: 1 })
    const filters = { search: '旧' }
    const request = fetchPage(1, 20, filters)
    filters.search = '新'
    invalidate()
    await expect(request).rejects.toMatchObject({ name: 'AbortError' })
    expect(accounts.list.mock.calls[0][2].search).toBe('旧')
    expect(accounts.list.mock.calls[0][3].signal.aborted).toBe(true)
  })

  it('取消费用请求后不再发起下一批', async () => {
    const { sort, fetchPage, invalidate } = useMobileAccountList(ref(new Map()), vi.fn())
    sort.value = { key: 'today_stats', order: 'asc' }
    accounts.list.mockResolvedValue({ items: Array.from({ length: 2001 }, (_, id) => ({ id })), total: 2001, pages: 1 })
    accounts.getBatchTodayStats.mockImplementation(() => { invalidate(); return { stats: {} } })
    await expect(fetchPage()).rejects.toMatchObject({ name: 'AbortError' })
    expect(accounts.getBatchTodayStats).toHaveBeenCalledOnce()
    expect(accounts.getBatchTodayStats.mock.calls[0][1].aborted).toBe(true)
  })

  it('存在重复账号时拒绝部分结果并恢复原始分页', async () => {
    const fail = vi.fn()
    const { sort, fetchPage } = useMobileAccountList(ref(new Map()), fail)
    sort.value = { key: 'name', order: 'asc' }
    accounts.list.mockResolvedValueOnce({ items: [{ id: 2 }, { id: 2 }], total: 2, pages: 1 })
    await fetchPage(1, 20, { search: '研发' })
    expect(sort.value).toBeNull()
    expect(fail).toHaveBeenCalledOnce()
    expect(accounts.list).toHaveBeenLastCalledWith(1, 20, { search: '研发' }, expect.anything())
  })
})
