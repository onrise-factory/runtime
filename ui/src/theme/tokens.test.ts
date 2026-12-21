import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, expect, it } from 'vitest'
import { STATE_NAMES } from './tokenCatalog'
import { COBALT_PRIMARY, EXPECTED_STATE_COLORS } from './expectedTokens'

const tokensCss = readFileSync(resolve(process.cwd(), 'src/theme/tokens.css'), 'utf8')

function rootBlock(css: string): string {
  const match = css.match(/:root\s*{([^}]*)}/)
  if (!match) throw new Error(':root block not found')
  return match[1]
}

function darkBlock(css: string): string {
  const match = css.match(/\[data-mode=["']dark["']\]\s*{([^}]*)}/)
  if (!match) throw new Error('[data-mode="dark"] block not found')
  return match[1]
}

function compactBlock(css: string): string {
  const match = css.match(/\[data-density=["']compact["']\]\s*{([^}]*)}/)
  if (!match) throw new Error('[data-density="compact"] block not found')
  return match[1]
}

function extractValue(block: string, name: string): string {
  const match = block.match(new RegExp(`${name}:\\s*([^;]+);`))
  if (!match) throw new Error(`${name} not found`)
  return match[1]
}

describe('tokens.css', () => {
  const root = rootBlock(tokensCss)
  const dark = darkBlock(tokensCss)
  const compact = compactBlock(tokensCss)

  it('carries the Cobalt primary and focus ring for light and dark', () => {
    expect(extractValue(root, '--onrise-color-primary')).toBe(COBALT_PRIMARY.light)
    expect(extractValue(dark, '--onrise-color-primary')).toBe(COBALT_PRIMARY.dark)
    expect(extractValue(root, '--onrise-color-ring')).toBe(COBALT_PRIMARY.light)
    expect(extractValue(dark, '--onrise-color-ring')).toBe(COBALT_PRIMARY.dark)
  })

  it('carries a distinct page background for light and dark', () => {
    const lightBg = extractValue(root, '--onrise-bg')
    const darkBg = extractValue(dark, '--onrise-bg')
    expect(lightBg).not.toBe(darkBg)
  })

  it('carries the radius, spacing steps and border width', () => {
    expect(extractValue(root, '--onrise-radius')).toBe('6px')
    expect(extractValue(root, '--onrise-space-1')).toBe('4px')
    expect(extractValue(root, '--onrise-space-2')).toBe('8px')
    expect(extractValue(root, '--onrise-space-3')).toBe('12px')
    expect(extractValue(root, '--onrise-space-4')).toBe('16px')
    expect(extractValue(root, '--onrise-border-width')).toBe('1px')
  })

  it('carries the body/metadata type sizes', () => {
    expect(extractValue(root, '--onrise-font-body')).toBe('13px')
    expect(extractValue(root, '--onrise-font-meta')).toBe('12px')
  })

  it('carries the sidebar and header dimensions', () => {
    expect(extractValue(root, '--onrise-sidebar-width')).toBe('216px')
    expect(extractValue(root, '--onrise-sidebar-rail')).toBe('56px')
    expect(extractValue(root, '--onrise-header-height')).toBe('40px')
  })

  it('carries the default and compact row heights', () => {
    expect(extractValue(root, '--onrise-row-height')).toBe('32px')
    expect(extractValue(compact, '--onrise-row-height')).toBe('28px')
  })

  it.each(STATE_NAMES)('carries the exact light and dark bg/fg pair for state "%s"', (state) => {
    const expected = EXPECTED_STATE_COLORS[state]
    expect(extractValue(root, `--onrise-state-${state}-bg`)).toBe(expected.light.bg)
    expect(extractValue(root, `--onrise-state-${state}-fg`)).toBe(expected.light.fg)
    expect(extractValue(dark, `--onrise-state-${state}-bg`)).toBe(expected.dark.bg)
    expect(extractValue(dark, `--onrise-state-${state}-fg`)).toBe(expected.dark.fg)
  })

  it('keeps queued, succeeded and cancelled neutral grey and distinct from running', () => {
    const runningBg = extractValue(root, '--onrise-state-running-bg')
    for (const neutral of ['queued', 'succeeded', 'cancelled']) {
      const neutralBg = extractValue(root, `--onrise-state-${neutral}-bg`)
      expect(neutralBg).not.toBe(runningBg)
    }
  })

  it('gives the four attention states four distinct values', () => {
    const attention = ['waiting-approval', 'blocked', 'needs-reconcile', 'failed']
    const bgValues = attention.map((state) => extractValue(root, `--onrise-state-${state}-bg`))
    expect(new Set(bgValues).size).toBe(attention.length)
    const fgValues = attention.map((state) => extractValue(root, `--onrise-state-${state}-fg`))
    expect(new Set(fgValues).size).toBe(attention.length)
  })
})
