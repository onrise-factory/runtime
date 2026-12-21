import type { ComponentType } from 'react'
import { ComponentsPage } from './pages/ComponentsPage'
import { TokensPage } from './pages/TokensPage'
import { RunDetailPage } from './pages/RunDetailPage'
import { ApprovalPage } from './pages/ApprovalPage'

export interface GalleryPage {
  id: string
  title: string
  component: ComponentType
  exports: readonly string[]
  variants?: readonly string[]
}

export function missingGalleryEntries(exported: readonly string[], covered: readonly string[]): string[] {
  return exported.filter((name) => !covered.includes(name))
}

export const registry: readonly GalleryPage[] = [
  { id: 'tokens', title: 'Tokens & theme', component: TokensPage, exports: [] },
  { id: 'components', title: 'Components', component: ComponentsPage, exports: ['AppShell', 'Sidebar', 'StatusBadge', 'DataTable'] },
  { id: 'run-detail', title: 'Run detail', component: RunDetailPage, exports: ['TranscriptTail', 'RunTabs'], variants: ['TranscriptTail: normal', 'TranscriptTail: 500 × 2,000 stress', 'RunTabs: transcript, checks, evidence, files'] },
  { id: 'approval', title: 'Approval', component: ApprovalPage, exports: ['GateCard', 'RejectDialog'], variants: ['GateCard: pending', 'GateCard: no approvals', 'GateCard: reordered', 'RejectDialog: standalone'] },
]
