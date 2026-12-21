import { expect, test } from '@playwright/test'

interface ModeSample {
  at: string
  mode: string | undefined
}

declare global {
  interface Window {
    __onriseModeSamples?: ModeSample[]
  }
}

interface ScreencastFrameEvent {
  data: string
  sessionId: number
}

interface FrameNavigatedEvent {
  frame: { parentId?: string }
}

// The average of R/G/B weighted by perceived brightness (standard relative
// luminance coefficients), over every pixel of a decoded frame.
async function averageLuminance(page: import('@playwright/test').Page, base64Jpeg: string): Promise<number> {
  return page.evaluate(async (dataUrl) => {
    const image = new Image()
    const loaded = new Promise<void>((resolve, reject) => {
      image.onload = () => resolve()
      image.onerror = () => reject(new Error('failed to decode the screencast frame'))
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
  })

  await page.emulateMedia({ colorScheme: 'light' })
  await page.goto('/gallery.html')
  await page.evaluate(() => window.localStorage.setItem('onrise-ui-mode', 'dark'))

  // A screencast gives actual painted frames, unlike requestAnimationFrame
  // (which runs before the browser paints that frame) or getComputedStyle
  // (which reflects the DOM, not what was ever displayed on screen).
  const cdp = await context.newCDPSession(page)
  await cdp.send('Page.enable')
  await cdp.send('Page.startScreencast', {
    format: 'jpeg',
    quality: 60,
    maxWidth: 160,
    maxHeight: 160,
    everyNthFrame: 1,
  })

  let mainFrameNavigated = false
  const framesAfterNavigation: string[] = []
  cdp.on('Page.frameNavigated', (event: FrameNavigatedEvent) => {
    if (event.frame.parentId === undefined) mainFrameNavigated = true
  })
  cdp.on('Page.screencastFrame', (event: ScreencastFrameEvent) => {
    void cdp.send('Page.screencastFrameAck', { sessionId: event.sessionId })
    // Only keep frames that belong to the reloaded document: the commit of
    // frameNavigated happens before the new document is parsed or painted,
    // so this is the first point a frame could show the new page at all.
    if (mainFrameNavigated) framesAfterNavigation.push(event.data)
  })

  await page.reload()
  await expect.poll(() => framesAfterNavigation.length, { timeout: 5000 }).toBeGreaterThan(0)
  await cdp.send('Page.stopScreencast')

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
    for (const frame of framesAfterNavigation) {
      const luminance = await averageLuminance(decodePage, frame)
      expect(luminance, 'a frame painted after the reload was not dark').toBeLessThan(80)
    }
  } finally {
    await decodePage.close()
  }
})
