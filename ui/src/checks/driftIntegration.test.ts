import { cpSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { describe, expect, it } from 'vitest'
import { build } from 'vite'
import { compareTrees } from '../../scripts/check-drift.mjs'
import { copyUiSourceTree } from '../../scripts/lib/copyUiTree.mjs'

// Vitest's transformed import.meta.url is not a real file:// URL, so these
// are resolved against process.cwd() (vitest always runs with cwd = ui/).
const uiRoot = resolve(process.cwd())
const committedStaticDir = resolve(uiRoot, '../internal/web/static')

describe('the drift check catches a real source-only change', () => {
  it('fails, naming the changed file, without ever touching the committed output', async () => {
    const tempUiCopy = mkdtempSync(join(tmpdir(), 'onrise-ui-drift-src-'))
    const freshOutDir = mkdtempSync(join(tmpdir(), 'onrise-ui-drift-fresh-'))
    const committedCopy = mkdtempSync(join(tmpdir(), 'onrise-ui-drift-committed-'))

    try {
      // The build runs against this throwaway copy, never the real ui/ tree.
      copyUiSourceTree(uiRoot, tempUiCopy)
      // The "committed output" the fresh build is checked against is a copy too.
      cpSync(committedStaticDir, committedCopy, { recursive: true })

      const constantsPath = join(tempUiCopy, 'src/theme/constants.ts')
      const original = readFileSync(constantsPath, 'utf8')
      expect(original).toContain("'onrise-ui-mode'")
      writeFileSync(constantsPath, original.replace("'onrise-ui-mode'", "'onrise-ui-mode-drift-probe'"))

      await build({ root: tempUiCopy, build: { outDir: freshOutDir, emptyOutDir: true }, logLevel: 'silent' })

      const { ok, differences } = compareTrees(freshOutDir, committedCopy)

      expect(ok).toBe(false)
      // theme-bootstrap.js is unhashed, so the edited constant shows up as a
      // content difference in the same filename rather than a renamed asset.
      expect(differences).toContain('content differs: theme-bootstrap.js')

      const realTreeUntouched = compareTrees(committedStaticDir, committedCopy)
      expect(
        realTreeUntouched.ok,
        `real internal/web/static/ changed: ${realTreeUntouched.differences.join(', ')}`,
      ).toBe(true)
    } finally {
      rmSync(tempUiCopy, { recursive: true, force: true })
      rmSync(freshOutDir, { recursive: true, force: true })
      rmSync(committedCopy, { recursive: true, force: true })
    }
  }, 30000)
})
