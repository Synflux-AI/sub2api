export interface PelicanSvgResult {
  status: 'ok' | 'missing' | 'invalid'
  rawSvg: string
  sanitizedSvg: string
  dataUrl: string
  error?: string
}

const FENCED_BLOCK_RE = /```(?:svg|xml|html)?\s*\n?([\s\S]*?)```/gi
const DANGEROUS_TAG_NAMES = new Set(['script', 'foreignobject', 'iframe', 'object', 'embed'])
const URL_ATTR_NAMES = new Set(['href', 'xlink:href', 'src', 'action', 'formaction'])

function extractBalancedSvg(input: string): string {
  const lower = input.toLowerCase()
  let searchFrom = 0

  while (searchFrom < input.length) {
    const start = lower.indexOf('<svg', searchFrom)
    if (start === -1) return ''

    const nextChar = input[start + 4]
    if (nextChar && !/[\s>/]/.test(nextChar)) {
      searchFrom = start + 4
      continue
    }

    let depth = 0
    let cursor = start
    while (cursor < input.length) {
      const nextOpen = lower.indexOf('<svg', cursor)
      const nextClose = lower.indexOf('</svg>', cursor)

      if (nextClose === -1) {
        return ''
      }

      if (nextOpen !== -1 && nextOpen < nextClose) {
        const afterOpen = input[nextOpen + 4]
        if (!afterOpen || /[\s>/]/.test(afterOpen)) {
          const tagEnd = input.indexOf('>', nextOpen)
          if (tagEnd === -1) return ''
          const selfClosing = input[tagEnd - 1] === '/'
          if (!selfClosing) {
            depth += 1
          } else if (depth === 0) {
            return input.slice(start, tagEnd + 1).trim()
          }
          cursor = tagEnd + 1
          continue
        }
        cursor = nextOpen + 4
        continue
      }

      depth -= 1
      const closeEnd = nextClose + '</svg>'.length
      if (depth <= 0) {
        return input.slice(start, closeEnd).trim()
      }
      cursor = closeEnd
    }

    return ''
  }

  return ''
}

export function extractRawSvgFromResponse(text: string): string {
  if (!text) return ''

  FENCED_BLOCK_RE.lastIndex = 0
  let match: RegExpExecArray | null
  while ((match = FENCED_BLOCK_RE.exec(text)) !== null) {
    const candidate = extractBalancedSvg(match[1] || '')
    if (candidate) {
      return candidate
    }
  }

  return extractBalancedSvg(text)
}

function ensureSvgNamespaces(svg: string): string {
  const openTagMatch = svg.match(/^<svg\b[^>]*>/i)
  if (!openTagMatch) return svg

  let openTag = openTagMatch[0]
  const additions: string[] = []

  if (!/\bxmlns\s*=/i.test(openTag)) {
    additions.push('xmlns="http://www.w3.org/2000/svg"')
  }
  if (/\bxlink:/i.test(svg) && !/\bxmlns:xlink\s*=/i.test(openTag)) {
    additions.push('xmlns:xlink="http://www.w3.org/1999/xlink"')
  }

  if (additions.length === 0) return svg

  openTag = openTag.replace(/>$/, ` ${additions.join(' ')}>`)
  return openTag + svg.slice(openTagMatch[0].length)
}

function isUnsafeUrlValue(value: string): boolean {
  const normalized = Array.from(value)
    .filter((ch) => ch.charCodeAt(0) > 0x20)
    .join('')
    .toLowerCase()
  if (!normalized || normalized.startsWith('#')) {
    return false
  }
  return (
    normalized.startsWith('javascript:') ||
    normalized.startsWith('vbscript:') ||
    normalized.startsWith('data:text/html') ||
    normalized.startsWith('http://') ||
    normalized.startsWith('https://') ||
    normalized.startsWith('//')
  )
}

function sanitizeStyleText(cssText: string): string {
  return cssText
    .replace(/@import[^;]*;?/gi, '')
    .replace(/url\(\s*(['"]?)\s*(?:https?:|\/\/|javascript:|data:text\/html)[^)]*\)/gi, 'none')
}

function ensureRenderableDimensions(root: Element): void {
  const hasWidth = Boolean(root.getAttribute('width')?.trim())
  const hasHeight = Boolean(root.getAttribute('height')?.trim())
  if (hasWidth && hasHeight) return

  const viewBox = root.getAttribute('viewBox')?.trim()
  if (viewBox) {
    const parts = viewBox.split(/[\s,]+/).map(Number)
    if (parts.length === 4 && Number.isFinite(parts[2]) && Number.isFinite(parts[3]) && parts[2] > 0 && parts[3] > 0) {
      if (!hasWidth) root.setAttribute('width', String(parts[2]))
      if (!hasHeight) root.setAttribute('height', String(parts[3]))
      return
    }
  }

  if (!hasWidth) root.setAttribute('width', '800')
  if (!hasHeight) root.setAttribute('height', '600')
}

function sanitizeSvgTree(root: Element): void {
  const elements = [root, ...Array.from(root.querySelectorAll('*'))]
  for (const el of elements) {
    const localName = (el.localName || el.tagName || '').toLowerCase()
    if (DANGEROUS_TAG_NAMES.has(localName)) {
      el.remove()
      continue
    }

    if (localName === 'style' && el.textContent) {
      el.textContent = sanitizeStyleText(el.textContent)
    }

    for (const attr of Array.from(el.attributes)) {
      const attrName = attr.name.toLowerCase()
      if (attrName.startsWith('on')) {
        el.removeAttribute(attr.name)
        continue
      }
      if (URL_ATTR_NAMES.has(attrName) && isUnsafeUrlValue(attr.value)) {
        el.removeAttribute(attr.name)
        continue
      }
      if (attrName === 'style' && attr.value) {
        el.setAttribute(attr.name, sanitizeStyleText(attr.value))
      }
    }
  }

  if (!root.getAttribute('xmlns')) {
    root.setAttribute('xmlns', 'http://www.w3.org/2000/svg')
  }
  ensureRenderableDimensions(root)
}

export function extractAndSanitizePelicanSvg(text: string): PelicanSvgResult {
  const rawSvg = extractRawSvgFromResponse(text)
  if (!rawSvg) {
    return {
      status: 'missing',
      rawSvg: '',
      sanitizedSvg: '',
      dataUrl: ''
    }
  }

  const normalizedSvg = ensureSvgNamespaces(rawSvg)
  const parser = new DOMParser()
  const doc = parser.parseFromString(normalizedSvg, 'image/svg+xml')
  const parserError = doc.getElementsByTagName('parsererror')[0] || doc.querySelector('parsererror')
  const root = doc.documentElement

  if (parserError || !root || (root.localName || root.tagName || '').toLowerCase() !== 'svg') {
    const errorText = parserError?.textContent?.trim() || 'Invalid SVG document'
    return {
      status: 'invalid',
      rawSvg,
      sanitizedSvg: '',
      dataUrl: '',
      error: errorText.split('\n')[0].trim().slice(0, 200)
    }
  }

  sanitizeSvgTree(root)

  const sanitizedSvg = new XMLSerializer().serializeToString(root)
  const dataUrl = `data:image/svg+xml;charset=utf-8,${encodeURIComponent(sanitizedSvg)}`

  return {
    status: 'ok',
    rawSvg,
    sanitizedSvg,
    dataUrl
  }
}
