import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { compareTrees } from '../../scripts/check-drift.mjs'

let freshDir: string
let committedDir: string

beforeEach(() => {
  freshDir = mkdtempSync(join(tmpdir(), 'onrise-drift-fresh-'))
  committedDir = mkdtempSync(join(tmpdir(), 'onrise-drift-committed-'))
})

afterEach(() => {
  rmSync(freshDir, { recursive: true, force: true })
  rmSync(committedDir, { recursive: true, force: true })
})

function write(dir: string, relativePath: string, content: string): void {
  const full = join(dir, relativePath)
  mkdirSync(join(full, '..'), { recursive: true })
  writeFileSync(full, content)
}

describe('compareTrees', () => {
  it('succeeds when the trees are byte-identical', () => {
    write(freshDir, 'index.html', 'same')
    write(committedDir, 'index.html', 'same')
    const result = compareTrees(freshDir, committedDir)
    expect(result.ok).toBe(true)
    expect(result.differences).toEqual([])
  })

  it('fails and names the file when its content differs', () => {
    write(freshDir, 'assets/app.js', 'fresh content')
    write(committedDir, 'assets/app.js', 'committed content')
    const result = compareTrees(freshDir, committedDir)
    expect(result.ok).toBe(false)
    expect(result.differences).toEqual([`content differs: ${join('assets', 'app.js')}`])
  })

  it('fails and names an extra file in the fresh tree as missing from committed', () => {
    write(freshDir, 'index.html', 'same')
    write(committedDir, 'index.html', 'same')
    write(freshDir, 'extra.js', 'new file')
    const result = compareTrees(freshDir, committedDir)
    expect(result.ok).toBe(false)
    expect(result.differences).toEqual(['missing from committed output: extra.js'])
  })

  it('fails and names a file missing from the fresh tree', () => {
    write(freshDir, 'index.html', 'same')
    write(committedDir, 'index.html', 'same')
    write(committedDir, 'stale.js', 'old file')
    const result = compareTrees(freshDir, committedDir)
    expect(result.ok).toBe(false)
    expect(result.differences).toEqual(['missing from fresh build: stale.js'])
  })
})
