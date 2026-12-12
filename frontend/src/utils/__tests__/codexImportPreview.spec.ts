import { describe, expect, it } from 'vitest'
import { parseNonNegativePriority, previewCodexImport } from '../codexImportPreview'

const jwt = (claims: Record<string, unknown>) =>
  `h.${btoa(JSON.stringify(claims)).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')}.s`

describe('previewCodexImport', () => {
  it('counts every element of a JSON array instead of 1 and extracts name/email items', () => {
    const content = JSON.stringify([
      { accessToken: 'a', email: 'a@x.com' },
      { accessToken: 'b', user: { name: 'Bob', email: 'b@x.com' } }
    ])
    const preview = previewCodexImport(content)
    expect(preview.count).toBe(2)
    expect(preview.names).toEqual(['a@x.com', 'b@x.com'])
    expect(preview.error).toBe('')
    expect(preview.items).toEqual([
      { index: 1, name: '', email: 'a@x.com', accountId: '', userId: '', suggestedName: 'a@x.com' },
      { index: 2, name: 'Bob', email: 'b@x.com', accountId: '', userId: '', suggestedName: 'b@x.com' }
    ])
  })

  it('follows email -> name -> account_id -> user_id and reads JWT claims from auth.json tokens', () => {
    const authJSON = {
      tokens: {
        id_token: jwt({ name: 'ID User', email: 'id@x.com' }),
        access_token: jwt({
          'https://api.openai.com/auth': { chatgpt_account_id: 'acct-1' },
          'https://api.openai.com/profile': { email: 'profile@x.com' }
        }),
        account_id: 'acct-token'
      }
    }
    const parsedAuth = previewCodexImport(JSON.stringify(authJSON))
    expect(parsedAuth.names).toEqual(['id@x.com'])
    expect(parsedAuth.items[0]).toMatchObject({
      name: 'ID User',
      email: 'id@x.com',
      accountId: 'acct-token',
      suggestedName: 'id@x.com'
    })
    expect(previewCodexImport(JSON.stringify({ name: 'Named', email: 'e@x.com', accessToken: 't' })).names).toEqual(['e@x.com'])
    expect(previewCodexImport(JSON.stringify({ name: 'Named Only', accessToken: 't' })).names).toEqual(['Named Only'])
    expect(previewCodexImport(JSON.stringify({ accessToken: jwt({ 'https://api.openai.com/auth': { chatgpt_account_id: 'acct-2' } }) })).names).toEqual(['acct-2'])
  })

  it('unwraps sub2api export JSON (accounts + credentials) and supports refresh_token-only + BOM', () => {
    const exported = {
      type: 'sub2api-data',
      version: 1,
      proxies: [],
      accounts: [
        {
          name: 'Exported Codex 1',
          platform: 'openai',
          type: 'oauth',
          credentials: {
            id_token: jwt({ email: 'exp1@x.com' }),
            refresh_token: 'rt-1'
          }
        },
        {
          platform: 'openai',
          type: 'oauth',
          credentials: {
            access_token: jwt({ 'https://api.openai.com/profile': { email: 'exp2@x.com' } }),
            refresh_token: 'rt-2'
          }
        }
      ]
    }
    const preview = previewCodexImport(`\uFEFF${JSON.stringify(exported)}`)
    expect(preview.error).toBe('')
    expect(preview.count).toBe(2)
    expect(preview.items[0]).toMatchObject({
      name: 'Exported Codex 1',
      email: 'exp1@x.com',
      suggestedName: 'exp1@x.com'
    })
    expect(preview.items[1]).toMatchObject({
      name: '',
      email: 'exp2@x.com',
      suggestedName: 'exp2@x.com'
    })

    const rtOnly = previewCodexImport(JSON.stringify({ refresh_token: 'rt-only', email: 'rt@x.com', name: 'RT Only' }))
    expect(rtOnly.error).toBe('')
    expect(rtOnly.count).toBe(1)
    expect(rtOnly.items[0]).toMatchObject({ name: 'RT Only', email: 'rt@x.com', suggestedName: 'rt@x.com' })
  })

  it('supports NDJSON and raw token lines, and reports invalid JSON', () => {
    expect(previewCodexImport('{"accessToken":"a"}\nraw-token').count).toBe(2)
    expect(previewCodexImport('{bad').error).not.toBe('')
    expect(previewCodexImport('   ').count).toBe(0)
  })

  it('splits concatenated JSON documents like the backend stream decoder', () => {
    const a = JSON.stringify({ accessToken: 'a', email: 'a@x.com' })
    const b = JSON.stringify({ accessToken: 'b', email: 'b@x.com' })
    const concat = previewCodexImport(`${a}${b}`)
    expect(concat.count).toBe(2)
    expect(concat.names).toEqual(['a@x.com', 'b@x.com'])
    expect(concat.error).toBe('')
    expect(previewCodexImport(`${JSON.stringify({ accessToken: 'x', name: 'a}{"b' })}\n${b}`).names).toEqual(['a}{"b', 'b@x.com'])
    expect(previewCodexImport(`[${a}] ${b}`).count).toBe(2)
    expect(previewCodexImport(`${a} junk`).error).not.toBe('')
  })

  it('validates non-negative integer priority values', () => {
    expect(parseNonNegativePriority(0)).toBe(0)
    expect(parseNonNegativePriority(50)).toBe(50)
    expect(parseNonNegativePriority('0')).toBe(0)
    expect(parseNonNegativePriority(' 12 ')).toBe(12)
    expect(parseNonNegativePriority('')).toBeNull()
    expect(parseNonNegativePriority('  ')).toBeNull()
    expect(parseNonNegativePriority('-1')).toBeNull()
    expect(parseNonNegativePriority('1.5')).toBeNull()
    expect(parseNonNegativePriority('1e2')).toBeNull()
    expect(parseNonNegativePriority(-1)).toBeNull()
    expect(parseNonNegativePriority(Number.NaN)).toBeNull()
  })
})
