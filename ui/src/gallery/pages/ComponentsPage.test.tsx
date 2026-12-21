import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { ComponentsPage } from './ComponentsPage'

describe('component gallery', () => {
  it('renders shell, sidebar, all badge states, table and both density choices', () => {
    render(<ComponentsPage />)
    for (const label of ['AppShell', 'Sidebar', 'StatusBadge', 'DataTable', 'queued', 'running', 'waiting_approval', 'blocked', 'needs_reconcile', 'succeeded', 'failed', 'Cancelled', 'future_state']) {
      expect(screen.getAllByText(label).length).toBeGreaterThan(0)
    }
    expect(screen.getAllByText('A'.repeat(200)).find((element) => element.classList.contains('cell-label'))).toBeInTheDocument()
    expect(screen.getAllByRole('button', { name: 'Compact' }).length).toBeGreaterThan(0)
  })
})
