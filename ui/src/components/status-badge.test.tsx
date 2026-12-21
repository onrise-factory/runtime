import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { readFileSync } from 'node:fs'
import { StatusBadge } from './status-badge'

const states = ['queued', 'running', 'waiting_approval', 'blocked', 'needs_reconcile', 'succeeded', 'failed', 'cancelled']
const sprite = readFileSync('public/icons/icons.svg', 'utf8')
const symbolIds = new Set([...sprite.matchAll(/<symbol id="([^"]+)"/g)].map((match) => match[1]))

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

  it('maps every state to an existing sprite symbol and cancelled to ban', () => {
    for (const status of states) {
      const view = render(<StatusBadge status={status} />)
      const href = view.container.querySelector('use')?.getAttribute('href')
      expect(href).toBeTruthy()
      expect(symbolIds.has(href!.split('#')[1])).toBe(true)
      if (status === 'cancelled') expect(href).toBe('/icons/icons.svg#ban')
      view.unmount()
    }
  })
})
