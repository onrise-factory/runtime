import type { ComponentType } from 'react'
import { ComponentsPage } from './pages/ComponentsPage'
import { TokensPage } from './pages/TokensPage'

export interface GalleryPage {
  id: string
  title: string
  component: ComponentType
  exports: readonly string[]
}

export function missingGalleryEntries(exported: readonly string[], covered: readonly string[]): string[] {
  return exported.filter((name) => !covered.includes(name))
}

export const registry: readonly GalleryPage[] = [
  { id: 'tokens', title: 'Tokens & theme', component: TokensPage, exports: [] },
  { id: 'components', title: 'Components', component: ComponentsPage, exports: ['AppShell', 'Sidebar', 'StatusBadge', 'DataTable'] },
]
