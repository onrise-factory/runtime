const icons: Record<string, string> = {
  queued: 'circle-dot', running: 'loader', waiting_approval: 'clock', blocked: 'triangle-alert',
  needs_reconcile: 'circle-alert', succeeded: 'circle-check', failed: 'circle-x', cancelled: 'minus',
}

export interface StatusBadgeProps { status: string; label?: string }

export function StatusBadge({ status, label }: StatusBadgeProps) {
  const token = Object.hasOwn(icons, status) ? status.replaceAll('_', '-') : 'queued'
  return <span className="status-badge" data-token={token}><svg className="icon" aria-hidden="true"><use href={`/icons/icons.svg#${icons[status] ?? 'circle-dot'}`} /></svg>{label ?? status}</span>
}
