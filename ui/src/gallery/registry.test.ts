import { describe, expect, it } from 'vitest'
import { registry, missingGalleryEntries } from './registry'

describe('gallery coverage', () => {
  it('detects an exported component missing from the registry', () => {
    expect(missingGalleryEntries(['AppShell', 'StatusBadge'], ['AppShell'])).toEqual(['StatusBadge'])
  })

  it('covers every discovered component export', () => {
    const modules = import.meta.glob('../components/*.tsx', { eager: true })
    const exports = Object.values(modules).flatMap((module) => Object.keys(module as object))
    expect(missingGalleryEntries(exports, registry.flatMap((page) => page.exports))).toEqual([])
  })
})
