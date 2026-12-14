import type { GroupModelRateRule, GroupModelRateRuleMode } from '@/types'

export interface ModelRateRuleDraft {
  id: string
  modelsInput: string
  mode: GroupModelRateRuleMode
  multiplier: number | string | null
}

export type ModelRateRuleModelsError = 'modelsRequired' | 'pureWildcard'
export type ModelRateRuleMultiplierError = 'multiplierInvalid'

export interface ModelRateRuleRowError {
  models?: ModelRateRuleModelsError
  multiplier?: ModelRateRuleMultiplierError
}

export interface ParsedModelRateRulePatterns {
  patterns: string[]
  hasPureWildcard: boolean
}

export interface ScaleRatePreview {
  base: string
  factor: string
  effective: string
}

let draftCounter = 0

function nextDraftId(): string {
  draftCounter += 1
  return `mrr-${draftCounter}`
}

export function createEmptyModelRateRuleDraft(id?: string): ModelRateRuleDraft {
  return {
    id: id ?? nextDraftId(),
    modelsInput: '',
    mode: 'fixed',
    multiplier: 1
  }
}

export function parseModelRateRulePatterns(input: string): ParsedModelRateRulePatterns {
  const rawParts = input.split(/[,，]/)
  const patterns: string[] = []
  const seen = new Set<string>()
  let hasPureWildcard = false

  for (const raw of rawParts) {
    const trimmed = raw.trim()
    if (!trimmed) continue
    const collapsed = trimmed.replace(/\*+/g, '*')
    if (collapsed.replace(/\*/g, '') === '') {
      hasPureWildcard = true
      continue
    }
    const dedupeKey = collapsed.toLowerCase()
    if (seen.has(dedupeKey)) continue
    seen.add(dedupeKey)
    patterns.push(collapsed)
  }

  return { patterns, hasPureWildcard }
}

export function parseModelRateRuleMultiplier(
  value: number | string | null | undefined
): number | null {
  if (value === null || value === undefined || value === '') {
    return null
  }
  if (typeof value === 'string' && value.trim() === '') {
    return null
  }
  const num = typeof value === 'number' ? value : Number(value)
  if (!Number.isFinite(num) || num < 0) {
    return null
  }
  return num
}

export function validateModelRateRuleDraft(
  draft: ModelRateRuleDraft
): ModelRateRuleRowError {
  const error: ModelRateRuleRowError = {}
  const { patterns, hasPureWildcard } = parseModelRateRulePatterns(draft.modelsInput)
  if (hasPureWildcard) {
    error.models = 'pureWildcard'
  } else if (patterns.length === 0) {
    error.models = 'modelsRequired'
  }
  if (parseModelRateRuleMultiplier(draft.multiplier) === null) {
    error.multiplier = 'multiplierInvalid'
  }
  return error
}

export function validateModelRateRuleDrafts(
  drafts: ModelRateRuleDraft[]
): Record<string, ModelRateRuleRowError> {
  const errors: Record<string, ModelRateRuleRowError> = {}
  for (const draft of drafts) {
    const rowError = validateModelRateRuleDraft(draft)
    if (rowError.models || rowError.multiplier) {
      errors[draft.id] = rowError
    }
  }
  return errors
}

export function modelRateRulesToDrafts(
  rules?: GroupModelRateRule[] | null
): ModelRateRuleDraft[] {
  if (!rules || rules.length === 0) return []
  return rules.map((rule) => ({
    id: nextDraftId(),
    modelsInput: (rule.models ?? []).join(', '),
    mode: rule.mode === 'scale' ? 'scale' : 'fixed',
    multiplier: rule.multiplier
  }))
}

export function modelRateRulesToAPI(
  drafts: ModelRateRuleDraft[]
): GroupModelRateRule[] {
  if (!drafts || drafts.length === 0) return []
  return drafts.map((draft) => {
    const { patterns } = parseModelRateRulePatterns(draft.modelsInput)
    const multiplier = parseModelRateRuleMultiplier(draft.multiplier) ?? 0
    return {
      models: patterns,
      mode: draft.mode === 'scale' ? 'scale' : 'fixed',
      multiplier
    }
  })
}

export function formatRateMultiplierNumber(value: number): string {
  if (!Number.isFinite(value)) return '0'
  return Number(value.toFixed(6)).toString()
}

export function computeScaleEffectiveMultiplier(
  groupRateMultiplier: number | string | null | undefined,
  ruleMultiplier: number | string | null | undefined
): ScaleRatePreview | null {
  const factor = parseModelRateRuleMultiplier(ruleMultiplier)
  if (factor === null) return null
  const parsedBase = parseModelRateRuleMultiplier(groupRateMultiplier)
  const base = parsedBase !== null ? parsedBase : 1
  return {
    base: formatRateMultiplierNumber(base),
    factor: formatRateMultiplierNumber(factor),
    effective: formatRateMultiplierNumber(base * factor)
  }
}
