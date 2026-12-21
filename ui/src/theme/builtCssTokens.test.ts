import { mkdtempSync, readFileSync, readdirSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { build } from 'vite'
import { STATE_NAMES } from './tokenCatalog'

const outDir = mkdtempSync(join(tmpdir(), 'onrise-ui-built-css-'))
let builtCss = ''

beforeAll(async () => {
  await build({ build: { outDir, emptyOutDir: true }, logLevel: 'silent' })
  const cssFiles = readdirSync(join(outDir, 'assets')).filter((file) => file.endsWith('.css'))
  builtCss = cssFiles.map((file) => readFileSync(join(outDir, 'assets', file), 'utf8')).join('\n')
}, 60_000)

afterAll(() => {
  rmSync(outDir, { recursive: true, force: true })
})

describe('built CSS output', () => {
  it('carries the Cobalt primary for light and dark', () => {
    expect(builtCss).toMatch(/oklch\(52%\s+0?\.19\s+258\)/)
    expect(builtCss).toMatch(/oklch\(54%\s+0?\.155\s+258\)/)
  })

  it('carries the radius, sidebar, header and row-height dimensions', () => {
    expect(builtCss).toMatch(/--onrise-radius:\s*6px/)
    expect(builtCss).toMatch(/--onrise-sidebar-width:\s*216px/)
    expect(builtCss).toMatch(/--onrise-sidebar-rail:\s*56px/)
    expect(builtCss).toMatch(/--onrise-header-height:\s*40px/)
    expect(builtCss).toMatch(/--onrise-row-height:\s*32px/)
    expect(builtCss).toMatch(/--onrise-row-height:\s*28px/)
  })

  it.each(STATE_NAMES)('carries a bg/fg pair for state "%s"', (state) => {
    expect(builtCss).toMatch(new RegExp(`--onrise-state-${state}-bg:\\s*oklch`))
    expect(builtCss).toMatch(new RegExp(`--onrise-state-${state}-fg:\\s*oklch`))
  })
})
