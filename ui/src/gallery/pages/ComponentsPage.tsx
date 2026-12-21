import { AppShell } from '../../components/app-shell'
import { DataTable } from '../../components/data-table'
import { Sidebar } from '../../components/sidebar'
import { StatusBadge } from '../../components/status-badge'

const statuses = ['queued', 'running', 'waiting_approval', 'blocked', 'needs_reconcile', 'succeeded', 'failed', 'cancelled', 'future_state']
const rows = [{ id: 'issue-104', title: 'A'.repeat(200), status: 'running' }, { id: 'issue-105', title: 'Short title', status: 'queued' }]
const columns = [{ key: 'title' as const, label: 'Issue title' }, { key: 'status' as const, label: 'Status' }]

export function ComponentsPage() {
  return <div className="component-gallery">
    <h2>AppShell</h2><AppShell title="Runs" navigation={[{ label: 'Runs', href: '#runs', icon: 'R' }]}><p>Shell content</p></AppShell>
    <h2>Sidebar</h2><Sidebar items={[{ label: 'Runs', href: '#runs', icon: 'R' }]} />
    <h2>StatusBadge</h2><div className="badge-catalog">{statuses.map((status) => <StatusBadge key={status} status={status} />)}</div>
    <h2>DataTable</h2><DataTable rows={rows} columns={columns} pageSize={1} />
  </div>
}
