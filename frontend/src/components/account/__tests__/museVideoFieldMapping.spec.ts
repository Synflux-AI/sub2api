import { describe, expect, it } from 'vitest'
import {
  applyMuseVideoFieldMapping,
  emptyMuseVideoFieldMapping,
  readMuseVideoFieldMapping,
  validateMuseVideoFieldMapping
} from '../museVideoFieldMapping'

describe('museVideoFieldMapping', () => {
  it('round-trips extra and drops empty rows', () => {
    const state = readMuseVideoFieldMapping({
      video_request_field_map: { aspect_ratio: 'ratio' },
      video_response_field_map: { status: 'data.state' },
      video_status_value_map: { SUCCESS: 'completed', bad: 1 }
    })
    expect(state.request).toEqual([{ from: 'aspect_ratio', to: 'ratio' }])
    expect(state.status).toEqual([{ from: 'SUCCESS', to: 'completed' }])

    state.request.push({ from: '  ', to: '' })
    const extra: Record<string, unknown> = { other: true }
    applyMuseVideoFieldMapping(extra, state, true)
    expect(extra).toEqual({
      other: true,
      video_request_field_map: { aspect_ratio: 'ratio' },
      video_response_field_map: { status: 'data.state' },
      video_status_value_map: { SUCCESS: 'completed' }
    })
  })

  it('removes mapping keys when empty or when the capability is off', () => {
    const extra: Record<string, unknown> = { video_request_field_map: { a: 'b' }, video_status_value_map: { OK: 'completed' } }
    applyMuseVideoFieldMapping(extra, emptyMuseVideoFieldMapping(), true)
    expect(extra).toEqual({})

    const withValues: Record<string, unknown> = {}
    applyMuseVideoFieldMapping(withValues, readMuseVideoFieldMapping({ video_request_field_map: { a: 'b' } }), false)
    expect(withValues).toEqual({})
  })

  it('validates with the same rules as the backend', () => {
    const ok = readMuseVideoFieldMapping({
      video_request_field_map: { aspect_ratio: 'input.ratio' },
      video_response_field_map: { id: 'data.task_id' },
      video_status_value_map: { '2': 'in_progress' }
    })
    expect(validateMuseVideoFieldMapping(ok)).toBeNull()

    const cases: [Parameters<typeof readMuseVideoFieldMapping>[0], string][] = [
      [{ video_request_field_map: { 'a.b': 'c' } }, 'requestSource'],
      [{ video_request_field_map: { aspect_ratio: 'data.*' } }, 'requestTarget'],
      [{ video_request_field_map: { model: 'm' } }, 'requestModel'],
      [{ video_request_field_map: { a: 'x', b: 'x' } }, 'requestDuplicateTarget'],
      [{ video_response_field_map: { url: 'data.url' } }, 'responseField'],
      [{ video_response_field_map: { status: 'data|x' } }, 'responsePath'],
      [{ video_status_value_map: { OK: 'done' } }, 'statusTarget'],
      [{ video_status_value_map: { ok: 'completed', OK: 'failed' } }, 'statusDuplicate']
    ]
    for (const [extra, key] of cases) {
      expect(validateMuseVideoFieldMapping(readMuseVideoFieldMapping(extra))?.key).toBe(key)
    }
  })
})
