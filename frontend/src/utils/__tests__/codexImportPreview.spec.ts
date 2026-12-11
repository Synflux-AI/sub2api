import { describe, expect, it } from 'vitest'
import { previewCodexImport } from '../codexImportPreview'

const jwt = (claims: Record<string, unknown>) =>
  `h.${btoa(JSON.stringify(claims)).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')}.s`

describe('previewCodexImport', () => {
  it('counts every element of a JSON array instead of 1', () => {
    const content = JSON.stringify([{ accessToken: 'a', email: 'a@x.com' }, { accessToken: 'b', user: { email: 'b@x.com' } }])
    expect(previewCodexImport(content)).toEqual({ count: 2, names: ['a@x.com', 'b@x.com'], error: '' })
  })

  it('follows name -> email -> account_id -> user_id and reads JWT claims from auth.json tokens', () => {
    const authJSON = {
      tokens: {
        id_token: jwt({ email: 'id@x.com' }),
        access_token: jwt({ 'https://api.openai.com/auth': { chatgpt_account_id: 'acct-1' } })
      }
    }
    expect(previewCodexImport(JSON.stringify(authJSON)).names).toEqual(['id@x.com'])
    expect(previewCodexImport(JSON.stringify({ name: 'Named', email: 'e@x.com', accessToken: 't' })).names).toEqual(['Named'])
    expect(previewCodexImport(JSON.stringify({ accessToken: jwt({ 'https://api.openai.com/auth': { chatgpt_account_id: 'acct-2' } }) })).names).toEqual(['acct-2'])
  })

  it('supports NDJSON and raw token lines, and reports invalid JSON', () => {
    expect(previewCodexImport('{"accessToken":"a"}\nraw-token').count).toBe(2)
    expect(previewCodexImport('{bad').error).not.toBe('')
    expect(previewCodexImport('   ').count).toBe(0)
  })

  it('splits concatenated JSON documents like the backend stream decoder', () => {
    const a = JSON.stringify({ accessToken: 'a', email: 'a@x.com' })
    const b = JSON.stringify({ accessToken: 'b', email: 'b@x.com' })
    expect(previewCodexImport(`${a}${b}`)).toEqual({ count: 2, names: ['a@x.com', 'b@x.com'], error: '' })
    expect(previewCodexImport(`${JSON.stringify({ accessToken: 'x', name: 'a}{"b' })}\n${b}`).names).toEqual(['a}{"b', 'b@x.com'])
    expect(previewCodexImport(`[${a}] ${b}`).count).toBe(2)
    expect(previewCodexImport(`${a} junk`).error).not.toBe('')
  })
})
