import { DENSITIES, DENSITY_STORAGE_KEY, MODES, MODE_STORAGE_KEY, type Density, type Mode } from './constants'

export interface ThemeDocument {
  documentElement: { dataset: Record<string, string | undefined> }
}

export interface ThemeWindow {
  localStorage: Pick<Storage, 'getItem'>
  matchMedia: (query: string) => { matches: boolean }
}

function isMode(value: string | null): value is Mode {
  return value !== null && (MODES as readonly string[]).includes(value)
}

function isDensity(value: string | null): value is Density {
  return value !== null && (DENSITIES as readonly string[]).includes(value)
}

export function applyMode(doc: ThemeDocument, win: ThemeWindow): Mode {
  const stored = win.localStorage.getItem(MODE_STORAGE_KEY)
  const mode: Mode = isMode(stored)
    ? stored
    : win.matchMedia('(prefers-color-scheme: dark)').matches
      ? 'dark'
      : 'light'
  doc.documentElement.dataset.mode = mode
  return mode
}

export function applyDensity(doc: ThemeDocument, win: ThemeWindow): Density {
  const stored = win.localStorage.getItem(DENSITY_STORAGE_KEY)
  const density: Density = isDensity(stored) ? stored : 'comfortable'
  doc.documentElement.dataset.density = density
  return density
}
