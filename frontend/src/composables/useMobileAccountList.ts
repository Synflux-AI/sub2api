import { ref, type Ref } from 'vue'
import { adminAPI } from '@/api/admin'
import type { AccountListItem, WindowStats } from '@/types'
import { sortMobileAccounts, type MobileSort } from '@/utils/mobileAccountSort'

type Snapshot = {
  query: string
  rows: AccountListItem[]
  stats?: Record<string, WindowStats>
  now: number
  ordered?: { sort: MobileSort; rows: AccountListItem[] }
}

export function useMobileAccountList(groups: Ref<Map<number, { name: string }>>, onFailure: () => void) {
  const sort = ref<MobileSort | null>(null)
  const snapshotTime = ref<number>()
  let snapshot: Snapshot | undefined
  let active: AbortController | undefined
  const invalidate = () => {
    active?.abort()
    snapshotTime.value = undefined
    snapshot = undefined
  }

  const fetchPage: typeof adminAPI.accounts.list = async (page = 1, size = 20, filters, options) => {
    active?.abort()
    const controller = new AbortController()
    active = controller
    const { signal } = controller
    const cancel = () => controller.abort()
    options?.signal?.throwIfAborted()
    options?.signal?.addEventListener('abort', cancel)
    const current = sort.value
    const params = { ...filters }
    const defaultPage = async () => {
      const query = current?.key === 'id' ? { ...params, sort_by: 'id', sort_order: current.order } : params
      const result = await adminAPI.accounts.list(page, size, query, { signal })
      signal.throwIfAborted()
      return result
    }
    try {
      if (!current || current.key === 'id') return await defaultPage()
      const query = { ...params, lite: '1', sort_by: 'id', sort_order: 'asc' as const }
      const queryKey = JSON.stringify(query)
      if (snapshot?.query !== queryKey) {
        const first = await adminAPI.accounts.list(1, 1000, query, { signal })
        signal.throwIfAborted()
        const rows = [...first.items]
        for (let next = 2; next <= first.pages; next++) {
          const result = await adminAPI.accounts.list(next, 1000, query, { signal })
          signal.throwIfAborted()
          if (result.total !== first.total) throw new Error('Account count changed')
          rows.push(...result.items)
        }
        if (rows.length !== first.total || new Set(rows.map(row => row.id)).size !== first.total) {
          throw new Error('Incomplete account list')
        }
        snapshot = { query: queryKey, rows, now: Date.now() }
        snapshotTime.value = snapshot.now
      }
      if (current.key === 'today_stats' && !snapshot.stats) {
        const stats = {}
        for (let start = 0; start < snapshot.rows.length; start += 1000) {
          const ids = snapshot.rows.slice(start, start + 1000).map(row => row.id)
          const result = await adminAPI.accounts.getBatchTodayStats(ids, signal)
          signal.throwIfAborted()
          Object.assign(stats, result.stats)
        }
        snapshot.stats = stats
      }
      if (snapshot.ordered?.sort !== current) {
        snapshot.ordered = { sort: current, rows: sortMobileAccounts(snapshot.rows, current, {
          groups: groups.value, now: snapshot.now, stats: snapshot.stats ?? {}
        }) }
      }
      const ordered = snapshot.ordered.rows
      const total = ordered.length
      return { items: ordered.slice((page - 1) * size, page * size), page, page_size: size, total, pages: Math.ceil(total / size) }
    } catch (error) {
      signal.throwIfAborted()
      if (!current || current.key === 'id') throw error
      sort.value = null
      snapshotTime.value = undefined
      snapshot = undefined
      onFailure()
      return await defaultPage()
    } finally {
      options?.signal?.removeEventListener('abort', cancel)
    }
  }

  return { sort, fetchPage, invalidate, snapshotTime, getSnapshot: () => snapshot }
}
