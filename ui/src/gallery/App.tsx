import { registry } from './registry'

export default function App() {
  const [page] = registry
  const Page = page.component

  return (
    <div>
      <h1>ONRISE</h1>
      <Page />
    </div>
  )
}
