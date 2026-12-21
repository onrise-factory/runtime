import { mkdtempSync, readFileSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, relative, resolve } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { walkFiles } from './lib/walk.mjs'

export function listFilesRecursively(dir) {
  return walkFiles(dir)
    .map((full) => relative(dir, full))
    .sort()
}

export function compareTrees(freshDir, committedDir) {
  const differences = []
  const freshFiles = new Set(listFilesRecursively(freshDir))
  const committedFiles = new Set(listFilesRecursively(committedDir))

  for (const file of freshFiles) {
    if (!committedFiles.has(file)) {
      differences.push(`missing from committed output: ${file}`)
    }
  }
  for (const file of committedFiles) {
    if (!freshFiles.has(file)) {
      differences.push(`missing from fresh build: ${file}`)
    }
  }
  for (const file of freshFiles) {
    if (!committedFiles.has(file)) continue
    const freshContent = readFileSync(join(freshDir, file))
    const committedContent = readFileSync(join(committedDir, file))
    if (!freshContent.equals(committedContent)) {
      differences.push(`content differs: ${file}`)
    }
  }

  return { ok: differences.length === 0, differences: differences.sort() }
}

async function runCli() {
  const { build } = await import('vite')
  const uiRoot = fileURLToPath(new URL('..', import.meta.url))
  // Overridable so a test can point this at an isolated copy of the
  // committed output instead of the real internal/web/static/.
  const committedDir = process.env.ONRISE_DRIFT_COMMITTED_DIR
    ? resolve(process.env.ONRISE_DRIFT_COMMITTED_DIR)
    : resolve(uiRoot, '../internal/web/static')
  const freshDir = mkdtempSync(join(tmpdir(), 'onrise-ui-drift-'))
  try {
    await build({ root: uiRoot, configLoader: 'native', build: { outDir: freshDir, emptyOutDir: true }, logLevel: 'warn' })
    const { ok, differences } = compareTrees(freshDir, committedDir)
    if (!ok) {
      console.error('Build drift detected between a fresh build and the committed internal/web/static/:')
      for (const difference of differences) console.error(`  - ${difference}`)
      process.exitCode = 1
      return
    }
    console.log('No build drift: internal/web/static/ matches a fresh build.')
  } finally {
    rmSync(freshDir, { recursive: true, force: true })
  }
}

const isMain = process.argv[1] !== undefined && import.meta.url === pathToFileURL(process.argv[1]).href
if (isMain) {
  await runCli()
}
