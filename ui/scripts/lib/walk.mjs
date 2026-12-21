import { readdirSync, statSync } from 'node:fs'
import { join } from 'node:path'

export function walkFiles(dir) {
  const result = []

  function walk(current) {
    for (const entry of readdirSync(current)) {
      const full = join(current, entry)
      if (statSync(full).isDirectory()) {
        walk(full)
      } else {
        result.push(full)
      }
    }
  }

  walk(dir)
  return result
}
