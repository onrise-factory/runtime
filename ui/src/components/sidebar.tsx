import { useState } from 'react'

export const SIDEBAR_STORAGE_KEY = 'onrise-ui-sidebar-collapsed'
export interface SidebarItem { label: string; href: string; icon: string }
export interface SidebarProps { items: readonly SidebarItem[] }

export function Sidebar({ items }: SidebarProps) {
  const [collapsed, setCollapsed] = useState(() => localStorage.getItem(SIDEBAR_STORAGE_KEY) === 'true')
  function toggle() {
    setCollapsed((value) => {
      localStorage.setItem(SIDEBAR_STORAGE_KEY, String(!value))
      return !value
    })
  }
  return <nav aria-label="Main navigation" className={`onrise-sidebar ${collapsed ? 'collapsed' : 'expanded'}`}>
    <button type="button" onClick={toggle} aria-label={collapsed ? 'Expand sidebar' : 'Collapse sidebar'} aria-expanded={!collapsed}>{collapsed ? '→' : '←'}</button>
    {items.map((item) => <a key={item.href} href={item.href} title={collapsed ? item.label : undefined} aria-label={collapsed ? item.label : undefined}><span aria-hidden="true">{item.icon}</span>{!collapsed && <span>{item.label}</span>}</a>)}
  </nav>
}
