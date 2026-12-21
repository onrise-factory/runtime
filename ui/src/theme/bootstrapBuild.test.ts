import { mkdtempSync, readFileSync, readdirSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { build } from 'vite'

const outDir = mkdtempSync(join(tmpdir(), 'onrise-ui-build-'))

beforeAll(async () => {
  await build({ build: { outDir, emptyOutDir: true }, logLevel: 'silent' })
}, 60_000)

afterAll(() => {
  rmSync(outDir, { recursive: true, force: true })
})

describe('bootstrap build output', () => {
  it('emits theme-bootstrap.js with no content hash', () => {
    const files = readdirSync(outDir)
    expect(files).toContain('theme-bootstrap.js')
  })

  it('references the bootstrap as a blocking, non-module head script', () => {
    const html = readFileSync(join(outDir, 'index.html'), 'utf8')
    const headMatch = html.match(/<head>([\s\S]*?)<\/head>/)
    if (!headMatch) throw new Error('<head> not found')
    const scriptMatch = headMatch[1].match(/<script\b[^>]*>/)
    if (!scriptMatch) throw new Error('no <script> tag in <head>')
    const tag = scriptMatch[0]
    expect(tag).toContain('src="/theme-bootstrap.js"')
    expect(tag).not.toContain('type="module"')
    expect(tag).not.toContain('defer')
    expect(tag).not.toContain('async')
  })

  it('emits the bootstrap as a self-contained classic script with no import/export', () => {
    const script = readFileSync(join(outDir, 'theme-bootstrap.js'), 'utf8')
    expect(script).not.toMatch(/\bimport\s/)
    expect(script).not.toMatch(/\bexport\s/)
  })
})
