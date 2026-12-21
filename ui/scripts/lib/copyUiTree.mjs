import { cpSync, symlinkSync } from 'node:fs'
import { join, relative, sep } from 'node:path'

const SKIP_DIRS = new Set(['node_modules', 'dist', '.git', 'coverage', 'test-results', 'playwright-report'])

export function copyUiSourceTree(uiRoot, destDir) {
  cpSync(uiRoot, destDir, {
    recursive: true,
    filter: (src) => {
      const rel = relative(uiRoot, src)
      if (rel === '') return true
      const [first] = rel.split(sep)
      return !SKIP_DIRS.has(first)
    },
  })
  symlinkSync(join(uiRoot, 'node_modules'), join(destDir, 'node_modules'), 'dir')
}
