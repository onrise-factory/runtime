import { expect, test } from '@playwright/test'

declare global {
  interface Window {
    __cspViolations?: string[]
  }
}

test('the gallery loads offline under a self-only CSP with no violations', async ({ page, baseURL }) => {
  if (!baseURL) throw new Error('baseURL is not configured')
  const origin = new URL(baseURL).origin

  const failedRequests: string[] = []
  const crossOriginRequests: string[] = []
  const cspConsoleMessages: string[] = []
  const nonOkSameOriginResponses: string[] = []

  await page.addInitScript(() => {
    const violations: string[] = []
    document.addEventListener('securitypolicyviolation', (event) => {
      violations.push(event.violatedDirective)
    })
    window.__cspViolations = violations
  })

  await page.route('**/*', async (route) => {
    const requestUrl = new URL(route.request().url())
    if (requestUrl.origin !== origin) {
      crossOriginRequests.push(requestUrl.href)
      await route.abort()
      return
    }
    await route.continue()
  })

  page.on('requestfailed', (request) => failedRequests.push(request.url()))
  page.on('console', (message) => {
    if (/content security policy/i.test(message.text())) cspConsoleMessages.push(message.text())
  })
  page.on('response', (response) => {
    const responseUrl = new URL(response.url())
    if (responseUrl.origin === origin && !response.ok()) {
      nonOkSameOriginResponses.push(`${response.status()} ${response.url()}`)
    }
  })

  await page.goto('/gallery.html')
  await page.waitForLoadState('networkidle')

  const cspViolations = await page.evaluate(() => window.__cspViolations ?? [])

  expect(crossOriginRequests).toEqual([])
  expect(failedRequests).toEqual([])
  expect(cspConsoleMessages).toEqual([])
  expect(cspViolations).toEqual([])
  expect(nonOkSameOriginResponses).toEqual([])
})

test('tabs and open dialog inject no styles or CSP violations', async ({ page }) => {
  await page.addInitScript(() => {
    window.__cspViolations = []
    document.addEventListener('securitypolicyviolation', (event) => window.__cspViolations?.push(event.violatedDirective))
  })
  await page.goto('/gallery.html')
  await page.getByRole('button', { name: 'Run detail' }).click()
  await expect(page.locator('[style]')).toHaveCount(0)
  await page.getByRole('tab', { name: 'Evidence' }).click()
  await expect(page.locator('[style]')).toHaveCount(0)
  await page.keyboard.press('Home')
  await expect(page.getByRole('tab', { name: 'Transcript' })).toHaveAttribute('aria-selected', 'true')
  await expect(page.locator('[style]')).toHaveCount(0)
  await page.getByRole('button', { name: 'Approval' }).click()
  await page.getByRole('button', { name: 'Reject', exact: true }).first().focus()
  await page.keyboard.press('Enter')
  await expect(page.locator('dialog[open]')).toBeVisible()
  expect(await page.locator('[style]').evaluateAll((nodes) => nodes.map((node) => [node.tagName, node.getAttribute('style')]))).toEqual([])
  expect(await page.locator('style').count()).toBe(0)
  expect(await page.evaluate(() => window.__cspViolations)).toEqual([])
})

test('every gallery sprite reference resolves to a local symbol', async ({ page }) => {
  const response = await page.request.get('/icons/icons.svg')
  expect(response.ok()).toBe(true)
  const ids = [...(await response.text()).matchAll(/<symbol id="([^"]+)"/g)].map((match) => match[1])
  await page.goto('/gallery.html')
  for (const pageName of ['Tokens & theme', 'Components', 'Run detail', 'Approval']) {
    await page.getByRole('button', { name: pageName }).click()
    expect(await page.locator('[style], style').count(), `${pageName} injected style`).toBe(0)
    const references = await page.locator('svg use').evaluateAll((uses) => uses.map((use) => use.getAttribute('href')))
    for (const href of references) {
      expect(href, `${pageName} sprite reference`).toMatch(/^\/icons\/icons\.svg#[a-z][a-z0-9-]*$/)
      expect(ids, `${pageName} missing ${href}`).toContain(href!.split('#')[1])
    }
  }
})
