import { describe, expect, it } from 'vitest'
import { extractAndSanitizePelicanSvg, extractRawSvgFromResponse } from '../pelicanSvg'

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

  it('strips script tags, foreignObject, event handlers, and unsafe URLs', () => {
    const malicious = [
      '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 200 200" onload="alert(1)">',
      '  <script>alert("xss")</script>',
      '  <foreignObject width="100" height="100"><div>bad</div></foreignObject>',
      '  <a href="javascript:alert(2)"><rect width="50" height="50" onclick="steal()" /></a>',
      '  <image href="https://tracker.example.com/pixel.png" width="10" height="10" />',
      '  <circle cx="100" cy="100" r="20" fill="orange" />',
      '</svg>'
    ].join('\n')

    const result = extractAndSanitizePelicanSvg(malicious)
    expect(result.status).toBe('ok')
    expect(result.sanitizedSvg).not.toContain('<script')
    expect(result.sanitizedSvg).not.toContain('foreignObject')
    expect(result.sanitizedSvg).not.toContain('onload')
    expect(result.sanitizedSvg).not.toContain('onclick')
    expect(result.sanitizedSvg).not.toContain('javascript:')
    expect(result.sanitizedSvg).not.toContain('tracker.example.com')
    expect(result.sanitizedSvg).toContain('<circle')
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
})
