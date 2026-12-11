// 本地预解析 Codex session / auth.json，规则对齐后端 parseCodexSessionImportContent 与
// buildCodexImportAccountName（name -> email -> account_id -> user_id），只用于计数和预填名称。

export interface CodexImportPreview {
  count: number
  names: string[]
  error: string
}

type JsonObject = Record<string, unknown>

const isObject = (value: unknown): value is JsonObject =>
  typeof value === 'object' && value !== null && !Array.isArray(value)

const looksLikeJSON = (text: string) => /^[[{"]/.test(text)

const flatten = (value: unknown): unknown[] => (Array.isArray(value) ? value.flatMap(flatten) : [value])

const pathString = (obj: JsonObject, ...paths: string[][]): string => {
  for (const path of paths) {
    let current: unknown = obj
    for (const key of path) current = isObject(current) ? current[key] : undefined
    if (typeof current === 'string' && current.trim()) return current.trim()
    if (typeof current === 'number') return String(current)
  }
  return ''
}

const decodeJWT = (token: string): JsonObject | null => {
  const segment = token.split('.')[1]
  if (!segment) return null
  try {
    const base64 = segment.replace(/-/g, '+').replace(/_/g, '/').padEnd(Math.ceil(segment.length / 4) * 4, '=')
    const bytes = Uint8Array.from(atob(base64), (c) => c.charCodeAt(0))
    const claims = JSON.parse(new TextDecoder().decode(bytes))
    return isObject(claims) ? claims : null
  } catch {
    return null
  }
}

const parseValues = (content: string): unknown[] => {
  const trimmed = content.trim()
  if (!trimmed) return []
  if (looksLikeJSON(trimmed)) {
    try {
      return flatten(JSON.parse(trimmed))
    } catch (error) {
      if (!trimmed.includes('\n')) throw error
    }
  }
  return trimmed
    .split('\n')
    .map((line) => line.trim())
    .filter(Boolean)
    .flatMap((line) => (looksLikeJSON(line) ? flatten(JSON.parse(line)) : [line]))
}

export const extractCodexImportName = (value: unknown): string => {
  if (typeof value === 'string') {
    const claims = decodeJWT(value.trim())
    return claims ? nameFromFields('', '', '', '', [claims]) : ''
  }
  if (!isObject(value)) return ''
  const agent = isObject(value.agent_identity) ? value.agent_identity : isObject(value.agentIdentity) ? value.agentIdentity : null
  if (agent) {
    return nameFromFields(
      '',
      pathString(agent, ['email']),
      pathString(agent, ['account_id'], ['accountId']),
      pathString(agent, ['chatgpt_user_id'], ['chatgptUserId']),
      []
    )
  }
  const tokens = [
    pathString(value, ['tokens', 'id_token'], ['tokens', 'idToken'], ['id_token'], ['idToken']),
    pathString(value, ['tokens', 'access_token'], ['tokens', 'accessToken'], ['access_token'], ['accessToken'], ['token'])
  ]
  return nameFromFields(
    pathString(value, ['name'], ['user', 'name']),
    pathString(value, ['email'], ['user', 'email']),
    pathString(value, ['chatgpt_account_id'], ['chatgptAccountId'], ['account_id'], ['accountId'], ['account', 'id'], ['account', 'account_id'], ['account', 'chatgpt_account_id']),
    pathString(value, ['chatgpt_user_id'], ['chatgptUserId'], ['user_id'], ['userId'], ['user', 'id']),
    tokens.map((token) => (token ? decodeJWT(token) : null)).filter((claims): claims is JsonObject => claims !== null)
  )
}

const nameFromFields = (name: string, email: string, accountID: string, userID: string, claimsList: JsonObject[]): string => {
  for (const claims of claimsList) {
    email ||= pathString(claims, ['email'])
    const auth = isObject(claims['https://api.openai.com/auth']) ? (claims['https://api.openai.com/auth'] as JsonObject) : null
    if (auth) {
      accountID ||= pathString(auth, ['chatgpt_account_id'])
      userID ||= pathString(auth, ['chatgpt_user_id'], ['user_id'])
    }
    userID ||= pathString(claims, ['sub'])
  }
  return name || email || accountID || userID
}

export const previewCodexImport = (content: string): CodexImportPreview => {
  try {
    const values = parseValues(content)
    return { count: values.length, names: values.map(extractCodexImportName), error: '' }
  } catch (error) {
    return { count: 0, names: [], error: error instanceof Error ? error.message : String(error) }
  }
}
