import { mkdtempSync, readdirSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { build } from 'vite'
import { scanBuiltOutput, scanCss, scanHtml, scanTextForForbiddenStrings } from './scan-built-output.mjs'

describe('scanHtml', () => {
  it('flags a script tag without a src attribute', () => {
    const violations = scanHtml('<html><head><script>alert(1)</script></head><body></body></html>', 'fixture.html')
    expect(violations.some((v) => v.includes('without a src attribute'))).toBe(true)
  })

  it('flags a style element', () => {
    const violations = scanHtml('<html><head><style>body{color:red}</style></head><body></body></html>', 'fixture.html')
    expect(violations.some((v) => v.includes('<style> element'))).toBe(true)
  })

  it('flags an inline event handler attribute', () => {
    const violations = scanHtml('<html><body><button onclick="x()">go</button></body></html>', 'fixture.html')
    expect(violations.some((v) => v.includes('onclick'))).toBe(true)
  })

  it('flags a style attribute', () => {
    const violations = scanHtml('<html><body><div style="color:red"></div></body></html>', 'fixture.html')
    expect(violations.some((v) => v.includes('style attribute'))).toBe(true)
  })

  it('flags a non-relative src/href scheme', () => {
    const cases = [
      '<html><body><script src="https://evil.example/x.js"></script></body></html>',
      '<html><body><link href="//evil.example/x.css"></body></html>',
      '<html><body><img src="data:image/png;base64,AAAA"></body></html>',
    ]
    for (const html of cases) {
      const violations = scanHtml(html, 'fixture.html')
      expect(violations.some((v) => v.includes('non-relative'))).toBe(true)
    }
  })

  it('reports a clean document as clean', () => {
    const violations = scanHtml(
      '<html><head><script src="/a.js"></script></head><body><div id="root"></div></body></html>',
      'fixture.html',
    )
    expect(violations).toEqual([])
  })
})

describe('scanCss', () => {
  it('flags a non-relative CSS url()', () => {
    expect(scanCss("body { background: url('https://evil.example/x.png'); }", 'fixture.css')).toHaveLength(1)
  })

  it('allows a relative CSS url()', () => {
    expect(scanCss("body { background: url('/icons/x.svg'); }", 'fixture.css')).toEqual([])
  })
})

describe('scanTextForForbiddenStrings', () => {
  it('flags each forbidden substring', () => {
    expect(scanTextForForbiddenStrings('uses ed25519 somewhere', 'f.js')).toHaveLength(1)
    expect(scanTextForForbiddenStrings('reads ONRISE_HOME', 'f.js')).toHaveLength(1)
    expect(scanTextForForbiddenStrings('path keys/private', 'f.js')).toHaveLength(1)
  })

  it('reports clean text as clean', () => {
    expect(scanTextForForbiddenStrings('nothing secret here', 'f.js')).toEqual([])
  })
})

describe('scanBuiltOutput against a seeded fixture', () => {
  it('flags every seeded violation', () => {
    const fixtureDir = mkdtempSync(join(tmpdir(), 'onrise-scan-fixture-'))
    writeFileSync(
      join(fixtureDir, 'bad.html'),
      '<html><head><script>alert(1)</script></head><body onclick="x()"><img src="https://evil.example/x.png"></body></html>',
    )
    writeFileSync(join(fixtureDir, 'secret.js'), 'const home = "ONRISE_HOME"')
    try {
      const violations = scanBuiltOutput(fixtureDir)
      expect(violations.length).toBeGreaterThanOrEqual(3)
    } finally {
      rmSync(fixtureDir, { recursive: true, force: true })
    }
  })

  it('reports a clean fixture as clean', () => {
    const fixtureDir = mkdtempSync(join(tmpdir(), 'onrise-scan-fixture-clean-'))
    const clean = '<html><head><script src="/a.js"></script></head><body></body></html>'
    writeFileSync(join(fixtureDir, 'index.html'), clean)
    writeFileSync(join(fixtureDir, 'gallery.html'), clean)
    try {
      expect(scanBuiltOutput(fixtureDir)).toEqual([])
    } finally {
      rmSync(fixtureDir, { recursive: true, force: true })
    }
  })
})

describe('scanBuiltOutput refuses to pass vacuously', () => {
  it('flags an empty output directory', () => {
    const fixtureDir = mkdtempSync(join(tmpdir(), 'onrise-scan-fixture-empty-'))
    try {
      const violations = scanBuiltOutput(fixtureDir)
      expect(violations.some((v) => v.includes('build output directory is empty'))).toBe(true)
      expect(violations.some((v) => v.includes('missing required entry point index.html'))).toBe(true)
      expect(violations.some((v) => v.includes('missing required entry point gallery.html'))).toBe(true)
    } finally {
      rmSync(fixtureDir, { recursive: true, force: true })
    }
  })

  it('flags a non-empty output directory missing the gallery entry point', () => {
    const fixtureDir = mkdtempSync(join(tmpdir(), 'onrise-scan-fixture-missing-entry-'))
    writeFileSync(join(fixtureDir, 'index.html'), '<html><head></head><body></body></html>')
    try {
      const violations = scanBuiltOutput(fixtureDir)
      expect(violations.some((v) => v.includes('missing required entry point gallery.html'))).toBe(true)
      expect(violations.some((v) => v.includes('missing required entry point index.html'))).toBe(false)
    } finally {
      rmSync(fixtureDir, { recursive: true, force: true })
    }
  })
})

describe('scanBuiltOutput against the real build', () => {
  const outDir = mkdtempSync(join(tmpdir(), 'onrise-scan-real-'))

  beforeAll(async () => {
    // Without this, loading vite.config.ts bundles it into the real
    // node_modules/.vite-temp regardless of outDir, which can race with any
    // other test file's own real-project build running concurrently.
    await build({ configLoader: 'native', build: { outDir, emptyOutDir: true }, logLevel: 'silent' })
  }, 60_000)

  afterAll(() => {
    rmSync(outDir, { recursive: true, force: true })
  })

  it('has no files to scan skipped by accident', () => {
    expect(readdirSync(outDir).length).toBeGreaterThan(0)
  })

  it('is clean', () => {
    expect(scanBuiltOutput(outDir)).toEqual([])
  })
})
