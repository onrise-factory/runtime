import { generateKeyPairSync } from 'node:crypto'
import { mkdirSync, mkdtempSync, readFileSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { pathToFileURL } from 'node:url'
import { walkFiles } from './lib/walk.mjs'

export function generateTestKey() {
  const { privateKey } = generateKeyPairSync('ed25519')
  const der = privateKey.export({ type: 'pkcs8', format: 'der' })
  const raw = der.subarray(der.length - 32)
  const pem = privateKey.export({ type: 'pkcs8', format: 'pem' })
  return { rawHex: raw.toString('hex'), pem, base64: raw.toString('base64') }
}

function encodingNameFor(key, needle) {
  if (needle === key.rawHex) return 'raw'
  if (needle === key.pem) return 'pem'
  return 'base64'
}

export function findKeyLeaks(dir, key) {
  const needles = [key.rawHex, key.pem, key.base64]
  const hits = []
  for (const file of walkFiles(dir)) {
    const text = readFileSync(file, 'utf8')
    for (const needle of needles) {
      if (text.includes(needle)) {
        hits.push({ file, encoding: encodingNameFor(key, needle) })
      }
    }
  }
  return hits
}

export async function buildFixtureWithLeak(key) {
  const fixtureRoot = mkdtempSync(join(tmpdir(), 'onrise-key-leak-fixture-'))
  mkdirSync(join(fixtureRoot, 'src'), { recursive: true })
  writeFileSync(
    join(fixtureRoot, 'index.html'),
    '<!doctype html><html><head></head><body><script type="module" src="/src/main.ts"></script></body></html>',
  )
  writeFileSync(join(fixtureRoot, 'src', 'main.ts'), 'console.log(import.meta.env.VITE_TEST_KEY)\n')
  const outDir = join(fixtureRoot, 'dist')
  const { build } = await import('vite')
  await build({
    root: fixtureRoot,
    configFile: false,
    logLevel: 'silent',
    build: { outDir, minify: false },
    define: {
      'import.meta.env.VITE_TEST_KEY': JSON.stringify(key.base64),
    },
  })
  return { fixtureRoot, outDir }
}

async function runCli() {
  const key = generateTestKey()
  process.env.ONRISE_TEST_KEY_RAW = key.rawHex
  process.env.ONRISE_TEST_KEY_PEM = key.pem
  process.env.ONRISE_TEST_KEY_B64 = key.base64

  const { build } = await import('vite')
  const outDir = mkdtempSync(join(tmpdir(), 'onrise-key-leak-'))
  await build({ build: { outDir, emptyOutDir: true }, logLevel: 'silent' })
  const hits = findKeyLeaks(outDir, key)
  if (hits.length > 0) {
    console.error('test key material leaked into the build output:')
    for (const hit of hits) console.error(`  - ${hit.encoding} in ${hit.file}`)
    process.exitCode = 1
    return
  }
  console.log('key-leak check passed: no encoding of the injected test key was found in the build output.')
}

const isMain = process.argv[1] !== undefined && import.meta.url === pathToFileURL(process.argv[1]).href
if (isMain) {
  await runCli()
}
