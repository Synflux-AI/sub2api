import { beforeEach, describe, expect, it, vi } from 'vitest'

const { post } = vi.hoisted(() => ({
  post: vi.fn()
}))

vi.mock('@/api/client', () => ({
  apiClient: { post }
}))

import { importCodexSession, resolveCodexImportTimeout } from '@/api/admin/accounts'

describe('admin account importCodexSession API', () => {
  beforeEach(() => {
    post.mockReset()
    post.mockResolvedValue({
      data: { total: 1, created: 1, updated: 0, skipped: 0, failed: 0, items: [] }
    })
  })

  it('uses 120s timeout when sync_upstream_models is disabled', async () => {
    await importCodexSession({ content: '{}', sync_upstream_models: false }, { itemCount: 20 })

    expect(post).toHaveBeenCalledWith(
      '/admin/accounts/import/codex-session',
      { content: '{}', sync_upstream_models: false },
      { timeout: 120000 }
    )
  })

  it('keeps 180s minimum timeout for small batches when sync_upstream_models is enabled', async () => {
    await importCodexSession({ content: '{}', sync_upstream_models: true }, { itemCount: 1 })
    await importCodexSession({ content: '{}', sync_upstream_models: true }, { itemCount: 4 })

    expect(post).toHaveBeenNthCalledWith(
      1,
      '/admin/accounts/import/codex-session',
      { content: '{}', sync_upstream_models: true },
      { timeout: 180000 }
    )
    expect(post).toHaveBeenNthCalledWith(
      2,
      '/admin/accounts/import/codex-session',
      { content: '{}', sync_upstream_models: true },
      { timeout: 180000 }
    )
  })

  it('scales timeout with itemCount for larger batches when sync_upstream_models is enabled', async () => {
    await importCodexSession({ content: '[]', sync_upstream_models: true }, { itemCount: 13 })

    expect(post).toHaveBeenCalledWith(
      '/admin/accounts/import/codex-session',
      { content: '[]', sync_upstream_models: true },
      { timeout: 315000 }
    )
  })

  it('respects an explicit timeout override including 0', async () => {
    await importCodexSession({ content: '[]', sync_upstream_models: true }, { itemCount: 20, timeout: 0 })

    expect(post).toHaveBeenCalledWith(
      '/admin/accounts/import/codex-session',
      { content: '[]', sync_upstream_models: true },
      { timeout: 0 }
    )
  })

  it('normalizes invalid itemCount values safely', () => {
    expect(resolveCodexImportTimeout({ sync_upstream_models: true }, 0)).toBe(180000)
    expect(resolveCodexImportTimeout({ sync_upstream_models: true }, Number.NaN)).toBe(180000)
    expect(resolveCodexImportTimeout({ sync_upstream_models: true }, 15.9)).toBe(345000)
  })
})
