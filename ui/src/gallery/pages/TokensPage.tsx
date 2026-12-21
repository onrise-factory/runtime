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
  )
}
