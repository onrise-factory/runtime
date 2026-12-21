import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, expect, it } from 'vitest'
import { STATE_NAMES } from './tokenCatalog'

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

describe('tokens.css', () => {
  const root = rootBlock(tokensCss)
  const dark = darkBlock(tokensCss)
  const compact = compactBlock(tokensCss)

  it('carries the Cobalt primary for light and dark', () => {
    expect(root).toMatch(/--onrise-color-primary:\s*oklch\(52% 0\.19 258\);/)
    expect(dark).toMatch(/--onrise-color-primary:\s*oklch\(54% 0\.155 258\);/)
  })

  it('carries a distinct page background for light and dark', () => {
    const lightBg = root.match(/--onrise-bg:\s*([^;]+);/)?.[1]
    const darkBg = dark.match(/--onrise-bg:\s*([^;]+);/)?.[1]
    expect(lightBg).toBeTruthy()
    expect(darkBg).toBeTruthy()
    expect(lightBg).not.toBe(darkBg)
  })

  it('carries the radius, spacing steps and border width', () => {
    expect(root).toMatch(/--onrise-radius:\s*6px;/)
    expect(root).toMatch(/--onrise-space-1:\s*4px;/)
    expect(root).toMatch(/--onrise-space-2:\s*8px;/)
    expect(root).toMatch(/--onrise-space-3:\s*12px;/)
    expect(root).toMatch(/--onrise-space-4:\s*16px;/)
    expect(root).toMatch(/--onrise-border-width:\s*1px;/)
  })

  it('carries the body/metadata type sizes', () => {
    expect(root).toMatch(/--onrise-font-body:\s*13px;/)
    expect(root).toMatch(/--onrise-font-meta:\s*12px;/)
  })

  it('carries the sidebar and header dimensions', () => {
    expect(root).toMatch(/--onrise-sidebar-width:\s*216px;/)
    expect(root).toMatch(/--onrise-sidebar-rail:\s*56px;/)
    expect(root).toMatch(/--onrise-header-height:\s*40px;/)
  })

  it('carries the default and compact row heights', () => {
    expect(root).toMatch(/--onrise-row-height:\s*32px;/)
    expect(compact).toMatch(/--onrise-row-height:\s*28px;/)
  })

  it.each(STATE_NAMES)('carries a light and dark bg/fg pair for state "%s"', (state) => {
    const bgPattern = new RegExp(`--onrise-state-${state}-bg:\\s*oklch\\([^;]+\\);`)
    const fgPattern = new RegExp(`--onrise-state-${state}-fg:\\s*oklch\\([^;]+\\);`)
    expect(root).toMatch(bgPattern)
    expect(root).toMatch(fgPattern)
    expect(dark).toMatch(bgPattern)
    expect(dark).toMatch(fgPattern)
  })

  function extractValue(block: string, name: string): string {
    const match = block.match(new RegExp(`${name}:\\s*([^;]+);`))
    if (!match) throw new Error(`${name} not found`)
    return match[1]
  }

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
