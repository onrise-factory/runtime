import { mkdtempSync, readFileSync, readdirSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { build } from 'vite'
import { STATE_NAMES } from './tokenCatalog'
import { COBALT_PRIMARY, EXPECTED_STATE_COLORS } from './expectedTokens'

const outDir = mkdtempSync(join(tmpdir(), 'onrise-ui-built-css-'))
let builtCss = ''

beforeAll(async () => {
  // Without this, loading vite.config.ts bundles it into the real
  // node_modules/.vite-temp regardless of outDir, which can race with any
  // other test file's own real-project build running concurrently.
  await build({ configLoader: 'native', build: { outDir, emptyOutDir: true }, logLevel: 'silent' })
  const cssFiles = readdirSync(join(outDir, 'assets')).filter((file) => file.endsWith('.css'))
  builtCss = cssFiles.map((file) => readFileSync(join(outDir, 'assets', file), 'utf8')).join('\n')
}, 60_000)

afterAll(() => {
  rmSync(outDir, { recursive: true, force: true })
})

// The CSS minifier strips a leading zero before a decimal point
// ("0.19" -> ".19"); normalize the source-style expected values the same
// way instead of duplicating a second, minified-looking table.
function minifiedNumber(value: string): string {
  return value.replace(/\b0\.(\d+)/g, '.$1')
}

function rootBlock(css: string): string {
  const match = css.match(/(?:^|[;}])\s*:root\s*{([^}]*)}/)
  if (!match) throw new Error(':root block not found in built CSS')
  return match[1]
}

function darkBlock(css: string): string {
  const match = css.match(/\[data-mode=["']?dark["']?\]\s*{([^}]*)}/)
  if (!match) throw new Error('[data-mode=dark] block not found in built CSS')
  return match[1]
}

function compactBlock(css: string): string {
  const match = css.match(/\[data-density=["']?compact["']?\]\s*{([^}]*)}/)
  if (!match) throw new Error('[data-density=compact] block not found in built CSS')
  return match[1]
}

function extractValue(block: string, name: string): string {
  // The block string excludes its closing brace, so the last property in a
  // minified rule (no trailing semicolon) ends at end-of-string, not ";".
  const match = block.match(new RegExp(`${name}:\\s*([^;]+?)(?:;|$)`))
  if (!match) throw new Error(`${name} not found`)
  return match[1]
}

describe('built CSS output', () => {
  it('carries the Cobalt primary and focus ring in the right selector for light and dark', () => {
    const root = rootBlock(builtCss)
    const dark = darkBlock(builtCss)
    expect(extractValue(root, '--onrise-color-primary')).toBe(minifiedNumber(COBALT_PRIMARY.light))
    expect(extractValue(dark, '--onrise-color-primary')).toBe(minifiedNumber(COBALT_PRIMARY.dark))
    expect(extractValue(root, '--onrise-color-ring')).toBe(minifiedNumber(COBALT_PRIMARY.light))
    expect(extractValue(dark, '--onrise-color-ring')).toBe(minifiedNumber(COBALT_PRIMARY.dark))
  })

  it('carries the radius, sidebar and header dimensions in :root', () => {
    const root = rootBlock(builtCss)
    expect(extractValue(root, '--onrise-radius')).toBe('6px')
    expect(extractValue(root, '--onrise-sidebar-width')).toBe('216px')
    expect(extractValue(root, '--onrise-sidebar-rail')).toBe('56px')
    expect(extractValue(root, '--onrise-header-height')).toBe('40px')
  })

  it('carries the default row height in :root and the compact override only under [data-density=compact]', () => {
    const root = rootBlock(builtCss)
    const compact = compactBlock(builtCss)
    expect(extractValue(root, '--onrise-row-height')).toBe('32px')
    expect(extractValue(compact, '--onrise-row-height')).toBe('28px')
  })

  it.each(STATE_NAMES)('carries the exact light and dark bg/fg pair for state "%s" in the right selector', (state) => {
    const root = rootBlock(builtCss)
    const dark = darkBlock(builtCss)
    const expected = EXPECTED_STATE_COLORS[state]
    expect(extractValue(root, `--onrise-state-${state}-bg`)).toBe(minifiedNumber(expected.light.bg))
    expect(extractValue(root, `--onrise-state-${state}-fg`)).toBe(minifiedNumber(expected.light.fg))
    expect(extractValue(dark, `--onrise-state-${state}-bg`)).toBe(minifiedNumber(expected.dark.bg))
    expect(extractValue(dark, `--onrise-state-${state}-fg`)).toBe(minifiedNumber(expected.dark.fg))
  })
})
