import type { ComponentType } from 'react'
import { TokensPage } from './pages/TokensPage'

export interface GalleryPage {
  id: string
  title: string
  component: ComponentType
}

export const registry: readonly GalleryPage[] = [{ id: 'tokens', title: 'Tokens & theme', component: TokensPage }]
