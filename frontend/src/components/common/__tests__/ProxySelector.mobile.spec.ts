import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import ProxySelector from '../ProxySelector.vue'
import type { Proxy } from '@/types'

vi.mock('@/api/admin', () => ({ adminAPI: { proxies: { testProxy: vi.fn() } } }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
enableAutoUnmount(afterEach)

const originalInnerWidth = window.innerWidth
const originalInnerHeight = window.innerHeight
const originalVisualViewport = window.visualViewport
const originalMaxTouchPoints = navigator.maxTouchPoints

const makeProxies = (count: number): Proxy[] =>
  Array.from({ length: count }, (_, i) => ({
    id: i + 1,
    name: `Proxy ${i + 1}`,
    host: `10.0.0.${i + 1}`,
    port: 8080,
    protocol: 'http',
    username: null,
    status: 'active',
    expires_at: null
  } as Proxy))

afterEach(() => {
  document.body.innerHTML = ''
  Object.defineProperty(window, 'innerWidth', { configurable: true, value: originalInnerWidth })
  Object.defineProperty(window, 'innerHeight', { configurable: true, value: originalInnerHeight })
  Object.defineProperty(window, 'visualViewport', { configurable: true, value: originalVisualViewport })
  Object.defineProperty(navigator, 'maxTouchPoints', { configurable: true, value: originalMaxTouchPoints })
  vi.restoreAllMocks()
})

describe('ProxySelector mobile viewport & teleport behavior', () => {
  it('teleports dropdown to body with fixed positioning and caps maxHeight to visualViewport', async () => {
    Object.defineProperty(window, 'innerWidth', { configurable: true, value: 390 })
    Object.defineProperty(window, 'innerHeight', { configurable: true, value: 844 })
    Object.defineProperty(window, 'visualViewport', {
      configurable: true,
      value: {
        width: 390,
        height: 420,
        offsetTop: 0,
        offsetLeft: 0,
        scale: 1,
        addEventListener: vi.fn(),
        removeEventListener: vi.fn()
      }
    })

    // Trigger near the bottom of the 420px visible viewport -> should flip above
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue({
      x: 16,
      y: 320,
      top: 320,
      bottom: 364,
      left: 16,
      right: 374,
      width: 358,
      height: 44,
      toJSON: () => ({})
    })

    const wrapper = mount(ProxySelector, {
      attachTo: document.body,
      props: { modelValue: null, proxies: makeProxies(20) },
      global: { stubs: { Icon: true } }
    })

    await wrapper.get('.select-trigger').trigger('click')
    await nextTick()

    const dropdown = document.body.querySelector<HTMLElement>('.select-dropdown')
    expect(dropdown).not.toBeNull()
    expect(dropdown!.style.position).toBe('fixed')
    expect(dropdown!.style.width).toBe('358px')
    // Flipped above because spaceAbove (308px) > spaceBelow (44px)
    expect(dropdown!.style.bottom).toBe(`${844 - 320 + 4}px`)
    expect(dropdown!.style.maxHeight).toBe('308px')
    expect(dropdown!.querySelectorAll('.select-option')).toHaveLength(21)
  })

  it('does not auto-focus the search input on mobile touch devices', async () => {
    Object.defineProperty(navigator, 'maxTouchPoints', { configurable: true, value: 5 })

    const wrapper = mount(ProxySelector, {
      attachTo: document.body,
      props: { modelValue: null, proxies: makeProxies(5) },
      global: { stubs: { Icon: true } }
    })

    await wrapper.get('.select-trigger').trigger('click')
    await nextTick()

    const searchInput = document.body.querySelector<HTMLInputElement>('.select-search-input')
    expect(searchInput).not.toBeNull()
    expect(document.activeElement).not.toBe(searchInput)
  })

  it('stays open when interacting inside the teleported dropdown and closes on outside click', async () => {
    const wrapper = mount(ProxySelector, {
      attachTo: document.body,
      props: { modelValue: null, proxies: makeProxies(3) },
      global: { stubs: { Icon: true, Transition: true } }
    })

    await wrapper.get('.select-trigger').trigger('click')
    await nextTick()

    const searchInput = document.body.querySelector<HTMLInputElement>('.select-search-input')!
    searchInput.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    await nextTick()
    expect(document.body.querySelector('.select-dropdown')).not.toBeNull()

    document.body.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    await nextTick()
    expect(document.body.querySelector('.select-dropdown')).toBeNull()
  })

  it('expands compact table dropdown to dropdownMinWidth while clamping inside viewport', async () => {
    Object.defineProperty(window, 'innerWidth', { configurable: true, value: 1200 })
    Object.defineProperty(window, 'innerHeight', { configurable: true, value: 800 })
    Object.defineProperty(window, 'visualViewport', {
      configurable: true,
      value: {
        width: 1200,
        height: 800,
        offsetTop: 0,
        offsetLeft: 0,
        scale: 1,
        addEventListener: vi.fn(),
        removeEventListener: vi.fn()
      }
    })

    // Trigger near right edge of viewport -> dropdown expands to 340px and shifts left to avoid clipping
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue({
      x: 960,
      y: 200,
      top: 200,
      bottom: 232,
      left: 960,
      right: 1160,
      width: 200,
      height: 32,
      toJSON: () => ({})
    })

    const wrapper = mount(ProxySelector, {
      attachTo: document.body,
      props: { modelValue: null, proxies: makeProxies(3), size: 'sm', dropdownMinWidth: 340 },
      global: { stubs: { Icon: true, Transition: true } }
    })

    expect(wrapper.get('.select-trigger').classes()).toContain('select-trigger-sm')
    await wrapper.get('.select-trigger').trigger('click')
    await nextTick()

    const dropdown = document.body.querySelector<HTMLElement>('.select-dropdown')!
    expect(dropdown.style.width).toBe('340px')
    // viewportRight (1192) - width (340) = 852
    expect(dropdown.style.left).toBe('852px')
  })
})
