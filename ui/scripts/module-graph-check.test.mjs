import { describe, expect, it } from 'vitest'
import { collectModuleGraph, findSignerReferences, missingEntryPoints } from './module-graph-check.mjs'

describe('findSignerReferences', () => {
  it('flags a fixture id containing internal/signer', () => {
    const fixture = ['/ui/src/main.tsx', '/runtime/internal/signer/file.ts', '/ui/src/theme/applyTheme.ts']
    expect(findSignerReferences(fixture)).toEqual(['/runtime/internal/signer/file.ts'])
  })

  it('reports a clean fixture as clean', () => {
    expect(findSignerReferences(['/ui/src/main.tsx', '/ui/src/theme/applyTheme.ts'])).toEqual([])
  })
})

describe('missingEntryPoints', () => {
  it('flags both required entries as missing from an empty graph', () => {
    expect(missingEntryPoints([])).toHaveLength(2)
  })

  it('finds nothing missing once both entries are present', () => {
    expect(missingEntryPoints(['/ui/src/main.tsx', '/ui/src/theme/bootstrap.entry.ts'])).toEqual([])
  })
})

describe('collectModuleGraph against the real build', () => {
  it('is non-empty, contains both entry points and no internal/signer reference', async () => {
    const moduleIds = await collectModuleGraph()
    expect(moduleIds.length).toBeGreaterThan(0)
    expect(missingEntryPoints(moduleIds)).toEqual([])
    expect(findSignerReferences(moduleIds)).toEqual([])
  }, 60_000)
})
