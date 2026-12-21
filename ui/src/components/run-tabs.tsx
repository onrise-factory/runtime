import type { ReactNode } from 'react'
import { Tabs, TabsContent, TabsList, TabsTrigger } from './ui/tabs'

export interface RunTab { id: string; label: string; content: ReactNode; icon?: string }
export interface RunTabsProps { tabs: readonly RunTab[]; defaultTab?: string }

export function RunTabs({ tabs, defaultTab }: RunTabsProps) {
  if (!tabs.length) return null
  return <Tabs defaultValue={defaultTab ?? tabs[0].id} className="run-tabs">
    <TabsList aria-label="Run details">{tabs.map((tab) => <TabsTrigger key={tab.id} value={tab.id}>{tab.icon && <svg className="tab-icon" aria-hidden="true"><use href={`/icons/icons.svg#${tab.icon}`} /></svg>}{tab.label}</TabsTrigger>)}</TabsList>
    {tabs.map((tab) => <TabsContent key={tab.id} value={tab.id}>{tab.content}</TabsContent>)}
  </Tabs>
}
