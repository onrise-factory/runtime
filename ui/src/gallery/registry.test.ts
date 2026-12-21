import { describe, expect, it } from 'vitest'
import { render, within } from '@testing-library/react'
import { createElement } from 'react'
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

  it('registers and renders the documented run and approval variants', () => {
    const expected = {
      'run-detail': ['TranscriptTail: normal', 'TranscriptTail: 500 × 2,000 stress', 'RunTabs: transcript, checks, evidence, files'],
      approval: ['GateCard: pending', 'GateCard: no approvals', 'GateCard: reordered', 'RejectDialog: standalone'],
    }
    for (const [id, variants] of Object.entries(expected)) {
      const page = registry.find((entry) => entry.id === id)
      expect(page?.variants).toEqual(variants)
      const view = render(createElement(page!.component))
      for (const variant of variants) {
        if (variant.startsWith('GateCard') || variant.startsWith('RejectDialog')) expect(view.getByText(variant.replace(':', ' —'))).toBeVisible()
      }
      if (id === 'run-detail') {
        expect(within(view.container).getAllByRole('tab')).toHaveLength(4)
        expect(within(view.container).getAllByTestId('transcript-line')).toHaveLength(514)
      }
      view.unmount()
    }
  })
})
