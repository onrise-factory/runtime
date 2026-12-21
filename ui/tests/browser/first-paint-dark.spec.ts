import { expect, test } from '@playwright/test'

interface PaintSample {
  at: string
  mode: string | undefined
  backgroundColor: string
}

declare global {
  interface Window {
    __onriseFirstPaintSamples?: PaintSample[]
  }
}

function parseOklchLightness(color: string): number | null {
  // Chromium's computed style serializes an oklch() background as either a
  // percentage ("16%") or a bare fraction of 1 ("0.16"); normalize both to
  // a 0-100 scale.
  const match = color.match(/oklch\(\s*([\d.]+)(%)?/)
  if (!match) return null
  const value = Number(match[1])
  return match[2] ? value : value * 100
}

test('a localStorage override applied before a reload paints dark from the start, even under a light OS', async ({
  page,
  context,
}) => {
  await context.addInitScript(() => {
    const samples: PaintSample[] = []
    const record = (at: string) => {
      const root: HTMLElement | null = document.documentElement
      samples.push({
        at,
        mode: root?.dataset.mode,
        backgroundColor: root ? getComputedStyle(root).backgroundColor : '',
      })
    }

    // Runs before the parser has even created <html>, so this sample is a
    // baseline showing there is nothing to read yet; it is not asserted dark.
    record('script-start')
    // Each readystatechange fires only once the parser yields back to the
    // event loop, which is after it has already executed every blocking
    // <script> it encountered, including the bootstrap script.
    document.addEventListener('readystatechange', () => record(`readystate:${document.readyState}`))
    requestAnimationFrame(() => record('first-requestAnimationFrame'))

    window.__onriseFirstPaintSamples = samples
  })

  await page.emulateMedia({ colorScheme: 'light' })
  await page.goto('/gallery.html')
  await page.evaluate(() => window.localStorage.setItem('onrise-ui-mode', 'dark'))

  await page.reload()
  await page.waitForFunction(
    () => (window.__onriseFirstPaintSamples ?? []).some((sample) => sample.at === 'first-requestAnimationFrame'),
  )

  const samples = await page.evaluate(() => window.__onriseFirstPaintSamples ?? [])
  const afterScriptStart = samples.filter((sample) => sample.at !== 'script-start')

  expect(samples.length).toBeGreaterThanOrEqual(3)
  expect(afterScriptStart.length).toBeGreaterThanOrEqual(2)

  for (const sample of afterScriptStart) {
    expect(sample.mode, `mode at ${sample.at}`).toBe('dark')
    const lightness = parseOklchLightness(sample.backgroundColor)
    expect(lightness, `could not parse an oklch lightness from "${sample.backgroundColor}" at ${sample.at}`).not.toBeNull()
    expect(lightness as number).toBeLessThan(50)
  }
})
