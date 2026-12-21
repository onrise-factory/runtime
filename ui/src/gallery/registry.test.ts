import { describe, expect, it } from 'vitest'
import { registry } from './registry'

describe('registry', () => {
  it('exports exactly one entry named "tokens"', () => {
    expect(registry).toHaveLength(1)
    expect(registry[0].id).toBe('tokens')
  })
})
