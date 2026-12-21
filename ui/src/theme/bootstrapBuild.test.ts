import { mkdtempSync, readFileSync, readdirSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { build } from 'vite'

const outDir = mkdtempSync(join(tmpdir(), 'onrise-ui-build-'))

beforeAll(async () => {
  // Without this, loading vite.config.ts bundles it into the real
  // node_modules/.vite-temp regardless of outDir, which can race with any
  // other test file's own real-project build running concurrently.
  await build({ configLoader: 'native', build: { outDir, emptyOutDir: true }, logLevel: 'silent' })
}, 60_000)

afterAll(() => {
  rmSync(outDir, { recursive: true, force: true })
})

function emittedHtmlFiles(): string[] {
  return readdirSync(outDir).filter((file) => file.endsWith('.html'))
}

describe('bootstrap build output', () => {
  it('emits theme-bootstrap.js with no content hash', () => {
    const files = readdirSync(outDir)
    expect(files).toContain('theme-bootstrap.js')
  })

  it('emits both the app and gallery HTML entries', () => {
    expect(emittedHtmlFiles().sort()).toEqual(['gallery.html', 'index.html'])
  })

  it.each(emittedHtmlFiles())(
    'references the bootstrap as a blocking, non-module head script in %s',
    (file) => {
      const html = readFileSync(join(outDir, file), 'utf8')
      const headMatch = html.match(/<head>([\s\S]*?)<\/head>/)
      if (!headMatch) throw new Error('<head> not found')
      const scriptMatch = headMatch[1].match(/<script\b[^>]*>/)
      if (!scriptMatch) throw new Error('no <script> tag in <head>')
      const tag = scriptMatch[0]
      expect(tag).toContain('src="/theme-bootstrap.js"')
      expect(tag).not.toContain('type="module"')
      expect(tag).not.toContain('defer')
      expect(tag).not.toContain('async')

      const headContent = headMatch[1]
      const bootstrapIndex = headContent.indexOf(tag)
      const stylesheetIndex = headContent.indexOf('<link rel="stylesheet"')
      const moduleScriptIndex = headContent.indexOf('type="module"')
      if (stylesheetIndex !== -1) expect(bootstrapIndex).toBeLessThan(stylesheetIndex)
      if (moduleScriptIndex !== -1) expect(bootstrapIndex).toBeLessThan(moduleScriptIndex)
    },
  )

  it('emits the bootstrap as a self-contained classic script with no import/export', () => {
    const script = readFileSync(join(outDir, 'theme-bootstrap.js'), 'utf8')
    expect(script).not.toMatch(/\bimport\s/)
    expect(script).not.toMatch(/\bexport\s/)
  })
})
