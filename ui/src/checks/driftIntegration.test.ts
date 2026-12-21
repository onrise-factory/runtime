import { spawnSync } from 'node:child_process'
import { cpSync, existsSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from 'node:fs'
import { createHash } from 'node:crypto'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { describe, expect, it } from 'vitest'
import { compareTrees, listFilesRecursively } from '../../scripts/check-drift.mjs'
import { copyUiSourceTree } from '../../scripts/lib/copyUiTree.mjs'

// Vitest's transformed import.meta.url is not a real file:// URL, so these
// are resolved against process.cwd() (vitest always runs with cwd = ui/).
const uiRoot = resolve(process.cwd())
const committedStaticDir = resolve(uiRoot, '../internal/web/static')
const npmBin = process.platform === 'win32' ? 'npm.cmd' : 'npm'

// Hashes every file's content, not just its name, so an in-place rewrite of
// an existing cache entry (e.g. Vite's deps _metadata.json) is caught too,
// not only a newly added file. Other test files in this run may legitimately
// build the real tree and touch these directories, so this snapshot is
// compared against another snapshot of the same real tree, not asserted to
// be empty.
function snapshotDir(dir: string): Record<string, string> {
  if (!existsSync(dir)) return {}
  const snapshot: Record<string, string> = {}
  for (const file of listFilesRecursively(dir)) {
    snapshot[file] = createHash('sha256').update(readFileSync(join(dir, file))).digest('hex')
  }
  return snapshot
}

function runCheckDrift(cwd: string, committedDir: string) {
  return spawnSync(npmBin, ['run', 'check:drift'], {
    cwd,
    // Vitest sets NODE_ENV=test/VITEST=true on itself; inheriting those into
    // the build would bundle dependencies' dev builds instead of production
    // ones, which is both wrong and non-deterministic between runs.
    env: { ...process.env, NODE_ENV: 'production', VITEST: undefined, ONRISE_DRIFT_COMMITTED_DIR: committedDir },
    encoding: 'utf8',
  })
}

describe('the real `npm run check:drift` command', () => {
  it('exits 0 against an unmodified copy, then fails naming the file after a real source edit, without ever touching the real checkout', () => {
    // Snapshot every place a build of the copy could leak a file into the
    // real checkout, so a symlinked or shared node_modules would be caught.
    const realViteDir = join(uiRoot, 'node_modules', '.vite')
    const realViteTempDir = join(uiRoot, 'node_modules', '.vite-temp')
    const beforeViteSnapshot = snapshotDir(realViteDir)
    const beforeViteTempSnapshot = snapshotDir(realViteTempDir)
    const beforeTopLevel = readdirSync(uiRoot).sort()

    const tempUiCopy = mkdtempSync(join(tmpdir(), 'onrise-ui-drift-src-'))
    const committedCopy = mkdtempSync(join(tmpdir(), 'onrise-ui-drift-committed-'))

    try {
      // The build runs against this throwaway copy, never the real ui/ tree -
      // including its node_modules, which is a real copy, not a symlink.
      copyUiSourceTree(uiRoot, tempUiCopy)
      // The "committed output" check:drift is run against is a copy too.
      cpSync(committedStaticDir, committedCopy, { recursive: true })

      const clean = runCheckDrift(tempUiCopy, committedCopy)
      expect(clean.status, `stderr: ${clean.stderr}\nstdout: ${clean.stdout}`).toBe(0)
      expect(clean.stdout).toContain('No build drift')

      const constantsPath = join(tempUiCopy, 'src/theme/constants.ts')
      const original = readFileSync(constantsPath, 'utf8')
      expect(original).toContain("'onrise-ui-mode'")
      writeFileSync(constantsPath, original.replace("'onrise-ui-mode'", "'onrise-ui-mode-drift-probe'"))

      const dirty = runCheckDrift(tempUiCopy, committedCopy)
      expect(dirty.status).not.toBe(0)
      // theme-bootstrap.js is unhashed, so the edited constant shows up as a
      // content difference in the same filename rather than a renamed asset.
      expect(dirty.stderr).toContain('content differs: theme-bootstrap.js')

      const realTreeUntouched = compareTrees(committedStaticDir, committedCopy)
      expect(
        realTreeUntouched.ok,
        `real internal/web/static/ changed: ${realTreeUntouched.differences.join(', ')}`,
      ).toBe(true)
    } finally {
      rmSync(tempUiCopy, { recursive: true, force: true })
      rmSync(committedCopy, { recursive: true, force: true })
    }

    expect(snapshotDir(realViteDir)).toEqual(beforeViteSnapshot)
    expect(snapshotDir(realViteTempDir)).toEqual(beforeViteTempSnapshot)
    expect(readdirSync(uiRoot).sort()).toEqual(beforeTopLevel)
  }, 30000)
})
