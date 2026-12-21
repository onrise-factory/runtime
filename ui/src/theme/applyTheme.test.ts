import { describe, expect, it } from 'vitest'
import { applyDensity, applyMode, type ThemeDocument, type ThemeWindow } from './applyTheme'
import { DENSITY_STORAGE_KEY, MODE_STORAGE_KEY } from './constants'

function fakeDocument(): ThemeDocument {
  return { documentElement: { dataset: {} } }
}

function fakeWindow(options: { stored?: Record<string, string>; prefersDark?: boolean }): ThemeWindow {
  const store = options.stored ?? {}
  return {
    localStorage: {
      getItem: (key: string) => store[key] ?? null,
    },
    matchMedia: () => ({ matches: options.prefersDark ?? false }),
  }
}

describe('applyMode', () => {
  it('follows the OS preference when nothing is stored', () => {
    const doc = fakeDocument()
    applyMode(doc, fakeWindow({ prefersDark: true }))
    expect(doc.documentElement.dataset.mode).toBe('dark')
  })

  it('lets a valid localStorage override win over the OS preference', () => {
    const doc = fakeDocument()
    applyMode(doc, fakeWindow({ stored: { [MODE_STORAGE_KEY]: 'dark' }, prefersDark: false }))
    expect(doc.documentElement.dataset.mode).toBe('dark')
  })

  it('falls back to the OS preference on an invalid stored value', () => {
    const doc = fakeDocument()
    applyMode(doc, fakeWindow({ stored: { [MODE_STORAGE_KEY]: 'blue' }, prefersDark: false }))
    expect(doc.documentElement.dataset.mode).toBe('light')
  })
})

describe('applyDensity', () => {
  it('defaults to comfortable independently of a dark mode override', () => {
    const doc = fakeDocument()
    applyMode(doc, fakeWindow({ stored: { [MODE_STORAGE_KEY]: 'dark' } }))
    applyDensity(doc, fakeWindow({}))
    expect(doc.documentElement.dataset.mode).toBe('dark')
    expect(doc.documentElement.dataset.density).toBe('comfortable')
  })

  it('applies a stored compact density without changing a light mode override', () => {
    const doc = fakeDocument()
    applyMode(doc, fakeWindow({ stored: { [MODE_STORAGE_KEY]: 'light' } }))
    applyDensity(doc, fakeWindow({ stored: { [DENSITY_STORAGE_KEY]: 'compact' } }))
    expect(doc.documentElement.dataset.mode).toBe('light')
    expect(doc.documentElement.dataset.density).toBe('compact')
  })
})
