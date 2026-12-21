import { GateCard } from '../../components/gate-card'
import { RejectDialog } from '../../components/reject-dialog'

const summary = 'Reviewing the design for the approval-gate screen before implementation starts: gate card layout, the approve/reject actions, and the CSRF- and Origin-protected endpoints they call (P2-02). The design artifact is attached to the pull request below.'
const note = <>Approving here counts as the user behind the runtime&apos;s GitHub token (read from <span className="mono">GET /user</span> at startup). Commenting <span className="mono">/approve</span> or <span className="mono">/reject [reason]</span> on PR #331 works the same way and is counted once, whichever arrives first.</>

export function ApprovalPage() {
  return <div className="component-gallery approval-gallery">
    <h2>GateCard — pending</h2>
    <GateCard title="design" summary={summary} approved={1} required={2} artifactHref="https://github.com/onrise-factory/runtime/pull/331/files" artifactLabel="View design artifact on PR #331" approvers={[{ name: 'alice-dev', state: 'approved', age: '14m ago', initials: 'AL' }, { name: 'Waiting for a second approver', state: '—' }]} note={note} />
    <h2>GateCard — no approvals</h2><GateCard title="specification" summary="Review the specification." approved={0} required={2} approvers={[{ name: 'Waiting for an approver', state: '—' }]} />
    <h2>GateCard — reordered</h2><GateCard title="reordered" summary="Review with an approved second row." approved={1} required={2} approvers={[{ name: 'Waiting for an approver', state: '—' }, { name: 'alice-dev', state: 'approved', age: '14m ago', initials: 'AL' }]} />
    <h2>RejectDialog — standalone</h2><RejectDialog />
  </div>
}
