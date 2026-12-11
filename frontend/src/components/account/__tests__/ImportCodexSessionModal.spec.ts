import { defineComponent } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const { importCodexSessionMock } = vi.hoisted(() => ({ importCodexSessionMock: vi.fn() }))

vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn() }) }))
vi.mock('@/api/admin', () => ({ adminAPI: { accounts: { importCodexSession: importCodexSessionMock } } }))
vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

import ImportCodexSessionModal from '../ImportCodexSessionModal.vue'

const BaseDialogStub = defineComponent({
  props: { show: { type: Boolean, default: false } },
  template: '<div v-if="show"><slot /><slot name="footer" /></div>'
})

const mountModal = () =>
  mount(ImportCodexSessionModal, {
    props: { show: false, proxies: [{ id: 5 }] as never, groups: [{ id: 9 }] as never },
    global: {
      stubs: { BaseDialog: BaseDialogStub, ProxySelector: true, GroupSelector: true, Select: true, ModelWhitelistSelector: true }
    }
  })

describe('ImportCodexSessionModal', () => {
  beforeEach(() => {
    localStorage.clear()
    importCodexSessionMock.mockReset()
  })

  it('restores saved prefs without stale ids, syncs upstream models and shows an edit entry per account', async () => {
    localStorage.setItem(
      'codex-json-import-prefs',
      JSON.stringify({ proxy_id: 404, group_ids: [9, 404], concurrency: 8, codex_fingerprint_mode: 'device', sync_upstream_models: true })
    )
    importCodexSessionMock.mockResolvedValue({
      total: 1, created: 1, updated: 0, skipped: 0, failed: 0,
      items: [{ index: 1, name: 'a@x.com', action: 'created', account_id: 42, synced_models_count: 12 }]
    })
    const wrapper = mountModal()
    await wrapper.setProps({ show: true })

    await wrapper.find('button.btn-secondary.btn-sm').trigger('click')
    await wrapper.find('textarea').setValue(JSON.stringify([{ accessToken: 't', email: 'a@x.com' }]))
    expect((wrapper.find('input[type="text"]').element as HTMLInputElement).value).toBe('a@x.com')

    await wrapper.find('form').trigger('submit')
    await flushPromises()

    expect(importCodexSessionMock).toHaveBeenCalledWith(expect.objectContaining({
      name: 'a@x.com',
      proxy_id: null,
      group_ids: [9],
      concurrency: 8,
      extra: { codex_fingerprint_mode: 'device' },
      sync_upstream_models: true,
      credential_extras: undefined
    }))
    expect(wrapper.find('[data-testid="codex-import-result"]').text()).toContain('a@x.com')
    await wrapper.find('[data-testid="codex-import-result"] button').trigger('click')
    expect(wrapper.emitted('edit')).toEqual([[42]])
    expect(wrapper.emitted('imported')).toHaveLength(1)
  })
})
