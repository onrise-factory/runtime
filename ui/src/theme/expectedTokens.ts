import type { StateName } from './tokenCatalog'

// From the mockup README/overrides.css (README wins on conflicts; it put
// succeeded in the neutral-grey family instead of the mockup's green).
export const COBALT_PRIMARY = {
  light: 'oklch(52% 0.19 258)',
  dark: 'oklch(54% 0.155 258)',
} as const

export const EXPECTED_STATE_COLORS: Record<
  StateName,
  { light: { bg: string; fg: string }; dark: { bg: string; fg: string } }
> = {
  queued: {
    light: { bg: 'oklch(94% 0.006 258)', fg: 'oklch(42% 0.015 258)' },
    dark: { bg: 'oklch(28% 0.012 258)', fg: 'oklch(80% 0.012 258)' },
  },
  running: {
    light: { bg: 'oklch(92% 0.05 258)', fg: 'oklch(42% 0.16 258)' },
    dark: { bg: 'oklch(30% 0.07 258)', fg: 'oklch(82% 0.1 258)' },
  },
  succeeded: {
    light: { bg: 'oklch(93% 0.004 258)', fg: 'oklch(44% 0.01 258)' },
    dark: { bg: 'oklch(27% 0.01 258)', fg: 'oklch(78% 0.012 258)' },
  },
  cancelled: {
    light: { bg: 'oklch(92% 0.004 258)', fg: 'oklch(46% 0.01 258)' },
    dark: { bg: 'oklch(26% 0.008 258)', fg: 'oklch(76% 0.01 258)' },
  },
  'waiting-approval': {
    light: { bg: 'oklch(94% 0.09 85)', fg: 'oklch(43% 0.12 70)' },
    dark: { bg: 'oklch(30% 0.08 85)', fg: 'oklch(84% 0.1 85)' },
  },
  blocked: {
    light: { bg: 'oklch(93% 0.09 25)', fg: 'oklch(43% 0.17 25)' },
    dark: { bg: 'oklch(30% 0.09 25)', fg: 'oklch(85% 0.12 25)' },
  },
  'needs-reconcile': {
    light: { bg: 'oklch(92% 0.08 310)', fg: 'oklch(43% 0.15 310)' },
    dark: { bg: 'oklch(30% 0.08 310)', fg: 'oklch(85% 0.1 310)' },
  },
  failed: {
    light: { bg: 'oklch(92% 0.1 20)', fg: 'oklch(42% 0.18 20)' },
    dark: { bg: 'oklch(30% 0.1 20)', fg: 'oklch(85% 0.14 20)' },
  },
}
