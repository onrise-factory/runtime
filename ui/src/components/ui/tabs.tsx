import * as React from 'react'

import { cn } from '@/lib/utils'

interface TabsState {
  id: string
  selected: string
  select: (value: string) => void
}

const Context = React.createContext<TabsState | null>(null)

function useTabs() {
  const state = React.useContext(Context)
  if (!state) throw new Error('Tabs parts must be inside Tabs')
  return state
}

interface TabsProps extends Omit<React.HTMLAttributes<HTMLDivElement>, 'defaultValue' | 'style'> {
  defaultValue: string
}

function Tabs({ defaultValue, className, children, ...props }: TabsProps) {
  const id = React.useId()
  const [selected, select] = React.useState(defaultValue)
  return <Context.Provider value={{ id, selected, select }}>
    <div {...props} className={cn(className)}>{children}</div>
  </Context.Provider>
}

const TabsList = React.forwardRef<HTMLDivElement, Omit<React.HTMLAttributes<HTMLDivElement>, 'style'>>(
  ({ className, ...props }, ref) => <div {...props} ref={ref} role="tablist" aria-orientation="horizontal" className={cn('inline-flex h-9 items-center justify-center rounded-lg bg-muted p-1 text-muted-foreground', className)} />
)
TabsList.displayName = 'TabsList'

interface TabsTriggerProps extends Omit<React.ButtonHTMLAttributes<HTMLButtonElement>, 'style'> {
  value: string
}

const TabsTrigger = React.forwardRef<HTMLButtonElement, TabsTriggerProps>(
  ({ value, className, children, onClick, onKeyDown, ...props }, ref) => {
    const state = useTabs()
    const active = state.selected === value
    function handleKeyDown(event: React.KeyboardEvent<HTMLButtonElement>) {
      onKeyDown?.(event)
      if (event.defaultPrevented) return
      const keys = ['ArrowRight', 'ArrowLeft', 'Home', 'End']
      if (!keys.includes(event.key)) return
      const list = event.currentTarget.closest('[role="tablist"]')
      const triggers = [...(list?.querySelectorAll<HTMLButtonElement>('[role="tab"]:not(:disabled)') ?? [])]
      const index = triggers.indexOf(event.currentTarget)
      if (index < 0 || triggers.length === 0) return
      const nextIndex = event.key === 'Home' ? 0 : event.key === 'End' ? triggers.length - 1 : event.key === 'ArrowRight' ? (index + 1) % triggers.length : (index - 1 + triggers.length) % triggers.length
      const next = triggers[nextIndex]
      event.preventDefault()
      state.select(next.value)
      next.focus()
    }
    return <button {...props} ref={ref} type="button" role="tab" value={value} id={`${state.id}-tab-${value}`} aria-controls={`${state.id}-panel-${value}`} aria-selected={active} tabIndex={active ? 0 : -1} data-state={active ? 'active' : 'inactive'} onClick={(event) => { onClick?.(event); if (!event.defaultPrevented) state.select(value) }} onKeyDown={handleKeyDown} className={cn('inline-flex items-center justify-center whitespace-nowrap rounded-md px-3 py-1 text-sm font-medium ring-offset-background disabled:pointer-events-none disabled:opacity-50 data-[state=active]:bg-background data-[state=active]:text-foreground data-[state=active]:shadow', className)}>{children}</button>
  }
)
TabsTrigger.displayName = 'TabsTrigger'

interface TabsContentProps extends Omit<React.HTMLAttributes<HTMLDivElement>, 'style'> {
  value: string
}

const TabsContent = React.forwardRef<HTMLDivElement, TabsContentProps>(
  ({ value, className, children, ...props }, ref) => {
    const state = useTabs()
    const active = state.selected === value
    return <div {...props} ref={ref} role="tabpanel" id={`${state.id}-panel-${value}`} aria-labelledby={`${state.id}-tab-${value}`} data-state={active ? 'active' : 'inactive'} tabIndex={active ? 0 : -1} hidden={!active} className={cn('mt-2 ring-offset-background', className)}>{children}</div>
  }
)
TabsContent.displayName = 'TabsContent'

export { Tabs, TabsList, TabsTrigger, TabsContent }
