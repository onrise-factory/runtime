import { useState } from 'react'

export const SIDEBAR_STORAGE_KEY = 'onrise-ui-sidebar-collapsed'
export interface SidebarItem { label: string; href: string; icon: string; badge?: string; active?: boolean }
export interface SidebarProps { items: readonly SidebarItem[] }

function Icon({ name }: { name: string }) {
  return <svg className="icon" aria-hidden="true"><use href={`/icons/icons.svg#${name}`} /></svg>
}

export function Sidebar({ items }: SidebarProps) {
  const [collapsed, setCollapsed] = useState(() => localStorage.getItem(SIDEBAR_STORAGE_KEY) === 'true')
  function toggle() {
    setCollapsed((value) => {
      localStorage.setItem(SIDEBAR_STORAGE_KEY, String(!value))
      return !value
    })
  }
  function toggleTheme() {
    const next = document.documentElement.dataset.mode === 'dark' ? 'light' : 'dark'
    document.documentElement.dataset.mode = next
    localStorage.setItem('onrise-ui-mode', next)
  }
  return <nav aria-label="Main navigation" className={`onrise-sidebar ${collapsed ? 'collapsed' : 'expanded'}`}>
    <div className="sidebar-head">
      <div className="brand"><span className="brand-mark">OR</span><span className="brand-name">ONRISE</span></div>
      <button type="button" onClick={toggle} aria-label={collapsed ? 'Expand sidebar' : 'Collapse sidebar'} aria-expanded={!collapsed}><Icon name="panel-left" /></button>
    </div>
    <div className="app-nav">
      {items.map((item) => <a className={`nav-item${item.active ? ' is-active' : ''}`} key={item.label} href={item.href} title={collapsed ? item.label : undefined} aria-label={collapsed ? item.label : undefined}><Icon name={item.icon} /><span className="nav-label">{item.label}</span>{item.badge && <span className="nav-badge">{item.badge}</span>}</a>)}
    </div>
    <div className="sidebar-foot"><button type="button" onClick={toggleTheme} aria-label="Toggle color theme"><svg className="icon icon-sun" aria-hidden="true"><use href="/icons/icons.svg#sun" /></svg><svg className="icon icon-moon" aria-hidden="true"><use href="/icons/icons.svg#moon" /></svg></button></div>
  </nav>
}
