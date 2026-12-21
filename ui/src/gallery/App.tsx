import { useState } from 'react'
import { registry } from './registry'

export default function App() {
  const [active, setActive] = useState(registry[0].id)
  const page = registry.find((entry) => entry.id === active) ?? registry[0]
  const Page = page.component
  return <div><h1>ONRISE</h1><nav aria-label="Gallery pages">{registry.map((entry) => <button key={entry.id} type="button" onClick={() => setActive(entry.id)} aria-current={active === entry.id ? 'page' : undefined}>{entry.title}</button>)}</nav><Page /></div>
}
