import { useEffect, useState } from 'react'
import type { Density } from '../theme/constants'

export interface DataColumn<T> { key: keyof T; label: string }
export interface DataTableProps<T extends { id: string }> {
  columns: readonly DataColumn<T>[]
  rows: readonly T[]
  pageSize?: number
}

export function DataTable<T extends { id: string }>({ columns, rows, pageSize = 10 }: DataTableProps<T>) {
  const [page, setPage] = useState(0)
  const [density, setDensity] = useState<Density>(() => localStorage.getItem('onrise-ui-density') === 'compact' ? 'compact' : 'comfortable')
  useEffect(() => { document.documentElement.dataset.density = density }, [density])
  const pageCount = Math.max(1, Math.ceil(rows.length / pageSize))
  const current = Math.min(page, pageCount - 1)
  function toggleDensity() {
    const next = density === 'compact' ? 'comfortable' : 'compact'
    localStorage.setItem('onrise-ui-density', next)
    document.documentElement.dataset.density = next
    setDensity(next)
  }
  return <div className="onrise-data-table">
    <button type="button" onClick={toggleDensity}>{density === 'compact' ? 'Comfortable rows' : 'Compact rows'}</button>
    <table><thead><tr>{columns.map((column) => <th key={String(column.key)} scope="col">{column.label}</th>)}</tr></thead>
      <tbody>{rows.slice(current * pageSize, (current + 1) * pageSize).map((row) => <tr key={row.id}>{columns.map((column) => {
        const value = String(row[column.key] ?? '')
        return <td key={String(column.key)}><span className="cell-text" tabIndex={0} title={value}><span className="cell-label">{value}</span><span className="cell-reveal" role="tooltip">{value}</span></span></td>
      })}</tr>)}</tbody></table>
    <div className="onrise-pagination"><button type="button" disabled={current === 0} onClick={() => setPage(current - 1)}>Previous page</button><span>Page {current + 1} of {pageCount}</span><button type="button" disabled={current >= pageCount - 1} onClick={() => setPage(current + 1)}>Next page</button></div>
  </div>
}
