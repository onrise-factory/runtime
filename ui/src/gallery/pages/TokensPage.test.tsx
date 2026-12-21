import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { TokensPage } from './TokensPage'
import { STATE_TOKEN_NAMES } from '../../theme/tokenCatalog'

describe('TokensPage', () => {
  it('lists every run-state token name', () => {
    render(<TokensPage />)
    for (const name of STATE_TOKEN_NAMES) {
      expect(screen.getByText(name)).toBeInTheDocument()
    }
  })
})
