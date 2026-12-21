import { expect, test } from '@playwright/test'

declare global {
  interface Window {
    __modeSamples?: Array<{ readyState: DocumentReadyState; mode: string | undefined }>
  }
}

test('a dark-mode override is applied before DOM parsing completes', async ({ page }) => {
  await page.addInitScript(() => {
    window.localStorage.setItem('onrise-ui-mode', 'dark')
    const samples: Array<{ readyState: DocumentReadyState; mode: string | undefined }> = []
    const record = () => {
      const root: HTMLElement | null = document.documentElement
      samples.push({ readyState: document.readyState, mode: root?.dataset.mode })
    }
    record()
    document.addEventListener('readystatechange', record)
    window.__modeSamples = samples
  })

  await page.goto('/gallery.html')
  await page.waitForLoadState('load')

  const samples = await page.evaluate(() => window.__modeSamples ?? [])
  const afterInitialLoading = samples.filter((sample) => sample.readyState !== 'loading')

  expect(samples.length).toBeGreaterThan(1)
  expect(afterInitialLoading.length).toBeGreaterThan(0)
  for (const sample of afterInitialLoading) {
    expect(sample.mode).toBe('dark')
  }

  const finalMode = await page.evaluate(() => document.documentElement.dataset.mode)
  expect(finalMode).toBe('dark')
})
