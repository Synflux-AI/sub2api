import { beforeEach, describe, expect, it, vi } from 'vitest'

const { get, post } = vi.hoisted(() => ({
  get: vi.fn(),
  post: vi.fn(),
}))

vi.mock('../client', () => ({
  apiClient: {
    get,
    post,
  },
}))

import {
  activateRuleVersion,
  createRuleVersion,
  listRuleVersions,
  testAPIKeys,
} from '@/api/admin/riskControl'

describe('admin riskControl rule versions API', () => {
  beforeEach(() => {
    get.mockReset()
    post.mockReset()
  })

  it('listRuleVersions queries engine=typesafe by default', async () => {
    const payload = {
      engine: 'typesafe',
      active_version: 'content-audit-13-zh-v1',
      builtin_version: 'content-audit-13-zh-v1',
      versions: [],
    }
    get.mockResolvedValue({ data: payload })

    const result = await listRuleVersions()

    expect(get).toHaveBeenCalledWith('/admin/risk-control/rule-versions', {
      params: { engine: 'typesafe' },
    })
    expect(result).toEqual(payload)
  })

  it('createRuleVersion posts rule payload and activation flags', async () => {
    const response = {
      version: { version_code: 'v2' },
      active_version: 'v2',
      cleared_flagged_hashes: 3,
    }
    post.mockResolvedValue({ data: response })

    const req = {
      engine: 'typesafe' as const,
      version_code: 'v2',
      common_prefix: '',
      rules: { harassment: 'rule-1' },
      enabled_categories: ['illicit', 'sexual/minors'],
      note: 'relax harassment',
      activate: true,
      clear_flagged_hashes: true,
    }
    const result = await createRuleVersion(req)

    expect(post).toHaveBeenCalledWith('/admin/risk-control/rule-versions', req)
    expect(result).toEqual(response)
  })

  it('activateRuleVersion encodes version code and posts payload', async () => {
    const response = {
      version: { version_code: 'content-audit-13-zh-v1' },
      active_version: 'content-audit-13-zh-v1',
      cleared_flagged_hashes: 0,
    }
    post.mockResolvedValue({ data: response })

    const result = await activateRuleVersion('v2/test', {
      engine: 'typesafe',
      clear_flagged_hashes: true,
    })

    expect(post).toHaveBeenCalledWith('/admin/risk-control/rule-versions/v2%2Ftest/activate', {
      engine: 'typesafe',
      clear_flagged_hashes: true,
    })
    expect(result).toEqual(response)
  })

  it('testAPIKeys forwards rule_override and compare_with_active', async () => {
    const response = {
      items: [],
      image_count: 0,
      audit_result: {
        rules_version: 'draft',
        enabled_categories: ['illicit'],
        input_tokens: 290,
        flagged: false,
        highest_category: 'illicit',
        highest_score: 0.1,
        composite_score: 0.1,
        category_scores: { illicit: 0.1 },
        thresholds: {},
      },
      active_result: {
        rules_version: 'v1',
        enabled_categories: ['harassment', 'illicit'],
        input_tokens: 1380,
        flagged: true,
        highest_category: 'harassment',
        highest_score: 0.99,
        composite_score: 0.99,
        category_scores: { harassment: 0.99, illicit: 0.1 },
        thresholds: {},
      },
    }
    post.mockResolvedValue({ data: response })

    const result = await testAPIKeys({
      engine: 'typesafe',
      prompt: 'sample',
      rule_override: { common_prefix: '', rules: { illicit: 'r' }, enabled_categories: ['illicit'] },
      compare_with_active: true,
    })

    expect(post).toHaveBeenCalledWith('/admin/risk-control/api-keys/test', {
      engine: 'typesafe',
      prompt: 'sample',
      rule_override: { common_prefix: '', rules: { illicit: 'r' }, enabled_categories: ['illicit'] },
      compare_with_active: true,
    })
    expect(result.active_result?.rules_version).toBe('v1')
    expect(result.audit_result?.rules_version).toBe('draft')
    expect(result.audit_result?.input_tokens).toBe(290)
    expect(result.audit_result?.enabled_categories).toEqual(['illicit'])
  })
})
