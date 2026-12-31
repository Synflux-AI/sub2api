import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AccountTestModal from '../AccountTestModal.vue'

const { getAvailableModels, copyToClipboard } = vi.hoisted(() => ({
  getAvailableModels: vi.fn(),
  copyToClipboard: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      getAvailableModels
    }
  }
}))

vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({
    copyToClipboard
  })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  const messages: Record<string, string> = {
    'admin.accounts.imagePromptDefault': 'Generate a cute orange cat astronaut sticker on a clean pastel background.'
  }
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, string | number>) => {
        if (key === 'admin.accounts.imageReceived' && params?.count) {
          return `received-${params.count}`
        }
        if (key === 'admin.accounts.imagePreviewAlt' && params?.index) {
          return `test-image-${params.index}`
        }
        return messages[key] || key
      }
    })
  }
})

function createStreamResponse(lines: string[]) {
  const encoder = new TextEncoder()
  const chunks = lines.map((line) => encoder.encode(line))
  let index = 0

  return {
    ok: true,
    body: {
      getReader: () => ({
        read: vi.fn().mockImplementation(async () => {
          if (index < chunks.length) {
            return { done: false, value: chunks[index++] }
          }
          return { done: true, value: undefined }
        })
      })
    }
  } as Response
}

function mountModal(account: Record<string, unknown> = {
  id: 42,
  name: 'Gemini Image Test',
  platform: 'gemini',
  type: 'apikey',
  status: 'active'
}) {
  return mount(AccountTestModal, {
    props: {
      show: false,
      account
    } as any,
    global: {
      stubs: {
        BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
        Select: { template: '<div class="select-stub"></div>' },
        TextArea: {
          props: ['modelValue'],
          emits: ['update:modelValue'],
          template: '<textarea class="textarea-stub" :value="modelValue" @input="$emit(\'update:modelValue\', $event.target.value)" />'
        },
        Icon: true
      }
    }
  })
}

