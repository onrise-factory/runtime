import { createServer } from 'node:http'
import { readFile, mkdir } from 'node:fs/promises'
import { extname, join, resolve, sep } from 'node:path'
import { fileURLToPath } from 'node:url'
import { chromium } from '@playwright/test'

const source = resolve(fileURLToPath(new URL('../tests/visual/source/', import.meta.url)))
const reference = process.env.ONRISE_VISUAL_REFERENCE_DIR ?? fileURLToPath(new URL('../tests/visual/reference/', import.meta.url))
const mime = { '.html': 'text/html', '.css': 'text/css', '.js': 'text/javascript', '.svg': 'image/svg+xml' }
const server = createServer((request, response) => {
  response.setHeader('Content-Security-Policy', "default-src 'self'")
  const path = resolve(source, `.${new URL(request.url, 'http://localhost').pathname}`)
  if (!path.startsWith(source + sep)) { response.writeHead(403).end(); return }
  readFile(path).then((body) => { response.setHeader('Content-Type', mime[extname(path)] ?? 'application/octet-stream'); response.writeHead(200).end(body) }).catch(() => response.writeHead(404).end())
})
await new Promise((resolveListen) => server.listen(0, '127.0.0.1', resolveListen))
let browser
try {
  const address = server.address()
  if (!address || typeof address === 'string') throw new Error('reference server has no port')
  browser = await chromium.launch({ headless: false, ...(process.env.ONRISE_CHROME_EXECUTABLE ? { executablePath: process.env.ONRISE_CHROME_EXECUTABLE } : {}) })
  await mkdir(reference, { recursive: true })
  const regions = [
    { page: 'index', name: 'index-sidebar', selector: '.app-sidebar' },
    { page: 'index', name: 'index-table', selector: '.data-table-wrap' },
    { page: 'index', name: 'index-badge', selector: '.status-badge[data-state="cancelled"]' },
    { page: 'index', name: 'index-density', selector: '.density-toggle' },
    { page: 'run', name: 'run-tabs', selector: '.tabs [role="tablist"]' },
    { page: 'run', name: 'run-transcript', selector: '.transcript-box' },
    { page: 'stress-run', name: 'run-stress', selector: '.transcript-box' },
    { page: 'approval', name: 'approval-gate', selector: '.gate-card' },
    { page: 'approval', name: 'approval-dialog', selector: '#reject-dialog > div', open: true },
    { page: 'settings', name: 'settings-controls', selector: '.settings-section:nth-child(4)' },
  ]
  for (const region of regions) {
    if (!process.env.ONRISE_VISUAL_INCLUDE_APPROVED_PNG && ['index-sidebar', 'index-badge', 'index-density', 'run-tabs', 'run-transcript', 'approval-gate', 'settings-controls'].includes(region.name)) continue
    for (const mode of ['light', 'dark']) {
      const page = await browser.newPage({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 1, colorScheme: mode })
      await page.goto(`http://127.0.0.1:${address.port}/${region.page}.html?theme=${mode}`)
      if (region.name === 'index-table') await page.addStyleTag({ url: `http://127.0.0.1:${address.port}/css/owner-table-overrides.css` })
      if (region.open) {
        await page.locator('#reject-dialog').evaluate((element) => element.showModal())
        await page.waitForTimeout(500)
      }
      await page.locator(region.selector).first().screenshot({ path: join(reference, `${region.name}-${mode}.png`), animations: 'disabled' })
      await page.close()
    }
  }
} finally {
  await browser?.close()
  await new Promise((resolveClose) => server.close(resolveClose))
}
