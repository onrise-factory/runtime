import { readFileSync } from 'node:fs'
import { basename, extname } from 'node:path'
import { pathToFileURL } from 'node:url'
import { JSDOM } from 'jsdom'
import { walkFiles } from './lib/walk.mjs'

export const FORBIDDEN_TEXT_SUBSTRINGS = ['ed25519', 'ONRISE_HOME', 'keys/']
export const REQUIRED_HTML_ENTRY_POINTS = ['index.html', 'gallery.html']
const NON_RELATIVE_SCHEME_PATTERN = /^(https?:|\/\/|data:|blob:|javascript:)/i
const CSS_URL_PATTERN = /url\(\s*(['"]?)([^'")]+)\1\s*\)/g

export function scanTextForForbiddenStrings(text, filePath) {
  const violations = []
  for (const needle of FORBIDDEN_TEXT_SUBSTRINGS) {
    if (text.includes(needle)) {
      violations.push(`${filePath}: contains forbidden string "${needle}"`)
    }
  }
  return violations
}

export function scanHtml(html, filePath) {
  const violations = []
  const { window } = new JSDOM(html)
  const { document } = window

  for (const script of document.querySelectorAll('script')) {
    if (!script.hasAttribute('src')) {
      violations.push(`${filePath}: <script> without a src attribute (inline script)`)
    }
  }
  for (const _style of document.querySelectorAll('style')) {
    violations.push(`${filePath}: <style> element`)
  }
  for (const element of document.querySelectorAll('*')) {
    for (const attr of [...element.attributes]) {
      if (/^on/i.test(attr.name)) {
        violations.push(`${filePath}: ${attr.name} inline event handler on <${element.tagName.toLowerCase()}>`)
      }
      if (attr.name === 'style') {
        violations.push(`${filePath}: style attribute on <${element.tagName.toLowerCase()}>`)
      }
      if ((attr.name === 'src' || attr.name === 'href') && NON_RELATIVE_SCHEME_PATTERN.test(attr.value)) {
        violations.push(`${filePath}: non-relative ${attr.name}="${attr.value}"`)
      }
    }
  }
  window.close()
  return violations
}

export function scanCss(css, filePath) {
  const violations = []
  CSS_URL_PATTERN.lastIndex = 0
  let match
  while ((match = CSS_URL_PATTERN.exec(css))) {
    const value = match[2]
    if (NON_RELATIVE_SCHEME_PATTERN.test(value)) {
      violations.push(`${filePath}: non-relative CSS url(${value})`)
    }
  }
  return violations
}

export function scanBuiltOutput(outDir) {
  const violations = []
  const files = walkFiles(outDir)

  // An empty or incomplete output directory must not pass vacuously: there
  // would be nothing left to scan, so every other check below would pass
  // trivially.
  if (files.length === 0) {
    violations.push(`${outDir}: build output directory is empty`)
  }
  const presentNames = new Set(files.map((file) => basename(file)))
  for (const entryPoint of REQUIRED_HTML_ENTRY_POINTS) {
    if (!presentNames.has(entryPoint)) {
      violations.push(`${outDir}: missing required entry point ${entryPoint}`)
    }
  }

  for (const file of files) {
    const text = readFileSync(file, 'utf8')
    violations.push(...scanTextForForbiddenStrings(text, file))
    if (extname(file) === '.html') violations.push(...scanHtml(text, file))
    if (extname(file) === '.css') violations.push(...scanCss(text, file))
  }
  return violations
}

async function runCli() {
  const outDir = new URL('../../internal/web/static', import.meta.url)
  const violations = scanBuiltOutput(outDir.pathname)
  if (violations.length > 0) {
    console.error('Built output security scan failed:')
    for (const violation of violations) console.error(`  - ${violation}`)
    process.exitCode = 1
    return
  }
  console.log('Built output security scan passed: no inline script/style, no handlers, no remote assets, no secrets.')
}

const isMain = process.argv[1] !== undefined && import.meta.url === pathToFileURL(process.argv[1]).href
if (isMain) {
  await runCli()
}
