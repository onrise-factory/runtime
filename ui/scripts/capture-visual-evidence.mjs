import { mkdir } from 'node:fs/promises'
import { fileURLToPath } from 'node:url'
import { chromium } from '@playwright/test'
import { startStaticServer } from '../tests/staticServer.mjs'

const output = fileURLToPath(new URL('../tests/visual/evidence/actual/', import.meta.url))
const regions = [
  { page: 'Components', name: 'index-sidebar', selector: '.sidebar-story .onrise-sidebar' },
  { page: 'Components', name: 'index-table', selector: '.index-table-story .table-viewport' },
  { page: 'Components', name: 'index-badge', selector: '.status-badge[data-token="cancelled"]' },
  { page: 'Components', name: 'index-density', selector: '.stress-table-story .density-toggle' },
  { page: 'Components', name: 'long-title', selector: '.stress-table-story .table-viewport' },
  { page: 'Run detail', name: 'run-tabs', selector: '.run-tabs [role="tablist"]' },
  { page: 'Run detail', name: 'run-transcript', selector: '.run-tabs .transcript-tail' },
  { page: 'Run detail', name: 'run-stress', selector: '.component-gallery > .transcript-tail' },
  { page: 'Approval', name: 'approval-gate', selector: '.gate-card' },
  { page: 'Approval', name: 'approval-dialog', selector: 'dialog[open] .dialog-panel', open: true },
  { page: 'Tokens & theme', name: 'settings-controls', selector: '.settings-story .settings-section' },
]

await mkdir(output, { recursive: true })
const server = await startStaticServer(0)
let browser
try {
  const address = server.address()
  if (!address || typeof address === 'string') throw new Error('static server has no port')
  browser = await chromium.launch({ headless: false, ...(process.env.ONRISE_CHROME_EXECUTABLE ? { executablePath: process.env.ONRISE_CHROME_EXECUTABLE } : {}) })
  for (const region of regions) for (const mode of ['light', 'dark']) {
    const page = await browser.newPage({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 1, colorScheme: mode })
    await page.addInitScript((chosen) => localStorage.setItem('onrise-ui-mode', chosen), mode)
    await page.goto(`http://127.0.0.1:${address.port}/gallery.html`)
    await page.getByRole('button', { name: region.page }).click()
    if (region.open) {
      await page.getByRole('button', { name: 'Reject', exact: true }).first().focus()
      await page.keyboard.press('Enter')
    }
    const target = page.locator(region.selector).first()
    if (region.name === 'index-sidebar') {
      const bounds = await target.boundingBox()
      if (!bounds) throw new Error('sidebar bounds missing')
      const scroll = await page.evaluate(() => ({ x: scrollX, y: scrollY }))
      await page.screenshot({ path: `${output}/${region.name}-${mode}.png`, fullPage: true, clip: { x: bounds.x + scroll.x, y: bounds.y + scroll.y, width: bounds.width, height: 900 }, animations: 'disabled' })
    } else {
      await target.screenshot({ path: `${output}/${region.name}-${mode}.png`, animations: 'disabled' })
    }
    await page.close()
  }
} finally {
  await browser?.close()
  await new Promise((resolve) => server.close(resolve))
}
