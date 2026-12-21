import { createContext, useContext, useId, useLayoutEffect, useState, type ButtonHTMLAttributes, type HTMLAttributes, type ReactNode } from 'react'

interface DialogState {
  id: string
  open: boolean
  show: () => void
  close: () => void
}

const Context = createContext<DialogState | null>(null)

function useDialog() {
  const context = useContext(Context)
  if (!context) throw new Error('Dialog parts must be inside Dialog')
  return context
}

export function Dialog({ children }: { children: ReactNode }) {
  const id = useId()
  const [open, setOpen] = useState(false)
  useLayoutEffect(() => {
    if (open) document.getElementById(id)?.querySelector<HTMLElement>('textarea, input, button')?.focus()
  }, [id, open])
  function show() {
    const dialog = document.getElementById(id) as HTMLDialogElement | null
    dialog?.showModal?.()
    setOpen(true)
  }
  function close() {
    const dialog = document.getElementById(id) as HTMLDialogElement | null
    dialog?.close?.()
    setOpen(false)
    document.getElementById(`${id}-trigger`)?.focus()
  }
  return <Context.Provider value={{ id, open, show, close }}>{children}</Context.Provider>
}

export function DialogTrigger({ children, ...props }: ButtonHTMLAttributes<HTMLButtonElement>) {
  const state = useDialog()
  return <button {...props} id={`${state.id}-trigger`} type="button" aria-haspopup="dialog" aria-controls={state.id} aria-expanded={state.open} onClick={state.show}>{children}</button>
}

export function DialogContent({ children, className }: { children: ReactNode; className?: string }) {
  const state = useDialog()
  return <dialog id={state.id} className={className} aria-labelledby={`${state.id}-title`} aria-describedby={`${state.id}-description`} aria-modal="true" open={state.open || undefined} onCancel={(event) => { event.preventDefault(); state.close() }} onKeyDown={(event) => {
    if (event.key === 'Escape') { event.preventDefault(); state.close() }
    if (event.key !== 'Tab') return
    const controls = [...event.currentTarget.querySelectorAll<HTMLElement>('button:not(:disabled), textarea:not(:disabled), input:not(:disabled), [tabindex]:not([tabindex="-1"])')]
    const first = controls[0]
    const last = controls.at(-1)
    if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last?.focus() }
    if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first?.focus() }
  }}>
    <div className="dialog-panel">
      {children}
      <button type="button" className="dialog-close" aria-label="Close dialog" onClick={state.close}><svg className="icon" aria-hidden="true"><use href="/icons/icons.svg#x" /></svg></button>
    </div>
  </dialog>
}

export function DialogClose({ children, ...props }: ButtonHTMLAttributes<HTMLButtonElement>) {
  const state = useDialog()
  return <button {...props} type="button" onClick={state.close}>{children}</button>
}

export function DialogHeader(props: HTMLAttributes<HTMLElement>) { return <header {...props} className={`dialog-header ${props.className ?? ''}`} /> }
export function DialogFooter(props: HTMLAttributes<HTMLElement>) { return <footer {...props} className={`dialog-actions ${props.className ?? ''}`} /> }
export function DialogForm({ children }: { children: ReactNode }) {
  const state = useDialog()
  return <form onSubmit={(event) => { event.preventDefault(); state.close() }}>{children}</form>
}
export function DialogTitle(props: HTMLAttributes<HTMLHeadingElement>) {
  const state = useDialog()
  return <h2 {...props} id={`${state.id}-title`} />
}
export function DialogDescription(props: HTMLAttributes<HTMLParagraphElement>) {
  const state = useDialog()
  return <p {...props} id={`${state.id}-description`} />
}
