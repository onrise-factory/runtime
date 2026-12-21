import { readFileSync, readdirSync, statSync } from 'node:fs'
import { join, resolve, sep } from 'node:path'

const RUNTIME_MODULE_PATH = 'github.com/onrise-factory/runtime'
const SOURCE_EXTENSIONS = new Set(['.ts', '.tsx', '.js', '.jsx', '.mjs', '.cjs'])
const EXCLUDED_DIRS = new Set(['node_modules', 'dist', '.git', 'coverage', 'test-results', 'playwright-report', '.visual-browser'])

export interface Violation {
  file: string
  specifier: string
  reason: string
}

const SPECIFIER_PATTERNS = [
  /\bfrom\s+['"]([^'"]+)['"]/g,
  /\bimport\(\s*['"]([^'"]+)['"]/g,
  /\brequire\(\s*['"]([^'"]+)['"]/g,
  /^\s*import\s+['"]([^'"]+)['"]/gm,
]

export function extractSpecifiers(source: string): string[] {
  const specifiers = new Set<string>()
  for (const pattern of SPECIFIER_PATTERNS) {
    pattern.lastIndex = 0
    let match: RegExpExecArray | null
    while ((match = pattern.exec(source))) {
      specifiers.add(match[1])
    }
  }
  return [...specifiers]
}

function resolveSpecifier(specifier: string, fileDir: string, uiRoot: string): string | null {
  if (specifier.startsWith('.')) return resolve(fileDir, specifier)
  if (specifier.startsWith('@/')) return resolve(uiRoot, 'src', specifier.slice(2))
  if (specifier.startsWith('/')) return resolve(uiRoot, `.${specifier}`)
  return null
}

export function checkSpecifier(specifier: string, fileDir: string, uiRoot: string): string | null {
  if (specifier === RUNTIME_MODULE_PATH || specifier.startsWith(`${RUNTIME_MODULE_PATH}/`)) {
    return 'names the runtime Go module path'
  }
  const resolved = resolveSpecifier(specifier, fileDir, uiRoot)
  if (resolved === null) return null
  if (resolved.endsWith('.go')) return 'resolves to a Go source file'
  if (resolved !== uiRoot && !resolved.startsWith(uiRoot + sep)) return 'resolves outside ui/'
  return null
}

export function findGoImportViolations(uiRoot: string): Violation[] {
  const violations: Violation[] = []

  function walk(dir: string): void {
    for (const entry of readdirSync(dir)) {
      if (EXCLUDED_DIRS.has(entry)) continue
      const full = join(dir, entry)
      if (statSync(full).isDirectory()) {
        walk(full)
        continue
      }
      const dot = entry.lastIndexOf('.')
      const ext = dot === -1 ? '' : entry.slice(dot)
      if (!SOURCE_EXTENSIONS.has(ext)) continue
      const source = readFileSync(full, 'utf8')
      for (const specifier of extractSpecifiers(source)) {
        const reason = checkSpecifier(specifier, dir, uiRoot)
        if (reason) violations.push({ file: full, specifier, reason })
      }
    }
  }

  walk(uiRoot)
  return violations
}
