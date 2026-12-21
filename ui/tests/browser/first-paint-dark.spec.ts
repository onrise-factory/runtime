import { expect, test } from '@playwright/test'

interface ModeSample {
  at: string
  mode: string | undefined
}

declare global {
  interface Window {
    __onriseModeSamples?: ModeSample[]
    __onriseSentinelPainted?: boolean
  }
}

interface ScreencastFrameEvent {
  data: string
  sessionId: number
}

const SENTINEL_RGB = { r: 255, g: 0, b: 255 }
const DARK_LUMINANCE_THRESHOLD = 80
// Loose enough to tolerate JPEG compression noise around the sentinel's
// exact color, tight enough that neither theme's background is mistaken
// for it (the light theme is near-white, the dark theme is near-black).
const SENTINEL_MATCH_DISTANCE = 60

interface DecodedFrame {
  r: number
  g: number
  b: number
  luminance: number
}

// Averaged over every pixel of a decoded frame.
async function decodeFrame(page: import('@playwright/test').Page, base64Jpeg: string): Promise<DecodedFrame> {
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
    let r = 0
    let g = 0
    let b = 0
    let pixelCount = 0
    for (let i = 0; i < data.length; i += 4) {
      r += data[i]
      g += data[i + 1]
      b += data[i + 2]
      pixelCount += 1
    }
    r /= pixelCount
    g /= pixelCount
    b /= pixelCount
    return { r, g, b, luminance: 0.2126 * r + 0.7152 * g + 0.0722 * b }
  }, `data:image/jpeg;base64,${base64Jpeg}`)
}

function isSentinelColored(frame: DecodedFrame): boolean {
  const distance = Math.hypot(frame.r - SENTINEL_RGB.r, frame.g - SENTINEL_RGB.g, frame.b - SENTINEL_RGB.b)
  return distance < SENTINEL_MATCH_DISTANCE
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

  // Paint a distinctly-colored sentinel over the whole old (still light)
  // page before reloading, set through the CSSOM property setter rather
  // than an inline style attribute (CSP's style-src only restricts the
  // latter). Every screencast frame still showing it is unambiguously from
  // the document being replaced, however the frame stream happens to be
  // ordered relative to the navigation - this is what makes the stale-frame
  // misclassification from an earlier version of this test impossible.
  await page.evaluate(
    ({ r, g, b }) => {
      const sentinel = document.createElement('div')
      sentinel.style.position = 'fixed'
      sentinel.style.inset = '0'
      sentinel.style.background = `rgb(${r}, ${g}, ${b})`
      sentinel.style.zIndex = '2147483647'
      document.body.appendChild(sentinel)
      window.__onriseSentinelPainted = false
      requestAnimationFrame(() => requestAnimationFrame(() => (window.__onriseSentinelPainted = true)))
    },
    SENTINEL_RGB,
  )
  await page.waitForFunction(() => window.__onriseSentinelPainted === true)

  const cdp = await context.newCDPSession(page)
  const frames: string[] = []
  cdp.on('Page.screencastFrame', (event: ScreencastFrameEvent) => {
    frames.push(event.data)
    void cdp.send('Page.screencastFrameAck', { sessionId: event.sessionId })
  })
  await cdp.send('Page.startScreencast', {
    format: 'jpeg',
    quality: 80,
    maxWidth: 160,
    maxHeight: 160,
    everyNthFrame: 1,
  })

  await page.reload()
  // Collects both the transition and a buffer of frames once the reloaded
  // document has settled, so a brief flash between the sentinel and the
  // final dark state isn't missed by stopping collection too early.
  await page.waitForTimeout(500)
  await cdp.send('Page.stopScreencast')

  const samples = await page.evaluate(() => window.__onriseModeSamples ?? [])
  const afterScriptStart = samples.filter((sample) => sample.at !== 'script-start')
  expect(afterScriptStart.length).toBeGreaterThanOrEqual(1)
  for (const sample of afterScriptStart) {
    expect(sample.mode, `mode at ${sample.at}`).toBe('dark')
  }

  expect(frames.length).toBeGreaterThan(0)

  // Decoded on a separate, CSP-free page: the app's own default-src 'self'
  // CSP blocks a data: image source on the live page.
  const decodePage = await context.newPage()
  await decodePage.goto('about:blank')
  try {
    const decoded: DecodedFrame[] = []
    for (const frame of frames) decoded.push(await decodeFrame(decodePage, frame))

    const firstNewDocumentFrameIndex = decoded.findIndex((frame) => !isSentinelColored(frame))
    expect(
      firstNewDocumentFrameIndex,
      'every captured frame still showed the sentinel painted on the old document - the reloaded document never got captured',
    ).toBeGreaterThanOrEqual(0)

    const newDocumentFrames = decoded.slice(firstNewDocumentFrameIndex)
    newDocumentFrames.forEach((frame, index) => {
      expect(
        frame.luminance,
        `frame ${index} of the reloaded document (r=${frame.r.toFixed(1)}, g=${frame.g.toFixed(1)}, b=${frame.b.toFixed(1)}) was not dark`,
      ).toBeLessThan(DARK_LUMINANCE_THRESHOLD)
    })
  } finally {
    await decodePage.close()
  }
})
