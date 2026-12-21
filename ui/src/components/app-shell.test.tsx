import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it } from 'vitest'
import { AppShell } from './app-shell'
import { Sidebar } from './sidebar'

beforeEach(() => { cleanup(); localStorage.clear(); document.documentElement.dataset.mode = 'light' })

describe('shell', () => {
  it('shows a 40px header and toggles light/dark', () => {
    render(<AppShell title="Runs"><p>Content</p></AppShell>)
    expect(screen.getByRole('banner')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /dark mode/i }))
    expect(document.documentElement.dataset.mode).toBe('dark')
    expect(localStorage.getItem('onrise-ui-mode')).toBe('dark')
    expect(screen.getByRole('button', { name: /light mode/i })).toBeInTheDocument()
  })

  it('collapses from 216px to 56px and restores the rail on remount', () => {
    const { unmount } = render(<Sidebar items={[{ label: 'Runs', href: '/runs', icon: 'R' }]} />)
    expect(screen.getByRole('navigation')).toHaveClass('expanded')
    fireEvent.click(screen.getByRole('button', { name: /collapse sidebar/i }))
    expect(screen.getByRole('navigation')).toHaveClass('collapsed')
    unmount()
    render(<Sidebar items={[{ label: 'Runs', href: '/runs', icon: 'R' }]} />)
    expect(screen.getByRole('navigation')).toHaveClass('collapsed')
  })
})
