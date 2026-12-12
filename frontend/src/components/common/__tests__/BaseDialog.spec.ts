import { afterEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import BaseDialog from '../BaseDialog.vue'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({ t: (key: string) => key })
}))

const originalInnerHeight = window.innerHeight
const originalInnerWidth = window.innerWidth
const originalVisualViewport = window.visualViewport

function createMockVisualViewport(initial: {
  width: number
  height: number
  offsetTop?: number
  offsetLeft?: number
  scale?: number
}) {
  const listeners = new Map<string, Set<EventListener>>()
  const vv = {
    width: initial.width,
    height: initial.height,
    offsetTop: initial.offsetTop ?? 0,
    offsetLeft: initial.offsetLeft ?? 0,
    scale: initial.scale ?? 1,
    addEventListener: vi.fn((type: string, cb: EventListener) => {
      if (!listeners.has(type)) listeners.set(type, new Set())
      listeners.get(type)!.add(cb)
    }),
    removeEventListener: vi.fn((type: string, cb: EventListener) => {
      listeners.get(type)?.delete(cb)
    }),
    dispatch(type: string) {
      listeners.get(type)?.forEach((cb) => cb(new Event(type)))
    }
  }
  Object.defineProperty(window, 'visualViewport', {
    configurable: true,
    value: vv
  })
  return vv
}

describe('BaseDialog', () => {
  afterEach(() => {
    document.body.innerHTML = ''
    document.body.classList.remove('modal-open')
    Object.defineProperty(window, 'innerHeight', { configurable: true, value: originalInnerHeight })
    Object.defineProperty(window, 'innerWidth', { configurable: true, value: originalInnerWidth })
    Object.defineProperty(window, 'visualViewport', { configurable: true, value: originalVisualViewport })
  })

  it('resets body scroll position when reopened', async () => {
    const wrapper = mount(BaseDialog, {
      attachTo: document.body,
      props: { show: false, title: 'Details' },
      slots: { default: '<div style="height: 2000px">content</div>' },
      global: { stubs: { Icon: true } }
    })

    await wrapper.setProps({ show: true })
    await nextTick()
    const body = document.body.querySelector<HTMLElement>('.modal-body')
    expect(body).not.toBeNull()
    body!.scrollTop = 480

    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })
    await nextTick()

    expect(document.body.querySelector<HTMLElement>('.modal-body')?.scrollTop).toBe(0)
    wrapper.unmount()
  })

  it('syncs overlay height and compact mode when mobile soft keyboard shrinks visualViewport', async () => {
    Object.defineProperty(window, 'innerWidth', { configurable: true, value: 390 })
    Object.defineProperty(window, 'innerHeight', { configurable: true, value: 844 })
    const vv = createMockVisualViewport({ width: 390, height: 844, offsetTop: 0 })

    const wrapper = mount(BaseDialog, {
      attachTo: document.body,
      props: { show: true, title: 'Edit Account' },
      slots: { default: '<input type="text" />' },
      global: { stubs: { Icon: true } }
    })
    await nextTick()

    const overlay = document.body.querySelector<HTMLElement>('.modal-overlay')!
    expect(overlay.style.height).toBe('')
    expect(overlay.classList.contains('modal-overlay--compact')).toBe(false)

    // Simulate soft keyboard opening on iOS Safari (visualViewport shrinks & shifts)
    vv.height = 420
    vv.offsetTop = 24
    vv.dispatch('resize')
    await nextTick()

    expect(overlay.style.top).toBe('24px')
    expect(overlay.style.bottom).toBe('auto')
    expect(overlay.style.height).toBe('420px')
    expect(overlay.classList.contains('modal-overlay--compact')).toBe(true)

    // Closing keyboard restores normal CSS layout
    vv.height = 844
    vv.offsetTop = 0
    vv.dispatch('resize')
    await nextTick()

    expect(overlay.style.height).toBe('')
    expect(overlay.classList.contains('modal-overlay--compact')).toBe(false)

    // Closing dialog detaches visualViewport listeners
    await wrapper.setProps({ show: false })
    expect(vv.removeEventListener).toHaveBeenCalledWith('resize', expect.any(Function))
    expect(vv.removeEventListener).toHaveBeenCalledWith('scroll', expect.any(Function))
    wrapper.unmount()
  })

  it('ignores visualViewport resize while user is pinch-zoomed', async () => {
    Object.defineProperty(window, 'innerWidth', { configurable: true, value: 390 })
    Object.defineProperty(window, 'innerHeight', { configurable: true, value: 844 })
    const vv = createMockVisualViewport({ width: 200, height: 420, offsetTop: 50, scale: 2 })

    const wrapper = mount(BaseDialog, {
      attachTo: document.body,
      props: { show: true, title: 'Edit Account' },
      global: { stubs: { Icon: true } }
    })
    await nextTick()

    const overlay = document.body.querySelector<HTMLElement>('.modal-overlay')!
    expect(overlay.style.height).toBe('')
    expect(overlay.classList.contains('modal-overlay--compact')).toBe(false)
    expect(vv.addEventListener).toHaveBeenCalled()
    wrapper.unmount()
  })
})
