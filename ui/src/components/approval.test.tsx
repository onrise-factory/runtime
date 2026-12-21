import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { GateCard } from './gate-card'
import { RejectDialog } from './reject-dialog'

describe('approval controls', () => {
  it('shows gate progress and available actions', () => {
    render(<GateCard title="Design" summary="Review the design" approved={1} required={2} />)
    expect(screen.getByText('1 of 2 required approvers')).toBeVisible()
    expect(screen.getByRole('button', { name: 'Reject' })).toBeVisible()
  })

  it('restores opener focus after Cancel, Close and Escape', () => {
    const view = render(<RejectDialog />)
    const opener = view.container.querySelector('button')!
    for (const action of ['Cancel', 'Close dialog', 'Escape']) {
      opener.focus()
      fireEvent.click(opener)
      expect(view.getByRole('dialog')).toBeVisible()
      if (action === 'Escape') fireEvent.keyDown(view.getByRole('dialog'), { key: 'Escape' })
      else fireEvent.click(view.getByRole('button', { name: action }))
      expect(opener).toHaveFocus()
    }
  })
})
