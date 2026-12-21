const icons: Record<string, string> = {
  queued: '○', running: '◉', waiting_approval: '◷', blocked: '!',
  needs_reconcile: '↻', succeeded: '✓', failed: '×', cancelled: '–',
}

export interface StatusBadgeProps { status: string }

export function StatusBadge({ status }: StatusBadgeProps) {
  const token = Object.hasOwn(icons, status) ? status.replaceAll('_', '-') : 'queued'
  return <span className="status-badge" data-token={token}><span aria-hidden="true">{icons[status] ?? '○'}</span>{status}</span>
}
