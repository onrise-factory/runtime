import { expect, test } from '@playwright/test'

interface ModeSample {
  at: string
  mode: string | undefined
}

declare global {
  interface Window {
    __onriseModeSamples?: ModeSample[]
    __onrisePainted?: boolean
  }
}

// The average of R/G/B weighted by perceived brightness (standard relative
// luminance coefficients), over every pixel of a decoded frame.
async function averageLuminance(page: import('@playwright/test').Page, base64Jpeg: string): Promise<number> {
  return page.evaluate(async (dataUrl) => {
    const image = new Image()
    const loaded = new Promise<void>((resolve, reject) => {
      image.onload = () => resolve()
      image.onerror = () => reject(new Error('failed to decode the screenshot'))
    })
    image.src = dataUrl
    await loaded

    const canvas = document.createElement('canvas')
    canvas.width = image.naturalWidth
    canvas.height = image.naturalHeight
    const ctx = canvas.getContext('2d')
    if (!ctx) throw new Error('could not get a 2d canvas context')
    ctx.drawImage(image, 0, 0)

    const { data } = ctx.getImageData(0, 0, canvas.width, canvas.height)
    let total = 0
    let pixelCount = 0
    for (let i = 0; i < data.length; i += 4) {
      total += 0.2126 * data[i] + 0.7152 * data[i + 1] + 0.0722 * data[i + 2]
      pixelCount += 1
    }
    return total / pixelCount
  }, `data:image/jpeg;base64,${base64Jpeg}`)
}

test('a localStorage override applied before a reload paints dark from the start, even under a light OS', async ({
  page,
  context,
}) => {
  await context.addInitScript(() => {
    const samples: ModeSample[] = []
    const record = (at: string) => samples.push({ at, mode: document.documentElement?.dataset.mode })

    // Runs before the parser has even created <html>, so this sample is a
    // baseline showing there is nothing to read yet; it is not asserted dark.
    record('script-start')
    // Each readystatechange fires only once the parser yields back to the
    // event loop, which is after it has already executed every blocking
    // <script> it encountered, including the bootstrap script.
    document.addEventListener('readystatechange', () => record(`readystate:${document.readyState}`))
    window.__onriseModeSamples = samples

    // A nested requestAnimationFrame only fires once the browser has
    // rendered the frame scheduled by the outer one, so this is a reliable
    // "has painted at least once" signal for *this* document - unlike a CDP
    // screencast, whose frames can't be reliably correlated to a specific
    // navigation (an in-flight frame from the page being replaced can be
    // delivered after the new navigation's own lifecycle events).
    window.__onrisePainted = false
    requestAnimationFrame(() => requestAnimationFrame(() => (window.__onrisePainted = true)))
  })

  await page.emulateMedia({ colorScheme: 'light' })
  await page.goto('/gallery.html')
  await page.evaluate(() => window.localStorage.setItem('onrise-ui-mode', 'dark'))

  const cdp = await context.newCDPSession(page)
  await page.reload()
  await page.waitForFunction(() => window.__onrisePainted === true)
  // A single, synchronous capture of the current compositor output, taken
  // only once the reloaded document itself has confirmed it has painted -
  // not a stream of frames that has to be matched back to this navigation.
  const { data: screenshotJpeg } = await cdp.send('Page.captureScreenshot', { format: 'jpeg', quality: 80 })

  const samples = await page.evaluate(() => window.__onriseModeSamples ?? [])
  const afterScriptStart = samples.filter((sample) => sample.at !== 'script-start')
  expect(afterScriptStart.length).toBeGreaterThanOrEqual(1)
  for (const sample of afterScriptStart) {
    expect(sample.mode, `mode at ${sample.at}`).toBe('dark')
  }

  // Decoded on a separate, CSP-free page: the app's own default-src 'self'
  // CSP blocks a data: image source on the live page.
  const decodePage = await context.newPage()
  await decodePage.goto('about:blank')
  try {
    const luminance = await averageLuminance(decodePage, screenshotJpeg)
    expect(luminance, 'the frame painted after the reload was not dark').toBeLessThan(80)
  } finally {
    await decodePage.close()
  }
})
