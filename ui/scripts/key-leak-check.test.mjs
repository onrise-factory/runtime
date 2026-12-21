import { cpSync, existsSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from 'node:fs'
import { createHash } from 'node:crypto'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { afterEach, describe, expect, it } from 'vitest'
import { build } from 'vite'
import { buildFixtureWithLeak, findKeyLeaks, generateTestKey } from './key-leak-check.mjs'
import { compareTrees, listFilesRecursively } from './check-drift.mjs'

const uiRoot = fileURLToPath(new URL('..', import.meta.url))
const committedStaticDir = fileURLToPath(new URL('../../internal/web/static', import.meta.url))
const realViteTempDir = join(uiRoot, 'node_modules', '.vite-temp')

// Hashes every file's content, not just its name, so an in-place rewrite of
// an existing cache entry is caught too, not only a newly added file. Other
// test files in this run may legitimately build the real tree and touch
// node_modules/.vite-temp, so this snapshot is compared against another
// snapshot of the same real tree, not asserted to be empty.
function snapshotDir(dir) {
  if (!existsSync(dir)) return {}
  const snapshot = {}
  for (const file of listFilesRecursively(dir)) {
    snapshot[file] = createHash('sha256').update(readFileSync(join(dir, file))).digest('hex')
  }
  return snapshot
}

describe('generateTestKey', () => {
  it('produces a raw 32-byte seed, its hex and base64 forms, and a PEM', () => {
    const key = generateTestKey()
    expect(key.raw).toHaveLength(32)
    expect(key.pem).toContain('PRIVATE KEY')
    expect(key.rawHex).toHaveLength(64)
    expect(key.base64.length).toBeGreaterThan(0)
  })
})

describe('findKeyLeaks', () => {
  let dir

  afterEach(() => {
    rmSync(dir, { recursive: true, force: true })
  })

  it('flags a fixture file containing the raw seed bytes', () => {
    const key = generateTestKey()
    dir = mkdtempSync(join(tmpdir(), 'onrise-key-leak-raw-'))
    const file = join(dir, 'leaked.bin')
    writeFileSync(file, key.raw)
    expect(findKeyLeaks(dir, key)).toEqual([{ file, encoding: 'raw' }])
  })

  it('flags a fixture file containing the PEM form', () => {
    const key = generateTestKey()
    dir = mkdtempSync(join(tmpdir(), 'onrise-key-leak-pem-'))
    const file = join(dir, 'leaked.pem')
    writeFileSync(file, key.pem)
    expect(findKeyLeaks(dir, key)).toEqual([{ file, encoding: 'pem' }])
  })

  it('flags a fixture file containing the base64 form', () => {
    const key = generateTestKey()
    dir = mkdtempSync(join(tmpdir(), 'onrise-key-leak-positive-'))
    const file = join(dir, 'leaked.js')
    writeFileSync(file, `const k = "${key.base64}"`)
    expect(findKeyLeaks(dir, key)).toEqual([{ file, encoding: 'base64' }])
  })

  it('flags a fixture file containing the hex form', () => {
    const key = generateTestKey()
    dir = mkdtempSync(join(tmpdir(), 'onrise-key-leak-hex-'))
    const file = join(dir, 'leaked.js')
    writeFileSync(file, `const k = "${key.rawHex}"`)
    expect(findKeyLeaks(dir, key)).toEqual([{ file, encoding: 'hex' }])
  })

  it('finds nothing in a clean fixture', () => {
    const key = generateTestKey()
    dir = mkdtempSync(join(tmpdir(), 'onrise-key-leak-clean-'))
    writeFileSync(join(dir, 'clean.js'), 'console.log("hello")')
    expect(findKeyLeaks(dir, key)).toEqual([])
  })
})

describe('positive control: a build of this UI that intentionally exposes the key', () => {
  it('is caught by findKeyLeaks in every encoding it leaked, without touching the real checkout', async () => {
    const committedSnapshot = mkdtempSync(join(tmpdir(), 'onrise-key-leak-committed-snapshot-'))
    cpSync(committedStaticDir, committedSnapshot, { recursive: true })
    const beforeViteTempSnapshot = snapshotDir(realViteTempDir)
    const beforeTopLevel = readdirSync(uiRoot).sort()

    const key = generateTestKey()
    const { fixtureRoot, outDir } = await buildFixtureWithLeak(key)
    try {
      const hits = findKeyLeaks(outDir, key)
      const encodings = new Set(hits.map((hit) => hit.encoding))
      expect(encodings.has('raw')).toBe(true)
      expect(encodings.has('pem')).toBe(true)
      expect(encodings.has('base64')).toBe(true)

      const realTreeUntouched = compareTrees(committedStaticDir, committedSnapshot)
      expect(
        realTreeUntouched.ok,
        `real internal/web/static/ changed: ${realTreeUntouched.differences.join(', ')}`,
      ).toBe(true)
    } finally {
      rmSync(fixtureRoot, { recursive: true, force: true })
      rmSync(outDir, { recursive: true, force: true })
      rmSync(committedSnapshot, { recursive: true, force: true })
    }

    expect(snapshotDir(realViteTempDir)).toEqual(beforeViteTempSnapshot)
    expect(readdirSync(uiRoot).sort()).toEqual(beforeTopLevel)
  }, 30_000)
})

describe('the real build', () => {
  it('does not leak a key injected as plain, non-VITE_ env vars', async () => {
    const key = generateTestKey()
    const previous = {
      raw: process.env.ONRISE_TEST_KEY_RAW,
      pem: process.env.ONRISE_TEST_KEY_PEM,
      b64: process.env.ONRISE_TEST_KEY_B64,
    }
    process.env.ONRISE_TEST_KEY_RAW = key.rawHex
    process.env.ONRISE_TEST_KEY_PEM = key.pem
    process.env.ONRISE_TEST_KEY_B64 = key.base64
    const outDir = mkdtempSync(join(tmpdir(), 'onrise-key-leak-real-'))
    try {
      await build({ build: { outDir, emptyOutDir: true }, logLevel: 'silent' })
      expect(findKeyLeaks(outDir, key)).toEqual([])
    } finally {
      process.env.ONRISE_TEST_KEY_RAW = previous.raw
      process.env.ONRISE_TEST_KEY_PEM = previous.pem
      process.env.ONRISE_TEST_KEY_B64 = previous.b64
      rmSync(outDir, { recursive: true, force: true })
    }
  }, 60_000)
})
