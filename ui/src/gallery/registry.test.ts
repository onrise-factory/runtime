import { describe, expect, it } from 'vitest'
import { registry, missingGalleryEntries } from './registry'

describe('gallery coverage', () => {
  it('detects an exported component missing from the registry', () => {
    expect(missingGalleryEntries(['AppShell', 'StatusBadge'], ['AppShell'])).toEqual(['StatusBadge'])
  })

  it('covers every discovered component export', () => {
    const modules = import.meta.glob(['../components/*.tsx', '!../components/*.test.tsx'], { eager: true })
    const exports = Object.values(modules).flatMap((module) => Object.entries(module as object).filter(([name, value]) => /^[A-Z][a-z]/.test(name) && typeof value === 'function').map(([name]) => name))
    expect(missingGalleryEntries(exports, registry.flatMap((page) => page.exports))).toEqual([])
  })
})
