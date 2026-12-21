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
