import { describe, expect, it } from 'vitest'
import {
  calculatePelicanSvgVerdict,
  extractAndSanitizePelicanSvg,
  extractRawSvgFromResponse
} from '../pelicanSvg'

function pelicanSvgFixture(targetBytes: number, curves: number, primitives: number, groups: number): string {
  let svg = '<svg>'
  svg += '<g>'.repeat(groups)
  for (let index = 0; index < primitives; index++) {
    svg += `<path d="${index === 0 ? 'C'.repeat(curves) : ''}"/>`
  }
  svg += '</g>'.repeat(groups)
  svg += '</svg>'
  const padding = targetBytes - new TextEncoder().encode(svg).length
  if (padding < 0) throw new Error('fixture core exceeds target')
  return svg.slice(0, -'</svg>'.length) + ' '.repeat(padding) + '</svg>'
}

describe('pelicanSvg', () => {
  it('extracts SVG from markdown fenced code blocks and preserves nested svg tags', () => {
    const response = [
      'Here is your pelican:',
      '```svg',
      '<svg viewBox="0 0 400 300">',
      '  <svg x="10" y="10" width="50" height="50"><circle cx="25" cy="25" r="20" /></svg>',
      '  <circle cx="200" cy="150" r="40" />',
      '</svg>',
      '```',
      'Hope you like it!'
    ].join('\n')

    const raw = extractRawSvgFromResponse(response)
    expect(raw.startsWith('<svg viewBox="0 0 400 300">')).toBe(true)
    expect(raw.endsWith('</svg>')).toBe(true)
    expect(raw).toContain('cx="200"')
  })

  it('injects missing xmlns, xlink namespace, and viewBox dimensions', () => {
    const response =
      '<svg viewBox="0 0 640 480"><defs><circle id="wheel" r="30"/></defs><use xlink:href="#wheel"/></svg>'

    const result = extractAndSanitizePelicanSvg(response)
    expect(result.status).toBe('ok')
    expect(result.sanitizedSvg).toContain('xmlns="http://www.w3.org/2000/svg"')
    expect(result.sanitizedSvg).toContain('width="640"')
    expect(result.sanitizedSvg).toContain('height="480"')
    expect(result.sanitizedSvg).toContain('#wheel')
    expect(result.dataUrl.startsWith('data:image/svg+xml;charset=utf-8,')).toBe(true)
  })

  it('strips script tags, animation tags, foreignObject, event handlers, and unsafe URLs', () => {
    const malicious = [
      '<svg xmlns="http://www.w3.org/2000/svg" xmlns:x="http://www.w3.org/1999/xlink" viewBox="0 0 200 200" onload="alert(1)">',
      '  <style>@import url("https://tracker.example.com/a.css"); .bg { fill: url("https://tracker.example.com/bg.png"); stroke: url(#grad); }</style>',
      '  <defs><linearGradient id="grad"><stop offset="0%" stop-color="orange"/></linearGradient></defs>',
      '  <script>alert("xss")</script>',
      '  <foreignObject width="100" height="100"><div>bad</div></foreignObject>',
      '  <a href="javascript:alert(2)"><set attributeName="href" to="javascript:alert(3)" /><rect width="50" height="50" onclick="steal()" /></a>',
      '  <a x:href="data:image/svg+xml;base64,PHN2ZyBvbmxvYWQ9ImFsZXJ0KDEpIi8+"><rect width="20" height="20" /></a>',
      '  <image href="https://tracker.example.com/pixel.png" width="10" height="10" />',
      '  <rect width="100" height="100" fill="url(https://tracker.example.com/p.svg#x)" filter="url(#grad)" />',
      '  <circle cx="100" cy="100" r="20" fill="url(#grad)" />',
      '</svg>'
    ].join('\n')

    const result = extractAndSanitizePelicanSvg(malicious)
    expect(result.status).toBe('ok')
    expect(result.sanitizedSvg).not.toContain('<script')
    expect(result.sanitizedSvg).not.toContain('<set')
    expect(result.sanitizedSvg).not.toContain('foreignObject')
    expect(result.sanitizedSvg).not.toContain('onload')
    expect(result.sanitizedSvg).not.toContain('onclick')
    expect(result.sanitizedSvg).not.toContain('javascript:')
    expect(result.sanitizedSvg).not.toContain('data:image/svg+xml')
    expect(result.sanitizedSvg).not.toContain('tracker.example.com')
    expect(result.sanitizedSvg).not.toContain('@import')
    expect(result.sanitizedSvg).toContain('url(#grad)')
    expect(result.sanitizedSvg).toContain('<circle')
  })

  it('extracts valid SVG even when prose mentions an unclosed <svg> tag beforehand', () => {
    const response =
      '下面是一个 <svg> 标签示例，直接复制即可运行：\n<svg viewBox="0 0 120 80"><circle cx="60" cy="40" r="20" /></svg>'

    const result = extractAndSanitizePelicanSvg(response)
    expect(result.status).toBe('ok')
    expect(result.rawSvg).toBe('<svg viewBox="0 0 120 80"><circle cx="60" cy="40" r="20" /></svg>')
    expect(result.sanitizedSvg).toContain('width="120"')
    expect(result.sanitizedSvg).toContain('height="80"')
  })

  it('handles self-closing <svg .../> without corrupting closing slash', () => {
    const result = extractAndSanitizePelicanSvg('<svg viewBox="0 0 100 50"/>')
    expect(result.status).toBe('ok')
    expect(result.sanitizedSvg).toContain('xmlns="http://www.w3.org/2000/svg"')
    expect(result.sanitizedSvg).toContain('width="100"')
    expect(result.sanitizedSvg).toContain('height="50"')
  })

  it('extracts meaningful error detail from multi-line browser parsererror nodes', () => {
    const originalParse = DOMParser.prototype.parseFromString
    DOMParser.prototype.parseFromString = function () {
      const doc = document.implementation.createDocument('', 'html', null)
      const parserError = doc.createElement('parsererror')
      const heading = doc.createElement('h3')
      heading.textContent = 'This page contains the following errors:'
      const detail = doc.createElement('div')
      detail.textContent = 'error on line 1 at column 42: Opening and ending tag mismatch'
      parserError.appendChild(heading)
      parserError.appendChild(detail)
      doc.documentElement.appendChild(parserError)
      return doc
    }

    try {
      const result = extractAndSanitizePelicanSvg('<svg><g></svg>')
      expect(result.status).toBe('invalid')
      expect(result.error).toContain('error on line 1 at column 42')
      expect(result.error).not.toContain('This page contains the following errors')
    } finally {
      DOMParser.prototype.parseFromString = originalParse
    }
  })

  it('reports missing when response contains no SVG', () => {
    const result = extractAndSanitizePelicanSvg('Sorry, I cannot generate images.')
    expect(result.status).toBe('missing')
    expect(result.dataUrl).toBe('')
  })

  it('reports invalid when SVG XML is malformed', () => {
    const result = extractAndSanitizePelicanSvg('<svg xmlns="http://www.w3.org/2000/svg"><g><circle cx="10"></svg>')
    expect(result.status).toBe('invalid')
    expect(result.rawSvg).toContain('<svg')
    expect(result.error).toBeTruthy()
  })

  it('calculates normal, suspect, degraded, and invalid verdicts with shared thresholds', () => {
    expect(calculatePelicanSvgVerdict(pelicanSvgFixture(10000, 80, 80, 12))).toMatchObject({
      verdict: 'normal',
      failed_rules: [],
      metrics: { svg_bytes: 10000, curve_commands: 80, primitive_count: 80, group_count: 12 }
    })
    expect(calculatePelicanSvgVerdict(pelicanSvgFixture(9999, 80, 80, 12))).toMatchObject({
      verdict: 'suspect',
      failed_rules: ['svg_bytes']
    })
    expect(calculatePelicanSvgVerdict(pelicanSvgFixture(10000, 79, 80, 12))).toMatchObject({
      verdict: 'suspect',
      failed_rules: ['curve_commands']
    })
    expect(calculatePelicanSvgVerdict(pelicanSvgFixture(10000, 80, 79, 12))).toMatchObject({
      verdict: 'suspect',
      failed_rules: ['primitive_count']
    })
    expect(calculatePelicanSvgVerdict(pelicanSvgFixture(9999, 79, 79, 11))).toMatchObject({
      verdict: 'degraded',
      failed_rules: ['svg_bytes', 'curve_commands', 'primitive_count', 'group_count']
    })
    expect(calculatePelicanSvgVerdict(pelicanSvgFixture(10000, 80, 80, 11))).toMatchObject({
      verdict: 'suspect',
      failed_rules: ['group_count']
    })
    expect(calculatePelicanSvgVerdict('model output has no SVG')).toEqual({
      verdict: 'invalid',
      failed_rules: [],
      metrics: null
    })
    expect(calculatePelicanSvgVerdict('<svg><g></svg>')).toEqual({
      verdict: 'invalid',
      failed_rules: [],
      metrics: null
    })
  })

  it('counts all threshold boundary metrics in a nested SVG', () => {
    const svg = '<svg><g><path d="M0 C1 Q2"/><circle d="A1"/></g><svg><rect/></svg></svg>'
    const result = calculatePelicanSvgVerdict(svg)
    expect(result.metrics).toMatchObject({ curve_commands: 3, primitive_count: 3, group_count: 1 })
  })

  it('prefers a fenced complete SVG over an earlier prose example', () => {
    const response = '正文示例 <svg/>\n```svg\n' + pelicanSvgFixture(10000, 80, 80, 12) + '\n```'
    expect(calculatePelicanSvgVerdict(response)).toMatchObject({
      verdict: 'normal',
      metrics: { svg_bytes: 10000, curve_commands: 80, primitive_count: 80, group_count: 12 }
    })
  })

  it('keeps the verdict valid when xlink namespace is omitted', () => {
    const result = calculatePelicanSvgVerdict('<svg><use xlink:href="#pelican"/></svg>')
    expect(result).toMatchObject({ verdict: 'degraded' })
    expect(result.metrics?.svg_bytes).toBe(new TextEncoder().encode('<svg><use xlink:href="#pelican"/></svg>').length)
  })
})
