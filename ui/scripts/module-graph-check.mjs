import { pathToFileURL } from 'node:url'

const FORBIDDEN_PACKAGE_SUBSTRING = 'internal/signer'
const REQUIRED_ENTRY_SUFFIXES = ['src/main.tsx', 'src/theme/bootstrap.entry.ts']

export async function collectModuleGraph() {
  const { build } = await import('vite')
  // Without this, loading vite.config.ts bundles it into the real
  // node_modules/.vite-temp regardless of build.write, which can race with
  // any other test file's own real-project build running concurrently.
  const result = await build({ configLoader: 'native', build: { write: false }, logLevel: 'silent' })
  const outputs = Array.isArray(result) ? result : [result]
  const moduleIds = new Set()
  for (const output of outputs) {
    if (!('output' in output)) continue
    for (const chunk of output.output) {
      if (chunk.type === 'chunk') {
        for (const id of chunk.moduleIds) moduleIds.add(id)
      }
    }
  }
  return [...moduleIds]
}

export function findSignerReferences(moduleIds) {
  return moduleIds.filter((id) => id.includes(FORBIDDEN_PACKAGE_SUBSTRING))
}

export function missingEntryPoints(moduleIds) {
  return REQUIRED_ENTRY_SUFFIXES.filter((suffix) => !moduleIds.some((id) => id.replaceAll('\\', '/').endsWith(suffix)))
}

async function runCli() {
  const moduleIds = await collectModuleGraph()
  if (moduleIds.length === 0) {
    console.error('module graph check failed: the collected graph is empty')
    process.exitCode = 1
    return
  }
  const missing = missingEntryPoints(moduleIds)
  if (missing.length > 0) {
    console.error('module graph check failed: missing required entry point(s):')
    for (const entry of missing) console.error(`  - ${entry}`)
    process.exitCode = 1
    return
  }
  const signerRefs = findSignerReferences(moduleIds)
  if (signerRefs.length > 0) {
    console.error(`${FORBIDDEN_PACKAGE_SUBSTRING} is reachable from the build graph:`)
    for (const ref of signerRefs) console.error(`  - ${ref}`)
    process.exitCode = 1
    return
  }
  console.log(`module graph check passed (${moduleIds.length} modules, no ${FORBIDDEN_PACKAGE_SUBSTRING} reference).`)
}

const isMain = process.argv[1] !== undefined && import.meta.url === pathToFileURL(process.argv[1]).href
if (isMain) {
  await runCli()
}
