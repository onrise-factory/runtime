import type { ReactNode } from 'react'
import { RejectDialog } from './reject-dialog'
import { Card } from './ui/card'

export interface GateApprover { name: string; state: string; age?: string; initials?: string }
export interface GateCardProps {
  title: string
  summary: string
  approved: number
  required: number
  artifactHref?: string
  artifactLabel?: string
  approvers?: readonly GateApprover[]
  note?: ReactNode
  onApprove?: () => void
}

export function GateCard({ title, summary, approved, required, artifactHref, artifactLabel, approvers = [], note, onApprove }: GateCardProps) {
  return <Card className="gate-card" role="region" aria-label={`${title} approval gate`}>
    <div className="gate-card-head"><strong className="gate-kind"><svg className="icon" aria-hidden="true"><use href="/icons/icons.svg#shield-check" /></svg>Approval gate — {title}</strong><span className="gate-progress">{approved} of {required} required approvers</span></div>
    <p className="gate-summary">{summary}</p>
    {artifactHref && <a className="gate-artifact" href={artifactHref}><svg className="icon icon-xs" aria-hidden="true"><use href="/icons/icons.svg#external-link" /></svg> {artifactLabel}</a>}
    <div className="approver-list">{approvers.map((approver) => <div className="approver-row" data-state={approver.state} key={approver.name}>
      <span className="who"><span className="avatar-dot">{approver.initials ?? '—'}</span>{approver.name}</span>
      <span className="approver-state">{approver.state === 'approved' && <svg className="icon" aria-hidden="true"><use href="/icons/icons.svg#circle-check" /></svg>}{approver.state}</span><span className="approver-age">{approver.age ?? '—'}</span>
    </div>)}</div>
    <div className="gate-actions"><button type="button" onClick={onApprove}><svg className="icon icon-sm" aria-hidden="true"><use href="/icons/icons.svg#check" /></svg>Approve</button><RejectDialog /></div>
    {note && <p className="gate-note">{note}</p>}
  </Card>
}
