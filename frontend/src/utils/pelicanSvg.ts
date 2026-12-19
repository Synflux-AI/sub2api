export interface PelicanSvgResult {
  status: 'ok' | 'missing' | 'invalid'
  rawSvg: string
  sanitizedSvg: string
  dataUrl: string
  error?: string
}

const FENCED_BLOCK_RE = /```(?:svg|xml|html)?\s*\n?([\s\S]*?)```/gi
const DANGEROUS_TAG_NAMES = new Set([
  'script',
  'foreignobject',
  'iframe',
  'object',
  'embed',
  'animate',
  'set',
  'animatetransform',
  'animatemotion',
  'handler',
  'listener'
])
const URL_ATTR_LOCAL_NAMES = new Set(['href', 'src', 'action', 'formaction'])

function extractBalancedSvg(input: string): string {
  const lower = input.toLowerCase()
  const lastClose = lower.lastIndexOf('</svg>')
  let searchFrom = 0

  while (searchFrom < input.length) {
    const start = lower.indexOf('<svg', searchFrom)
    if (start === -1) return ''

    const nextChar = input[start + 4]
    if (nextChar && !/[\s>/]/.test(nextChar)) {
      searchFrom = start + 4
      continue
    }

    const firstTagEnd = input.indexOf('>', start)
    if (firstTagEnd === -1) return ''
    if (input[firstTagEnd - 1] === '/') {
      return input.slice(start, firstTagEnd + 1).trim()
    }
    if (lastClose < firstTagEnd) {
      searchFrom = firstTagEnd + 1
      continue
    }

    let depth = 1
    let cursor = firstTagEnd + 1
    while (cursor < input.length) {
      const nextOpen = lower.indexOf('<svg', cursor)
      const nextClose = lower.indexOf('</svg>', cursor)

      if (nextOpen !== -1 && (nextClose === -1 || nextOpen < nextClose)) {
        const afterOpen = input[nextOpen + 4]
        if (!afterOpen || /[\s>/]/.test(afterOpen)) {
          const tagEnd = input.indexOf('>', nextOpen)
          if (tagEnd === -1) break
          const selfClosing = input[tagEnd - 1] === '/'
          if (!selfClosing) {
            depth += 1
          }
          cursor = tagEnd + 1
          continue
        }
        cursor = nextOpen + 4
        continue
      }

      if (nextClose === -1) {
        break
      }

      depth -= 1
      const closeEnd = nextClose + '</svg>'.length
      if (depth <= 0) {
        return input.slice(start, closeEnd).trim()
      }
      cursor = closeEnd
    }

    searchFrom = firstTagEnd + 1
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

  openTag = openTag.replace(/(\s*\/?)>$/, ` ${additions.join(' ')}$1>`)
  return openTag + svg.slice(openTagMatch[0].length)
}

function isSafeInternalUrlValue(value: string): boolean {
  const normalized = Array.from(value)
    .filter((ch) => ch.charCodeAt(0) > 0x20)
    .join('')
  return normalized.startsWith('#') && normalized.length > 1 && !normalized.includes('\\')
}

function sanitizeStyleText(cssText: string): string {
  const withoutComments = cssText.replace(/\/\*[\s\S]*?\*\//g, '')
  return withoutComments
    .replace(/@[\sa-z0-9_\\-]*import[^;]*;?/gi, '')
    .replace(/u(?:\\[0-9a-f]{1,6}\s?|\\.)*r(?:\\[0-9a-f]{1,6}\s?|\\.)*l\s*\(\s*([^)]*)\)/gi, (_match, rawInner: string) => {
      const inner = String(rawInner || '')
        .trim()
        .replace(/^['"]|['"]$/g, '')
        .trim()
      if (isSafeInternalUrlValue(inner)) {
        return `url(${inner})`
      }
      return 'none'
    })
}

function sanitizeAttributeUrlFunctions(value: string): string {
  if (!/url\s*\(/i.test(value)) {
    return value
  }
  return value.replace(/url\s*\(\s*([^)]*)\)/gi, (_match, rawInner: string) => {
    const inner = String(rawInner || '')
      .trim()
      .replace(/^['"]|['"]$/g, '')
      .trim()
    if (isSafeInternalUrlValue(inner)) {
      return `url(${inner})`
    }
    return 'none'
  })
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
      const attrLocalName = (attr.localName || attr.name.split(':').pop() || attr.name).toLowerCase()
      if (attrName.startsWith('on') || attrLocalName.startsWith('on')) {
        el.removeAttribute(attr.name)
        continue
      }
      if (URL_ATTR_LOCAL_NAMES.has(attrLocalName)) {
        if (!isSafeInternalUrlValue(attr.value)) {
          el.removeAttribute(attr.name)
        }
        continue
      }
      if (attrName === 'style' && attr.value) {
        el.setAttribute(attr.name, sanitizeStyleText(attr.value))
        continue
      }
      if (attr.value && /url\s*\(/i.test(attr.value)) {
        el.setAttribute(attr.name, sanitizeAttributeUrlFunctions(attr.value))
      }
    }
  }

  if (!root.getAttribute('xmlns')) {
    root.setAttribute('xmlns', 'http://www.w3.org/2000/svg')
  }
  ensureRenderableDimensions(root)
}

function extractParserErrorMessage(parserError: Element | null): string {
  if (!parserError) return 'Invalid SVG document'

  const detailDiv = parserError.querySelector('div')
  const rawText = (detailDiv?.textContent || parserError.textContent || '').trim()
  if (!rawText) return 'Invalid SVG document'

  const lines = rawText
    .split('\n')
    .map((line) => line.trim())
    .filter(
      (line) =>
        line.length > 0 &&
        !/^this page contains the following errors:?$/i.test(line) &&
        !/^below is a rendering of the page/i.test(line)
    )

  const summary = (lines[0] || rawText.split('\n')[0] || 'Invalid SVG document').trim()
  return summary.slice(0, 200)
}

export function sanitizePelicanSvg(rawSvg: string): PelicanSvgResult {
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
    return {
      status: 'invalid',
      rawSvg,
      sanitizedSvg: '',
      dataUrl: '',
      error: extractParserErrorMessage(parserError)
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

export function extractAndSanitizePelicanSvg(text: string): PelicanSvgResult {
  const rawSvg = extractRawSvgFromResponse(text)
  return sanitizePelicanSvg(rawSvg)
}

export interface PelicanSvgMetrics {
  svg_bytes: number
  curve_commands: number
  primitive_count: number
  group_count: number
}

export interface PelicanSvgVerdict {
  verdict: 'normal' | 'suspect' | 'degraded' | 'invalid'
  failed_rules: string[]
  metrics: PelicanSvgMetrics | null
}

const PELICAN_SVG_LIMITS: PelicanSvgMetrics = {
  svg_bytes: 10000,
  curve_commands: 80,
  primitive_count: 80,
  group_count: 12
}

function invalidPelicanSvgVerdict(): PelicanSvgVerdict {
  return { verdict: 'invalid', failed_rules: [], metrics: null }
}

/**
 * Calculates the four pelican SVG quality metrics from a full response or SVG string.
 * The input is extracted before XML parsing so this uses the same raw SVG bytes as the backend.
 */
export function calculatePelicanSvgVerdict(response: string): PelicanSvgVerdict {
  const svg = extractRawSvgFromResponse(response)
  if (!svg) return invalidPelicanSvgVerdict()

  const svgBytes = new TextEncoder().encode(svg).length
  const normalizedSvg = ensureSvgNamespaces(svg)
  const parser = new DOMParser()
  const document = parser.parseFromString(normalizedSvg, 'image/svg+xml')
  const parserError = document.getElementsByTagName('parsererror')[0] || document.querySelector('parsererror')
  const root = document.documentElement
  if (parserError || !root || (root.localName || root.tagName || '').toLowerCase() !== 'svg') {
    return invalidPelicanSvgVerdict()
  }

  const elements = [root, ...Array.from(root.querySelectorAll('*'))]
  const metrics: PelicanSvgMetrics = {
    svg_bytes: svgBytes,
    curve_commands: 0,
    primitive_count: 0,
    group_count: 0
  }
  const primitiveNames = new Set(['path', 'circle', 'ellipse', 'rect', 'line', 'polygon', 'polyline'])
  for (const element of elements) {
    const name = (element.localName || element.tagName || '').toLowerCase()
    if (primitiveNames.has(name)) metrics.primitive_count++
    if (name === 'g') metrics.group_count++
    for (const attr of Array.from(element.attributes)) {
      if (attr.localName === 'd' || attr.name === 'd') {
        metrics.curve_commands += (attr.value.match(/[CcQqSsAa]/g) || []).length
      }
    }
  }

  const failed_rules = (Object.keys(PELICAN_SVG_LIMITS) as Array<keyof PelicanSvgMetrics>)
    .filter((key) => metrics[key] < PELICAN_SVG_LIMITS[key])
  const verdict = failed_rules.length === 0
    ? 'normal'
    : failed_rules.length === 1
      ? 'suspect'
      : 'degraded'
  return { verdict, failed_rules, metrics }
}
