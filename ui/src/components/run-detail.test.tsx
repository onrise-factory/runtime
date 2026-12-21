import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { TranscriptTail } from './transcript-tail'
import { RunTabs } from './run-tabs'

describe('run detail controls', () => {
  it('renders the full stress transcript as separate lines', () => {
    const lines = Array.from({ length: 500 }, () => 'x'.repeat(2000))
    render(<TranscriptTail lines={lines} />)
    expect(screen.getAllByTestId('transcript-line')).toHaveLength(500)
    expect(screen.getByTestId('transcript-line-499').textContent).toHaveLength(2000)
  })

  it('selects tabs with arrows, Home and End', async () => {
    render(<RunTabs tabs={[{ id: 'transcript', label: 'Transcript', content: 'Log' }, { id: 'checks', label: 'Checks', content: 'Checks panel' }, { id: 'evidence', label: 'Evidence', content: 'Evidence panel' }]} />)
    const first = screen.getByRole('tab', { name: 'Transcript' })
    first.focus()
    fireEvent.keyDown(first, { key: 'ArrowRight' })
    await waitFor(() => expect(screen.getByRole('tab', { name: 'Checks' })).toHaveAttribute('aria-selected', 'true'))
    fireEvent.keyDown(screen.getByRole('tab', { name: 'Checks' }), { key: 'End' })
    await waitFor(() => expect(screen.getByRole('tabpanel')).toHaveTextContent('Evidence panel'))
    fireEvent.keyDown(screen.getByRole('tab', { name: 'Evidence' }), { key: 'Home' })
    await waitFor(() => expect(first).toHaveAttribute('aria-selected', 'true'))
  })
})
