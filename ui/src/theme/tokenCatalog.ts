export const STATE_NAMES = [
  'queued',
  'running',
  'succeeded',
  'cancelled',
  'waiting-approval',
  'blocked',
  'needs-reconcile',
  'failed',
] as const

export type StateName = (typeof STATE_NAMES)[number]

export const BASE_TOKEN_NAMES = [
  '--onrise-color-primary',
  '--onrise-color-ring',
  '--onrise-radius',
  '--onrise-space-1',
  '--onrise-space-2',
  '--onrise-space-3',
  '--onrise-space-4',
  '--onrise-border-width',
  '--onrise-font-body',
  '--onrise-font-meta',
  '--onrise-sidebar-width',
  '--onrise-sidebar-rail',
  '--onrise-header-height',
  '--onrise-row-height',
  '--onrise-bg',
] as const

export const STATE_TOKEN_NAMES: readonly string[] = STATE_NAMES.flatMap((state) => [
  `--onrise-state-${state}-bg`,
  `--onrise-state-${state}-fg`,
])

export const ALL_TOKEN_NAMES: readonly string[] = [...BASE_TOKEN_NAMES, ...STATE_TOKEN_NAMES]
