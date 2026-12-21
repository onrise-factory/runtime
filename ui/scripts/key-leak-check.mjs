import { generateKeyPairSync } from 'node:crypto'
import { mkdirSync, mkdtempSync, readFileSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { walkFiles } from './lib/walk.mjs'
import { copyUiSourceTree } from './lib/copyUiTree.mjs'

const uiRoot = fileURLToPath(new URL('..', import.meta.url))

export function generateTestKey() {
  const { privateKey } = generateKeyPairSync('ed25519')
  const der = privateKey.export({ type: 'pkcs8', format: 'der' })
  const raw = der.subarray(der.length - 32)
  const pem = privateKey.export({ type: 'pkcs8', format: 'pem' })
  return { raw, rawHex: raw.toString('hex'), pem, base64: raw.toString('base64') }
}

function needlesFor(key) {
  return [
    { encoding: 'raw', needle: key.raw },
    { encoding: 'pem', needle: Buffer.from(key.pem, 'utf8') },
    { encoding: 'base64', needle: Buffer.from(key.base64, 'utf8') },
    { encoding: 'hex', needle: Buffer.from(key.rawHex, 'utf8') },
  ]
}

export function findKeyLeaks(dir, key) {
  const needles = needlesFor(key)
  const hits = []
  for (const file of walkFiles(dir)) {
    const content = readFileSync(file)
    for (const { encoding, needle } of needles) {
      if (content.indexOf(needle) !== -1) {
        hits.push({ file, encoding })
      }
    }
  }
  return hits
}

export async function buildFixtureWithLeak(key) {
  const fixtureRoot = mkdtempSync(join(tmpdir(), 'onrise-ui-key-leak-fixture-'))
  copyUiSourceTree(uiRoot, fixtureRoot)

  // A public asset is copied into the build byte-for-byte, unprocessed -
  // the realistic way raw key bytes (as opposed to a string encoding of
  // them) would end up in built output.
  mkdirSync(join(fixtureRoot, 'public'), { recursive: true })
  writeFileSync(join(fixtureRoot, 'public', 'leaked-key.bin'), key.raw)

  const mainPath = join(fixtureRoot, 'src', 'main.tsx')
  const original = readFileSync(mainPath, 'utf8')
  writeFileSync(
    mainPath,
    `${original}\nconsole.log(import.meta.env.VITE_TEST_KEY_PEM, import.meta.env.VITE_TEST_KEY_B64)\n`,
  )

  const outDir = mkdtempSync(join(tmpdir(), 'onrise-ui-key-leak-fixture-out-'))
  const { build } = await import('vite')
  await build({
    root: fixtureRoot,
    // Without this, loading the fixture's (TypeScript) vite.config.ts still
    // bundles it into node_modules/.vite-temp under the real process cwd
    // (the real ui/), not under root - 'runner' loads it without that step.
    configLoader: 'native',
    build: { outDir, emptyOutDir: true },
    logLevel: 'silent',
    define: {
      'import.meta.env.VITE_TEST_KEY_PEM': JSON.stringify(key.pem),
      'import.meta.env.VITE_TEST_KEY_B64': JSON.stringify(key.base64),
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
  await build({ configLoader: 'native', build: { outDir, emptyOutDir: true }, logLevel: 'silent' })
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
