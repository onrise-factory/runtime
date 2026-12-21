import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { StatusBadge } from './status-badge'

const states = ['queued', 'running', 'waiting_approval', 'blocked', 'needs_reconcile', 'succeeded', 'failed', 'cancelled']

describe('StatusBadge', () => {
  it.each(states)('shows icon, raw state and token color pair for %s', (status) => {
    render(<StatusBadge status={status} />)
    const badge = screen.getByText(status)
    expect(badge.querySelector('[aria-hidden="true"]')).toBeInTheDocument()
    const token = status.replaceAll('_', '-')
    expect(badge).toHaveAttribute('data-token', token)
  })

  it('retains unknown text with neutral colors', () => {
    render(<StatusBadge status="future_state" />)
    expect(screen.getByText('future_state')).toHaveAttribute('data-token', 'queued')
  })
})
