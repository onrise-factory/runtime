import { fireEvent, render, screen, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { GateCard } from './gate-card'
import { RejectDialog } from './reject-dialog'
import { Dialog, DialogContent, DialogDescription, DialogTitle, DialogTrigger } from './ui/dialog'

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

  it('keeps every dialog reason and accessible association unique', () => {
    const view = render(<><RejectDialog title="First rejection" /><RejectDialog title="Second rejection" /></>)
    const dialogs = [...view.container.querySelectorAll('dialog')]
    expect(dialogs).toHaveLength(2)
    const ids = dialogs.flatMap((dialog) => [dialog.id, dialog.getAttribute('aria-labelledby'), dialog.getAttribute('aria-describedby'), dialog.querySelector('textarea')?.id])
    expect(new Set(ids).size).toBe(ids.length)
    const triggers = within(view.container).getAllByRole('button', { name: /^Reject$/ })
    for (const [index, dialog] of dialogs.entries()) {
      const reason = dialog.querySelector('textarea')!
      expect(dialog.querySelector('label')?.htmlFor).toBe(reason.id)
      expect(document.getElementById(dialog.getAttribute('aria-labelledby')!)).toBeInTheDocument()
      expect(document.getElementById(dialog.getAttribute('aria-describedby')!)).toBeInTheDocument()
      expect(triggers[index].getAttribute('aria-controls')).toBe(dialog.id)
    }
    fireEvent.click(triggers[1])
    expect(dialogs[0]).not.toHaveAttribute('open')
    expect(dialogs[1]).toHaveAttribute('open')
    expect(within(view.container).getByRole('textbox', { name: 'Reason' })).toBeInTheDocument()
    fireEvent.keyDown(dialogs[1], { key: 'Escape' })
    expect(triggers[1]).toHaveFocus()
  })

  it('moves focus into a dialog without a textarea', () => {
    render(<Dialog><DialogTrigger>Open</DialogTrigger><DialogContent><DialogTitle>Details</DialogTitle><DialogDescription>Review details</DialogDescription></DialogContent></Dialog>)
    fireEvent.click(screen.getByRole('button', { name: 'Open' }))
    expect(screen.getByRole('button', { name: 'Close dialog' })).toHaveFocus()
  })
})
