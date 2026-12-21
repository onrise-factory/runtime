import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { describe, expect, it } from 'vitest'
import { checkSpecifier, extractSpecifiers, findGoImportViolations } from './noGoImports'

const uiRoot = resolve(process.cwd())

describe('extractSpecifiers', () => {
  it('finds import, dynamic import, require and side-effect specifiers', () => {
    const source = [
      "import x from './x'",
      "import('./y')",
      "require('./z')",
      "import './w'",
      "export { a } from './a'",
    ].join('\n')
    expect(extractSpecifiers(source).sort()).toEqual(['./a', './w', './x', './y', './z'])
  })
})

describe('checkSpecifier', () => {
  it('flags an alias import that resolves outside ui/', () => {
    const reason = checkSpecifier('@/../../cmd/main', resolve(uiRoot, 'src/foo'), uiRoot)
    expect(reason).toBe('resolves outside ui/')
  })

  it('flags an absolute import of a .go file', () => {
    const reason = checkSpecifier('/../../internal/web/settings_theme.go', resolve(uiRoot, 'src/foo'), uiRoot)
    expect(reason).toBe('resolves to a Go source file')
  })

  it('flags the runtime Go module path', () => {
    const reason = checkSpecifier(
      'github.com/onrise-factory/runtime/internal/web',
      resolve(uiRoot, 'src/foo'),
      uiRoot,
    )
    expect(reason).toBe('names the runtime Go module path')
  })

  it('allows a bare npm package specifier', () => {
    expect(checkSpecifier('react', resolve(uiRoot, 'src/foo'), uiRoot)).toBeNull()
  })

  it('allows a relative import that stays inside ui/', () => {
    expect(checkSpecifier('./applyTheme', resolve(uiRoot, 'src/theme'), uiRoot)).toBeNull()
  })
})

describe('findGoImportViolations', () => {
  it('finds no violations in the real ui/ source tree', () => {
    expect(findGoImportViolations(uiRoot)).toEqual([])
  })

  it('flags both an aliased and an absolute import that escape a fixture project', () => {
    const fixtureRoot = mkdtempSync(join(tmpdir(), 'no-go-imports-fixture-'))
    mkdirSync(join(fixtureRoot, 'src'), { recursive: true })
    // Built from fragments, not a literal "import ... from '...'" line, so this
    // fixture's own text does not get flagged when this suite scans the real tree.
    const aliasLine = ['import alias ', 'from ', ["'@", "/../../cmd/main'"].join('')].join('')
    const absoluteLine = ['import absolute ', 'from ', ["'/../../internal/web/settings_theme", '.go', "'"].join('')].join(
      '',
    )
    writeFileSync(join(fixtureRoot, 'src', 'bad.ts'), [aliasLine, absoluteLine].join('\n'))
    try {
      const violations = findGoImportViolations(fixtureRoot)
      expect(violations.map((violation) => violation.reason).sort()).toEqual([
        'resolves outside ui/',
        'resolves to a Go source file',
      ])
    } finally {
      rmSync(fixtureRoot, { recursive: true, force: true })
    }
  })
})
