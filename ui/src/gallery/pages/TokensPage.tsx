import { useState } from 'react'
import { ALL_TOKEN_NAMES } from '../../theme/tokenCatalog'

interface TokenRow {
  name: string
  value: string
}

function readTokens(): TokenRow[] {
  const styles = getComputedStyle(document.documentElement)
  return ALL_TOKEN_NAMES.map((name) => ({ name, value: styles.getPropertyValue(name).trim() }))
}

export function TokensPage() {
  const [tokens] = useState<TokenRow[]>(readTokens)

  return (
    <div className="component-gallery">
    <h2>Shared settings controls</h2>
    <div className="settings-story"><section className="settings-section">
      <div className="settings-section-head">Cost limit</div>
      <div className="settings-section-body">
        <div className="settings-row"><span className="label"><svg className="icon icon-sm" aria-hidden="true"><use href="/icons/icons.svg#dollar-sign" /></svg>Max cost per run</span><span className="value"><input className="settings-input mono" aria-label="Max cost per run" defaultValue="5.00" /></span></div>
        <div className="settings-row"><span className="label">Price table last checked</span><span className="value mono">2026-12-01</span></div>
      </div>
    </section></div>
    <table>
      <caption>Design tokens</caption>
      <thead>
        <tr>
          <th scope="col">Token</th>
          <th scope="col">Value</th>
        </tr>
      </thead>
      <tbody>
        {tokens.map((token) => (
          <tr key={token.name}>
            <td>{token.name}</td>
            <td>{token.value}</td>
          </tr>
        ))}
      </tbody>
    </table>
    </div>
  )
}
