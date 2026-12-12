// 本地预解析 Codex session / auth.json / sub2api 导出 JSON，规则对齐后端
// parseCodexSessionImportContent、normalizeCodexImportEntry 与 buildCodexImportAccountName
//（email -> name -> account_id -> user_id），用于计数、展示名称与邮箱、预填账号名。

export interface CodexImportPreviewItem {
  index: number
  name: string
  email: string
  accountId: string
  userId: string
  suggestedName: string
}

export interface CodexImportPreview {
  count: number
  names: string[]
  items: CodexImportPreviewItem[]
  error: string
}

type JsonObject = Record<string, unknown>

const DIRECT_CREDENTIAL_KEYS = [
  'access_token',
  'accessToken',
  'token',
  'refresh_token',
  'refreshToken',
  'rt',
  'id_token',
  'idToken',
  'tokens',
  'credentials',
  'agent_identity',
  'agentIdentity',
  'auth_mode',
  'authMode'
] as const

const isObject = (value: unknown): value is JsonObject =>
  typeof value === 'object' && value !== null && !Array.isArray(value)

const looksLikeJSON = (text: string) => /^[[{]/.test(text)

const hasDirectCredentialFields = (obj: JsonObject): boolean =>
  DIRECT_CREDENTIAL_KEYS.some((key) => obj[key] !== undefined && obj[key] !== null)

const unwrapContainer = (obj: JsonObject): unknown[] | null => {
  if (hasDirectCredentialFields(obj)) return null
  if (Array.isArray(obj.accounts)) return obj.accounts
  if (Array.isArray(obj.items)) return obj.items
  if (Array.isArray(obj.data)) return obj.data
  if (isObject(obj.data) && Array.isArray(obj.data.accounts)) return obj.data.accounts
  return null
}

const flatten = (value: unknown): unknown[] => {
  if (Array.isArray(value)) return value.flatMap(flatten)
  if (isObject(value)) {
    const unwrapped = unwrapContainer(value)
    if (unwrapped) return unwrapped.flatMap(flatten)
  }
  return [value]
}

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
  const parts = token.split('.')
  if (parts.length !== 3 || !parts[1]) return null
  const segment = parts[1]
  try {
    const base64 = segment.replace(/-/g, '+').replace(/_/g, '/').padEnd(Math.ceil(segment.length / 4) * 4, '=')
    const bytes = Uint8Array.from(atob(base64), (c) => c.charCodeAt(0))
    const claims = JSON.parse(new TextDecoder().decode(bytes))
    return isObject(claims) ? claims : null
  } catch {
    return null
  }
}

// 对齐后端 json.Decoder：按顶层括号切出连续的多段 JSON（如 cat a.json b.json 或单行 {...}{...}）。
const parseJSONStream = (text: string): unknown[] => {
  const values: unknown[] = []
  let depth = 0
  let start = -1
  let inString = false
  for (let i = 0; i < text.length; i++) {
    const ch = text[i]
    if (inString) {
      if (ch === '\\') i++
      else if (ch === '"') inString = false
      continue
    }
    if (ch === '"') inString = true
    else if (ch === '{' || ch === '[') {
      if (depth++ === 0) start = i
    } else if (ch === '}' || ch === ']') {
      if (--depth === 0) values.push(JSON.parse(text.slice(start, i + 1)))
    } else if (depth === 0 && ch.trim()) {
      throw new SyntaxError(`Unexpected token ${ch} in JSON at position ${i}`)
    }
  }
  if (depth !== 0 || inString) throw new SyntaxError('Unexpected end of JSON input')
  return values.flatMap(flatten)
}

const stripLeadingBOM = (text: string) => text.trim().replace(/^\uFEFF/, '').trim()

const parseValues = (content: string): unknown[] => {
  const trimmed = stripLeadingBOM(content)
  if (!trimmed) return []
  if (looksLikeJSON(trimmed)) {
    try {
      return parseJSONStream(trimmed)
    } catch (error) {
      if (!trimmed.includes('\n')) throw error
    }
  }
  return trimmed
    .split('\n')
    .map(stripLeadingBOM)
    .filter(Boolean)
    .flatMap((line) => (looksLikeJSON(line) ? parseJSONStream(line) : [line]))
}

const buildItemFromFields = (
  index: number,
  name: string,
  email: string,
  accountId: string,
  userId: string,
  claimsList: JsonObject[]
): CodexImportPreviewItem => {
  for (const claims of claimsList) {
    const profile = isObject(claims['https://api.openai.com/profile'])
      ? (claims['https://api.openai.com/profile'] as JsonObject)
      : null
    name ||= pathString(claims, ['name']) || (profile ? pathString(profile, ['name']) : '')
    email ||= pathString(claims, ['email']) || (profile ? pathString(profile, ['email']) : '')
    const auth = isObject(claims['https://api.openai.com/auth'])
      ? (claims['https://api.openai.com/auth'] as JsonObject)
      : null
    if (auth) {
      accountId ||= pathString(auth, ['chatgpt_account_id'])
      userId ||= pathString(auth, ['chatgpt_user_id'], ['user_id'])
    }
    userId ||= pathString(claims, ['sub'])
  }
  const suggestedName = email || name || accountId || userId
  return { index, name, email, accountId, userId, suggestedName }
}

export const extractCodexImportItem = (value: unknown, index = 1): CodexImportPreviewItem => {
  if (typeof value === 'string') {
    const claims = decodeJWT(value.trim())
    return buildItemFromFields(index, '', '', '', '', claims ? [claims] : [])
  }
  if (!isObject(value)) {
    return { index, name: '', email: '', accountId: '', userId: '', suggestedName: '' }
  }
  const explicitName = pathString(
    value,
    ['name'],
    ['user', 'name'],
    ['account', 'name'],
    ['account_name'],
    ['accountName']
  )
  const agent = isObject(value.agent_identity)
    ? value.agent_identity
    : isObject(value.agentIdentity)
      ? value.agentIdentity
      : null
  const authMode = pathString(
    value,
    ['auth_mode'],
    ['authMode'],
    ['credentials', 'auth_mode'],
    ['credentials', 'authMode']
  ).toLowerCase()
  if (agent || authMode === 'agent_identity') {
    const target =
      agent ??
      (isObject(value.credentials) &&
      pathString(value.credentials, ['auth_mode'], ['authMode']).toLowerCase() === 'agent_identity'
        ? value.credentials
        : value)
    return buildItemFromFields(
      index,
      explicitName,
      pathString(target, ['email']),
      pathString(target, ['chatgpt_account_id'], ['chatgptAccountId'], ['account_id'], ['accountId']),
      pathString(target, ['chatgpt_user_id'], ['chatgptUserId']),
      []
    )
  }
  const tokens = [
    pathString(
      value,
      ['tokens', 'id_token'],
      ['tokens', 'idToken'],
      ['credentials', 'id_token'],
      ['credentials', 'idToken'],
      ['auth', 'id_token'],
      ['auth', 'idToken'],
      ['session', 'id_token'],
      ['session', 'idToken'],
      ['id_token'],
      ['idToken']
    ),
    pathString(
      value,
      ['tokens', 'access_token'],
      ['tokens', 'accessToken'],
      ['credentials', 'access_token'],
      ['credentials', 'accessToken'],
      ['auth', 'access_token'],
      ['auth', 'accessToken'],
      ['session', 'access_token'],
      ['session', 'accessToken'],
      ['access_token'],
      ['accessToken'],
      ['token']
    )
  ]
  return buildItemFromFields(
    index,
    explicitName,
    pathString(
      value,
      ['email'],
      ['user', 'email'],
      ['account', 'email'],
      ['tokens', 'email'],
      ['credentials', 'email'],
      ['auth', 'email']
    ),
    pathString(
      value,
      ['chatgpt_account_id'],
      ['chatgptAccountId'],
      ['account_id'],
      ['accountId'],
      ['tokens', 'chatgpt_account_id'],
      ['tokens', 'chatgptAccountId'],
      ['tokens', 'account_id'],
      ['tokens', 'accountId'],
      ['credentials', 'chatgpt_account_id'],
      ['credentials', 'chatgptAccountId'],
      ['credentials', 'account_id'],
      ['credentials', 'accountId'],
      ['account', 'id'],
      ['account', 'account_id'],
      ['account', 'chatgpt_account_id']
    ),
    pathString(
      value,
      ['chatgpt_user_id'],
      ['chatgptUserId'],
      ['user_id'],
      ['userId'],
      ['user', 'id'],
      ['tokens', 'chatgpt_user_id'],
      ['tokens', 'chatgptUserId'],
      ['tokens', 'user_id'],
      ['tokens', 'userId'],
      ['credentials', 'chatgpt_user_id'],
      ['credentials', 'chatgptUserId'],
      ['credentials', 'user_id'],
      ['credentials', 'userId']
    ),
    tokens
      .map((token) => (token ? decodeJWT(token) : null))
      .filter((claims): claims is JsonObject => claims !== null)
  )
}

export const extractCodexImportName = (value: unknown): string => extractCodexImportItem(value, 1).suggestedName

export const parseNonNegativePriority = (value: unknown): number | null => {
  if (typeof value === 'string') {
    const trimmed = value.trim()
    if (!/^\d+$/.test(trimmed)) return null
    const parsed = Number(trimmed)
    return Number.isSafeInteger(parsed) && parsed >= 0 ? parsed : null
  }
  if (typeof value === 'number') {
    return Number.isSafeInteger(value) && value >= 0 ? value : null
  }
  return null
}

export const previewCodexImport = (content: string): CodexImportPreview => {
  try {
    const values = parseValues(content)
    const items = values.map((value, idx) => extractCodexImportItem(value, idx + 1))
    return {
      count: items.length,
      names: items.map((item) => item.suggestedName),
      items,
      error: ''
    }
  } catch (error) {
    return {
      count: 0,
      names: [],
      items: [],
      error: error instanceof Error ? error.message : String(error)
    }
  }
}
