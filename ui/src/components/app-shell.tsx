import { useState, type ReactNode } from 'react'
import type { Mode } from '../theme/constants'
import { Sidebar, type SidebarItem } from './sidebar'

export interface AppShellProps { title: string; children: ReactNode; navigation?: readonly SidebarItem[] }

export function AppShell({ title, children, navigation = [] }: AppShellProps) {
  const [mode, setMode] = useState<Mode>(() => document.documentElement.dataset.mode === 'dark' ? 'dark' : 'light')
  function toggleMode() {
    const next = mode === 'dark' ? 'light' : 'dark'
    document.documentElement.dataset.mode = next
    localStorage.setItem('onrise-ui-mode', next)
    setMode(next)
  }
  return <div className="onrise-shell">
    <header><strong>ONRISE</strong><span>{title}</span><button type="button" onClick={toggleMode} aria-label={`Switch to ${mode === 'dark' ? 'light' : 'dark'} mode`}>{mode === 'dark' ? '☀' : '☾'}</button></header>
    <div className="onrise-shell-body"><Sidebar items={navigation} /><main>{children}</main></div>
  </div>
}
