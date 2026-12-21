import { Dialog, DialogClose, DialogContent, DialogDescription, DialogFooter, DialogForm, DialogHeader, DialogTitle, DialogTrigger } from './ui/dialog'
import { useId, type ReactNode } from 'react'

export interface RejectDialogProps { title?: string; description?: ReactNode }

export function RejectDialog({ title = 'Reject this gate', description = <>The run moves to <span className="dialog-blocked">blocked</span> with your comment as the reason. This cannot be undone from the UI.</> }: RejectDialogProps) {
  const reasonId = useId()
  return <Dialog>
    <DialogTrigger><svg className="icon icon-sm" aria-hidden="true"><use href="/icons/icons.svg#x" /></svg>Reject</DialogTrigger>
    <DialogContent className="reject-dialog">
      <DialogHeader><DialogTitle>{title}</DialogTitle><DialogDescription>{description}</DialogDescription></DialogHeader>
      <DialogForm><section className="dialog-field"><label htmlFor={reasonId}>Reason</label><textarea id={reasonId} rows={4} placeholder="Why does this design need changes?" required autoFocus /></section>
      <DialogFooter><DialogClose>Cancel</DialogClose><button type="submit" className="reject-confirm"><svg className="icon icon-sm" aria-hidden="true"><use href="/icons/icons.svg#x" /></svg>Reject run</button></DialogFooter></DialogForm>
    </DialogContent>
  </Dialog>
}