describe('AccountTestModal', () => {
  beforeEach(() => {
    getAvailableModels.mockResolvedValue([
      { id: 'gemini-2.0-flash', display_name: 'Gemini 2.0 Flash' },
      { id: 'gemini-2.5-flash-image', display_name: 'Gemini 2.5 Flash Image' },
      { id: 'gemini-3.1-flash-image', display_name: 'Gemini 3.1 Flash Image' }
    ])
    copyToClipboard.mockReset()
    Object.defineProperty(globalThis, 'localStorage', {
      value: {
        getItem: vi.fn((key: string) => (key === 'auth_token' ? 'test-token' : null)),
        setItem: vi.fn(),
        removeItem: vi.fn(),
        clear: vi.fn()
      },
      configurable: true
    })
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_start","model":"gemini-2.5-flash-image"}\n',
        'data: {"type":"image","image_url":"data:image/png;base64,QUJD","mime_type":"image/png"}\n',
        'data: {"type":"test_complete","success":true}\n'
      ])
    ) as any
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('gemini 图片模型测试会携带提示词并渲染图片预览', async () => {
    const wrapper = mountModal()
    await wrapper.setProps({ show: true })
    await flushPromises()

    const promptInput = wrapper.find('textarea.textarea-stub')
    expect(promptInput.exists()).toBe(true)
    await promptInput.setValue('draw a tiny orange cat astronaut')

    const buttons = wrapper.findAll('button')
    const startButton = buttons.find((button) => button.text().includes('admin.accounts.startTest'))
    expect(startButton).toBeTruthy()

    await startButton!.trigger('click')
    await flushPromises()
    await flushPromises()

    expect(global.fetch).toHaveBeenCalledTimes(1)
    const [, request] = (global.fetch as any).mock.calls[0]
    expect(JSON.parse(request.body)).toEqual({
      model_id: 'gemini-3.1-flash-image',
      prompt: 'draw a tiny orange cat astronaut'
    })

    const preview = wrapper.find('img[alt="test-image-1"]')
    expect(preview.exists()).toBe(true)
    expect(preview.attributes('src')).toBe('data:image/png;base64,QUJD')
  })

  it('grok 账号测试默认选择 Grok 模型', async () => {
    getAvailableModels.mockResolvedValue([
      { id: 'grok-4.3', display_name: 'Grok 4.3' },
      { id: 'grok-build-0.1', display_name: 'Grok Build 0.1' }
    ])
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_start","model":"grok-4.3"}\n',
        'data: {"type":"content","text":"ok"}\n',
        'data: {"type":"test_complete","success":true}\n'
      ])
    ) as any

    const wrapper = mountModal({
      id: 13,
      name: 'Grok Account',
      platform: 'grok',
      type: 'oauth',
      status: 'active'
    })
    await wrapper.setProps({ show: true })
    await flushPromises()

    const buttons = wrapper.findAll('button')
    const startButton = buttons.find((button) => button.text().includes('admin.accounts.startTest'))
    expect(startButton).toBeTruthy()

    await startButton!.trigger('click')
    await flushPromises()

    expect(global.fetch).toHaveBeenCalledTimes(1)
    const [, request] = (global.fetch as any).mock.calls[0]
    expect(JSON.parse(request.body)).toEqual({
      model_id: 'grok-4.3',
      prompt: '',
      mode: 'text'
    })
  })

  it('OpenAI Compact 探测会携带 compact 测试模式', async () => {
    getAvailableModels.mockResolvedValue([
      { id: 'gpt-5.4', display_name: 'GPT-5.4' }
    ])
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_complete","success":true}\n'
      ])
    ) as any

    const wrapper = mountModal({
      id: 42,
      name: 'OpenAI OAuth',
      platform: 'openai',
      type: 'oauth',
      status: 'active'
    })
    await wrapper.setProps({ show: true })
    await flushPromises()

    ;(wrapper.vm as any).selectedModelId = 'gpt-5.4'
    ;(wrapper.vm as any).testMode = 'compact'
    await (wrapper.vm as any).startTest()
    await flushPromises()

    expect(global.fetch).toHaveBeenCalledTimes(1)
    const [, request] = (global.fetch as any).mock.calls[0]
    expect(JSON.parse(request.body)).toMatchObject({
      model_id: 'gpt-5.4',
      prompt: '',
      mode: 'compact'
    })
  })

  it('OpenAI 鹈鹕测试会携带 pelican 模式并安全渲染 SVG 预览、支持复制与下载', async () => {
    getAvailableModels.mockResolvedValue([
      { id: 'gpt-5.4', display_name: 'GPT-5.4' }
    ])
    const svgPayload =
      '```svg\n<svg viewBox="0 0 320 240"><circle cx="80" cy="180" r="30" /><circle cx="240" cy="180" r="30" /></svg>\n```'
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_start","model":"gpt-5.4"}\n',
        `data: ${JSON.stringify({ type: 'content', text: svgPayload })}\n`,
        'data: {"type":"test_complete","success":true}\n'
      ])
    ) as any

    const originalCreateObjectURL = URL.createObjectURL
    const originalRevokeObjectURL = URL.revokeObjectURL
    const createObjectURLSpy = vi.fn().mockReturnValue('blob:pelican-svg')
    const revokeObjectURLSpy = vi.fn()
    Object.defineProperty(URL, 'createObjectURL', {
      value: createObjectURLSpy,
      configurable: true,
      writable: true
    })
    Object.defineProperty(URL, 'revokeObjectURL', {
      value: revokeObjectURLSpy,
      configurable: true,
      writable: true
    })
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})

    try {
      const wrapper = mountModal({
        id: 43,
        name: 'OpenAI API Key',
        platform: 'openai',
        type: 'apikey',
        status: 'active'
      })
      await wrapper.setProps({ show: true })
      await flushPromises()

      ;(wrapper.vm as any).selectedModelId = 'gpt-5.4'
      ;(wrapper.vm as any).testMode = 'pelican'
      await (wrapper.vm as any).startTest()
      await flushPromises()
      await flushPromises()

      expect(global.fetch).toHaveBeenCalledTimes(1)
      const [, request] = (global.fetch as any).mock.calls[0]
      expect(JSON.parse(request.body)).toMatchObject({
        model_id: 'gpt-5.4',
        prompt: '',
        mode: 'pelican'
      })

      const svgImg = wrapper.find('img[alt="admin.accounts.openai.pelicanPreviewAlt"]')
      expect(svgImg.exists()).toBe(true)
      expect(svgImg.attributes('src')?.startsWith('data:image/svg+xml;charset=utf-8,')).toBe(true)

      const copyBtn = wrapper
        .findAll('button')
        .find((b) => b.text().includes('admin.accounts.openai.pelicanCopySvg'))
      expect(copyBtn).toBeTruthy()
      await copyBtn!.trigger('click')
      expect(copyToClipboard).toHaveBeenCalledTimes(1)
      expect(copyToClipboard.mock.calls[0][0]).toContain('<svg')

      const downloadBtn = wrapper
        .findAll('button')
        .find((b) => b.text().includes('admin.accounts.openai.pelicanDownloadSvg'))
      expect(downloadBtn).toBeTruthy()
      await downloadBtn!.trigger('click')
      await new Promise((resolve) => setTimeout(resolve, 0))
      expect(createObjectURLSpy).toHaveBeenCalledTimes(1)
      expect(clickSpy).toHaveBeenCalledTimes(1)
      expect(revokeObjectURLSpy).toHaveBeenCalledWith('blob:pelican-svg')
    } finally {
      Object.defineProperty(URL, 'createObjectURL', {
        value: originalCreateObjectURL,
        configurable: true,
        writable: true
      })
      Object.defineProperty(URL, 'revokeObjectURL', {
        value: originalRevokeObjectURL,
        configurable: true,
        writable: true
      })
    }
  })

  it('OpenAI 鹈鹕测试未返回 SVG 时展示告警提示', async () => {
    getAvailableModels.mockResolvedValue([
      { id: 'gpt-5.4', display_name: 'GPT-5.4' }
    ])
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_start","model":"gpt-5.4"}\n',
        'data: {"type":"content","text":"hello world"}\n',
        'data: {"type":"test_complete","success":true}\n'
      ])
    ) as any

    const wrapper = mountModal({
      id: 44,
      name: 'OpenAI OAuth',
      platform: 'openai',
      type: 'oauth',
      status: 'active'
    })
    await wrapper.setProps({ show: true })
    await flushPromises()

    ;(wrapper.vm as any).selectedModelId = 'gpt-5.4'
    ;(wrapper.vm as any).testMode = 'pelican'
    await (wrapper.vm as any).startTest()
    await flushPromises()
    await flushPromises()

    expect(wrapper.text()).toContain('admin.accounts.openai.pelicanSvgMissing')
  })

  it('OpenAI 鹈鹕测试成功后优先展示后端 SSE 判定和指标', async () => {
    getAvailableModels.mockResolvedValue([
      { id: 'gpt-5.4', display_name: 'GPT-5.4' }
    ])
    const smallSvg = '<svg><circle cx="20" cy="20" r="10"/></svg>'
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_start","model":"gpt-5.4"}\n',
        `data: ${JSON.stringify({ type: 'content', text: smallSvg })}\n`,
        `data: ${JSON.stringify({
          type: 'test_complete',
          success: true,
          verdict: 'normal',
          failed_rules: [],
          svg_bytes: 10000,
          curve_commands: 80,
          primitive_count: 80,
          group_count: 12
        })}\n`
      ])
    ) as any

    const wrapper = mountModal({
      id: 47,
      name: 'OpenAI API Key',
      platform: 'openai',
      type: 'apikey',
      status: 'active'
    })
    await wrapper.setProps({ show: true })
    await flushPromises()

    ;(wrapper.vm as any).selectedModelId = 'gpt-5.4'
    ;(wrapper.vm as any).testMode = 'pelican'
    await (wrapper.vm as any).startTest()
    await flushPromises()
    await flushPromises()

    expect(wrapper.find('[data-test="pelican-verdict"]').text()).toContain('admin.accounts.openai.pelicanVerdictNormal')
    expect(wrapper.find('[data-test="pelican-metrics"]').text()).toContain('10000')
  })

  it('OpenAI 鹈鹕测试返回畸形 SVG 时展示解析失败告警且不提供复制和下载', async () => {
    getAvailableModels.mockResolvedValue([
      { id: 'gpt-5.4', display_name: 'GPT-5.4' }
    ])
    const malformedSvg = '<svg xmlns="http://www.w3.org/2000/svg"><g><script>alert(1)</script></svg>'
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_start","model":"gpt-5.4"}\n',
        `data: ${JSON.stringify({ type: 'content', text: malformedSvg })}\n`,
        'data: {"type":"test_complete","success":true}\n'
      ])
    ) as any

    const wrapper = mountModal({
      id: 46,
      name: 'OpenAI API Key',
      platform: 'openai',
      type: 'apikey',
      status: 'active'
    })
    await wrapper.setProps({ show: true })
    await flushPromises()

    ;(wrapper.vm as any).selectedModelId = 'gpt-5.4'
    ;(wrapper.vm as any).testMode = 'pelican'
    await (wrapper.vm as any).startTest()
    await flushPromises()
    await flushPromises()

    expect(wrapper.text()).toContain('admin.accounts.openai.pelicanSvgInvalid')
    expect(wrapper.find('img[alt="admin.accounts.openai.pelicanPreviewAlt"]').exists()).toBe(false)
    expect(
      wrapper.findAll('button').find((b) => b.text().includes('admin.accounts.openai.pelicanCopySvg'))
    ).toBeUndefined()
    expect(
      wrapper.findAll('button').find((b) => b.text().includes('admin.accounts.openai.pelicanDownloadSvg'))
    ).toBeUndefined()
  })

  it('OpenAI 切换到图片模型时会隐藏鹈鹕模式并回退到默认模式', async () => {
    getAvailableModels.mockResolvedValue([
      { id: 'gpt-5.4', display_name: 'GPT-5.4' },
      { id: 'gpt-image-2', display_name: 'GPT Image 2' }
    ])

    const wrapper = mountModal({
      id: 45,
      name: 'OpenAI API Key',
      platform: 'openai',
      type: 'apikey',
      status: 'active'
    })
    await wrapper.setProps({ show: true })
    await flushPromises()

    ;(wrapper.vm as any).selectedModelId = 'gpt-5.4'
    ;(wrapper.vm as any).testMode = 'pelican'
    await flushPromises()

    expect((wrapper.vm as any).openAITestModeOptions.map((o: any) => o.value)).toContain('pelican')

    ;(wrapper.vm as any).selectedModelId = 'gpt-image-2'
    await flushPromises()

    expect((wrapper.vm as any).testMode).toBe('default')
    expect((wrapper.vm as any).openAITestModeOptions.map((o: any) => o.value)).not.toContain('pelican')
  })

  it('上游模型列表为空时展示提示，并支持手动输入 OpenAI 图片模型直接测试', async () => {
    getAvailableModels.mockResolvedValue([])
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_start","model":"gpt-image-2.6-sunburst"}\n',
        'data: {"type":"image","image_url":"data:image/png;base64,QUJD","mime_type":"image/png"}\n',
        'data: {"type":"test_complete","success":true}\n'
      ])
    ) as any

    const wrapper = mount(AccountTestModal, {
      props: {
        show: false,
        account: {
          id: 99,
          name: 'OpenAI APIKey Passthrough',
          platform: 'openai',
          type: 'apikey',
          status: 'active'
        }
      } as any,
      global: {
        stubs: {
          BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
          TextArea: {
            props: ['modelValue'],
            emits: ['update:modelValue'],
            template: '<textarea class="textarea-stub" :value="modelValue" @input="$emit(\'update:modelValue\', $event.target.value)" />'
          },
          Icon: true
        }
      }
    })

    await wrapper.setProps({ show: true })
    await flushPromises()

    expect(wrapper.text()).toContain('admin.accounts.emptyTestModelsHint')

    const startButton = wrapper.findAll('button').find((btn) => btn.text().includes('admin.accounts.startTest'))!
    expect(startButton.attributes('disabled')).toBeDefined()

    // 打开模型下拉框并手动输入图片模型 ID
    const triggers = wrapper.findAll('button.select-trigger')
    expect(triggers.length).toBeGreaterThan(0)
    await triggers[0].trigger('click')
    await flushPromises()

    const searchInput = document.body.querySelector<HTMLInputElement>('.select-search-input')
    expect(searchInput).not.toBeNull()
    searchInput!.value = 'gpt-image-2.6-sunburst'
    searchInput!.dispatchEvent(new Event('input'))
    await flushPromises()

    const creatableOption = document.body.querySelector<HTMLElement>('.select-option')
    expect(creatableOption).not.toBeNull()
    creatableOption!.click()
    await flushPromises()

    // 选中 gpt-image-* 后出现生图提示词输入框并解锁开始测试按钮
    const promptInput = wrapper.find('textarea.textarea-stub')
    expect(promptInput.exists()).toBe(true)
    await promptInput.setValue('draw a sunburst poster')
    expect(startButton.attributes('disabled')).toBeUndefined()

    await startButton.trigger('click')
    await flushPromises()
    await flushPromises()

    expect(global.fetch).toHaveBeenCalledTimes(1)
    const [, request] = (global.fetch as any).mock.calls[0]
    expect(JSON.parse(request.body)).toEqual({
      model_id: 'gpt-image-2.6-sunburst',
      prompt: 'draw a sunburst poster',
      mode: 'default'
    })

    wrapper.unmount()
    document.body.innerHTML = ''
  })
})
