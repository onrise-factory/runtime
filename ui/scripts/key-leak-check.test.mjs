import { mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { afterEach, describe, expect, it } from 'vitest'
import { build } from 'vite'
import { buildFixtureWithLeak, findKeyLeaks, generateTestKey } from './key-leak-check.mjs'

describe('generateTestKey', () => {
  it('produces a PEM, a 32-byte raw hex seed and a base64 form', () => {
    const key = generateTestKey()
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

  it('flags a fixture file containing the base64 form', () => {
    const key = generateTestKey()
    dir = mkdtempSync(join(tmpdir(), 'onrise-key-leak-positive-'))
    writeFileSync(join(dir, 'leaked.js'), `const k = "${key.base64}"`)
    const hits = findKeyLeaks(dir, key)
    expect(hits).toEqual([{ file: join(dir, 'leaked.js'), encoding: 'base64' }])
  })

  it('finds nothing in a clean fixture', () => {
    const key = generateTestKey()
    dir = mkdtempSync(join(tmpdir(), 'onrise-key-leak-clean-'))
    writeFileSync(join(dir, 'clean.js'), 'console.log("hello")')
    expect(findKeyLeaks(dir, key)).toEqual([])
  })
})

describe('positive control: a build that intentionally exposes the key', () => {
  it('is caught by findKeyLeaks', async () => {
    const key = generateTestKey()
    const { fixtureRoot, outDir } = await buildFixtureWithLeak(key)
    try {
      const hits = findKeyLeaks(outDir, key)
      expect(hits.length).toBeGreaterThan(0)
      expect(hits.some((hit) => hit.encoding === 'base64')).toBe(true)
    } finally {
      rmSync(fixtureRoot, { recursive: true, force: true })
    }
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
