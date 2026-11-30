// Muse 视频接入的账号级字段映射：请求字段映射、响应字段映射、状态值映射。
// 存放在账号 extra 中，均为可选；规则与后端 ValidateMuseVideoFieldMappingExtra 保持一致。

export const MUSE_VIDEO_REQUEST_FIELD_MAP_KEY = 'video_request_field_map'
export const MUSE_VIDEO_RESPONSE_FIELD_MAP_KEY = 'video_response_field_map'
export const MUSE_VIDEO_STATUS_VALUE_MAP_KEY = 'video_status_value_map'

export const MUSE_VIDEO_STANDARD_REQUEST_FIELDS = [
  'prompt',
  'duration',
  'resolution',
  'aspect_ratio',
  'reference_images',
  'reference_videos',
  'reference_audios',
  'input_reference',
  'last_frame'
] as const

export const MUSE_VIDEO_STANDARD_RESPONSE_FIELDS = [
  'id',
  'status',
  'progress',
  'seconds',
  'error.code',
  'error.message'
] as const

export const MUSE_VIDEO_STANDARD_STATUSES = ['queued', 'in_progress', 'completed', 'failed'] as const

export interface MuseVideoMappingRow {
  from: string
  to: string
}

export interface MuseVideoFieldMappingState {
  request: MuseVideoMappingRow[]
  response: MuseVideoMappingRow[]
  status: MuseVideoMappingRow[]
}

export type MuseVideoFieldMappingError =
  | { key: 'requestSource'; value: string }
  | { key: 'requestTarget'; value: string }
  | { key: 'requestModel'; value: string }
  | { key: 'requestDuplicateTarget'; value: string }
  | { key: 'responseField'; value: string }
  | { key: 'responsePath'; value: string }
  | { key: 'statusValue'; value: string }
  | { key: 'statusTarget'; value: string }
  | { key: 'statusDuplicate'; value: string }

const PATH_SEGMENT = /^[A-Za-z0-9_-]+$/
const MAX_PATH_LEN = 128
const MAX_STATUS_LEN = 64

const isValidPath = (path: string, allowNested: boolean): boolean => {
  if (!path || path.length > MAX_PATH_LEN) return false
  const segments = path.split('.')
  if (!allowNested && segments.length > 1) return false
  return segments.every((seg) => PATH_SEGMENT.test(seg))
}

export const emptyMuseVideoFieldMapping = (): MuseVideoFieldMappingState => ({
  request: [],
  response: [],
  status: []
})

const readRows = (raw: unknown): MuseVideoMappingRow[] => {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return []
  return Object.entries(raw as Record<string, unknown>)
    .filter(([, v]) => typeof v === 'string')
    .map(([from, to]) => ({ from, to: to as string }))
}

export const readMuseVideoFieldMapping = (
  extra?: Record<string, unknown> | null
): MuseVideoFieldMappingState => ({
  request: readRows(extra?.[MUSE_VIDEO_REQUEST_FIELD_MAP_KEY]),
  response: readRows(extra?.[MUSE_VIDEO_RESPONSE_FIELD_MAP_KEY]),
  status: readRows(extra?.[MUSE_VIDEO_STATUS_VALUE_MAP_KEY])
})

const filledRows = (rows: MuseVideoMappingRow[]) =>
  rows
    .map((row) => ({ from: row.from.trim(), to: row.to.trim() }))
    .filter((row) => row.from !== '' || row.to !== '')

// validateMuseVideoFieldMapping 返回第一处错误；全部合法时返回 null。空行忽略。
export const validateMuseVideoFieldMapping = (
  state: MuseVideoFieldMappingState
): MuseVideoFieldMappingError | null => {
  const targets = new Set<string>()
  for (const row of filledRows(state.request)) {
    if (row.from === 'model' || row.to === 'model' || row.to.startsWith('model.')) {
      return { key: 'requestModel', value: row.from || row.to }
    }
    if (!isValidPath(row.from, false)) return { key: 'requestSource', value: row.from }
    if (!isValidPath(row.to, true)) return { key: 'requestTarget', value: row.to }
    if (targets.has(row.to)) return { key: 'requestDuplicateTarget', value: row.to }
    targets.add(row.to)
  }
  for (const row of filledRows(state.response)) {
    if (!(MUSE_VIDEO_STANDARD_RESPONSE_FIELDS as readonly string[]).includes(row.from)) {
      return { key: 'responseField', value: row.from }
    }
    if (!isValidPath(row.to, true)) return { key: 'responsePath', value: row.to }
  }
  const seen = new Set<string>()
  for (const row of filledRows(state.status)) {
    if (!row.from || row.from.length > MAX_STATUS_LEN) return { key: 'statusValue', value: row.from }
    if (!(MUSE_VIDEO_STANDARD_STATUSES as readonly string[]).includes(row.to)) {
      return { key: 'statusTarget', value: row.from }
    }
    const lower = row.from.toLowerCase()
    if (seen.has(lower)) return { key: 'statusDuplicate', value: row.from }
    seen.add(lower)
  }
  return null
}

const toObject = (rows: MuseVideoMappingRow[]): Record<string, string> => {
  const out: Record<string, string> = {}
  for (const row of filledRows(rows)) out[row.from] = row.to
  return out
}

// applyMuseVideoFieldMapping 把映射写入 extra；某类映射为空时删除对应键。
// enabled=false（未勾选 Muse 视频能力）时清除全部映射。
export const applyMuseVideoFieldMapping = (
  extra: Record<string, unknown>,
  state: MuseVideoFieldMappingState,
  enabled: boolean
): void => {
  const entries: [string, MuseVideoMappingRow[]][] = [
    [MUSE_VIDEO_REQUEST_FIELD_MAP_KEY, state.request],
    [MUSE_VIDEO_RESPONSE_FIELD_MAP_KEY, state.response],
    [MUSE_VIDEO_STATUS_VALUE_MAP_KEY, state.status]
  ]
  for (const [key, rows] of entries) {
    const obj = enabled ? toObject(rows) : {}
    if (Object.keys(obj).length > 0) {
      extra[key] = obj
    } else {
      delete extra[key]
    }
  }
}
