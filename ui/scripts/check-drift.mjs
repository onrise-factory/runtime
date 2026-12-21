import { mkdtempSync, readFileSync, readdirSync, rmSync, statSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, relative, resolve } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'

export function listFilesRecursively(dir) {
  const result = []

  function walk(current) {
    for (const entry of readdirSync(current)) {
      const full = join(current, entry)
      if (statSync(full).isDirectory()) {
        walk(full)
      } else {
        result.push(relative(dir, full))
      }
    }
  }

  walk(dir)
  return result.sort()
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
  const committedDir = resolve(uiRoot, '../internal/web/static')
  const freshDir = mkdtempSync(join(tmpdir(), 'onrise-ui-drift-'))
  try {
    await build({ root: uiRoot, build: { outDir: freshDir, emptyOutDir: true }, logLevel: 'warn' })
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
