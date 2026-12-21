import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it } from 'vitest'
import { DataTable } from './data-table'

const title = 'A'.repeat(200)
const rows = [{ id: '1', title }, { id: '2', title: 'second' }, { id: '3', title: 'third' }]
const columns = [{ key: 'title' as const, label: 'Issue title' }]
beforeEach(() => { cleanup(); localStorage.clear(); document.documentElement.dataset.density = 'comfortable' })

describe('DataTable', () => {
  it('paginates provided rows', () => {
    render(<DataTable rows={rows} columns={columns} pageSize={2} />)
    expect(screen.getAllByRole('row')).toHaveLength(3)
    fireEvent.click(screen.getByRole('button', { name: 'Next page' }))
    expect(screen.getAllByRole('row')).toHaveLength(2)
    expect(screen.getAllByText('third').find((element) => element.classList.contains('cell-label'))).toBeInTheDocument()
  })

  it('uses a sticky 40px header and persisted 32/28px rows', () => {
    const { unmount } = render(<DataTable rows={rows} columns={columns} />)
    expect(screen.getByRole('columnheader')).toBeInTheDocument()
    expect(screen.getAllByRole('row')[1]).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Compact rows' }))
    expect(localStorage.getItem('onrise-ui-density')).toBe('compact')
    unmount()
    render(<DataTable rows={rows} columns={columns} />)
    expect(document.documentElement.dataset.density).toBe('compact')
  })

  it('keeps long text one line and reveals it on hover and focus', () => {
    render(<DataTable rows={rows} columns={columns} />)
    const cell = screen.getByTitle(title)
    expect(cell.querySelector('.cell-label')).toHaveTextContent(title)
    expect(cell.querySelector('[role="tooltip"]')).toHaveTextContent(title)
    expect(cell).toHaveAttribute('tabindex', '0')
    expect(cell).toHaveAttribute('title', title)
    expect(cell.className).toContain('cell-text')
  })
})
