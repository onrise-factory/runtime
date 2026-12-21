import { AppShell } from '../../components/app-shell'
import { DataTable, type DataColumn } from '../../components/data-table'
import { Sidebar } from '../../components/sidebar'
import { StatusBadge } from '../../components/status-badge'
import { indexRows } from '../fixtures/indexRows'

const statuses = ['queued', 'running', 'waiting_approval', 'blocked', 'needs_reconcile', 'succeeded', 'failed', 'cancelled', 'future_state']
const rows = [{ id: 'issue-104', title: 'A'.repeat(200), status: 'running' }, { id: 'issue-105', title: 'Short title', status: 'queued' }]
const columns = [{ key: 'title' as const, label: 'Issue title' }, { key: 'status' as const, label: 'Status' }]
type IndexRow = (typeof indexRows)[number]
const indexColumns: DataColumn<IndexRow>[] = [
  { key: 'id', label: 'Run', cellClass: 'cell-id', render: (row) => <a className="link" href="#run">{row.id}</a> },
  { key: 'issueTitle', label: 'Issue', cellClass: 'cell-issue', render: (row) => <><span className="issue-num">{row.issueNumber}</span><a className="link" href={row.issueHref}>{row.issueTitle}</a></> },
  { key: 'factory', label: 'Factory', cellClass: 'cell-muted', render: (row) => row.factory },
  { key: 'stage', label: 'Stage', cellClass: 'cell-muted mono', render: (row) => row.stage },
  { key: 'status', label: 'State', render: (row) => <StatusBadge status={row.status} label={row.statusLabel} /> },
  { key: 'agent', label: 'Agent', render: (row) => <span className="agent-chip"><svg className="icon" aria-hidden="true"><use href={`/icons/icons.svg#${row.agentIcon}`} /></svg>{row.agent}</span> },
  { key: 'cost', label: 'Cost', cellClass: 'cell-id', render: (row) => row.cost },
  { key: 'duration', label: 'Duration', cellClass: 'cell-muted mono', render: (row) => row.duration },
  { key: 'updated', label: 'Updated', cellClass: 'cell-muted', render: (row) => row.updated },
]
const navigation = [
  { label: 'Runs', href: '#runs', icon: 'layers', active: true },
  { label: 'Approvals', href: '#approvals', icon: 'list-checks', badge: '3' },
  { label: 'Factories', href: '#factories', icon: 'git-branch' },
  { label: 'Evidence', href: '#evidence', icon: 'shield-check' },
  { label: 'Settings', href: '#settings', icon: 'settings' },
]

export function ComponentsPage() {
  return <div className="component-gallery">
    <h2>AppShell</h2><AppShell title="Runs" navigation={[{ label: 'Runs', href: '#runs', icon: 'layers' }]}><p>Shell content</p></AppShell>
    <h2>Sidebar</h2><div className="sidebar-story"><Sidebar items={navigation} /></div>
    <h2>StatusBadge</h2><div className="badge-catalog">{statuses.map((status) => <StatusBadge key={status} status={status} label={status === 'running' ? 'Running' : status === 'cancelled' ? 'Cancelled' : undefined} />)}</div>
    <h2>DataTable</h2><h3>Approved runs</h3><div className="index-table-story"><DataTable rows={indexRows} columns={indexColumns} pageSize={25} /></div>
    <h2>DataTable — long title</h2><div className="stress-table-story"><DataTable rows={rows} columns={columns} pageSize={1} /></div>
  </div>
}
