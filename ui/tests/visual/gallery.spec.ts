import { expect, test } from '@playwright/test'

const regions = [
  { page: 'Components', name: 'index-sidebar', actual: '.sidebar-story .onrise-sidebar' },
  { page: 'Components', name: 'index-table', actual: '.index-table-story .table-viewport' },
  { page: 'Components', name: 'index-badge', actual: '.status-badge[data-token="cancelled"]' },
  { page: 'Components', name: 'index-density', actual: '.stress-table-story .density-toggle' },
  { page: 'Run detail', name: 'run-tabs', actual: '.run-tabs [role="tablist"]' },
  { page: 'Run detail', name: 'run-transcript', actual: '.run-tabs .transcript-tail' },
  { page: 'Run detail', name: 'run-stress', actual: '.component-gallery > .transcript-tail' },
  { page: 'Approval', name: 'approval-gate', actual: '.gate-card' },
  { page: 'Approval', name: 'approval-dialog', actual: 'dialog[open] .dialog-panel', open: true },
  { page: 'Tokens & theme', name: 'settings-controls', actual: '.settings-story .settings-section' },
] as const

for (const region of regions) for (const mode of ['light', 'dark'] as const) {
  test(`${region.name} ${mode} matches approved mockup region`, async ({ page }) => {
    expect(page.context().browser()?.version()).toContain('161.0.8219.4')
    await page.emulateMedia({ colorScheme: mode })
    await page.addInitScript((chosen) => localStorage.setItem('onrise-ui-mode', chosen), mode)
    await page.goto('/gallery.html')
    await page.getByRole('button', { name: region.page }).click()
    if ('open' in region) {
      await page.getByRole('button', { name: 'Reject', exact: true }).first().focus()
      await page.keyboard.press('Enter')
    }
    const target = page.locator(region.actual).first()
    if (mode === 'light' && (region.name === 'index-sidebar' || region.name === 'index-table')) {
      const selector = region.name === 'index-sidebar' ? '.sidebar-story .brand-name' : '.index-table-story .cell-id a'
      const expectedFamily = region.name === 'index-sidebar' ? 'Noto Sans' : 'Liberation Mono'
      const session = await page.context().newCDPSession(page)
      try {
        await session.send('DOM.enable')
        await session.send('CSS.enable')
        const { root } = await session.send('DOM.getDocument')
        const { nodeId } = await session.send('DOM.querySelector', { nodeId: root.nodeId, selector })
        expect(nodeId).toBeGreaterThan(0)
        const { fonts } = await session.send('CSS.getPlatformFontsForNode', { nodeId })
        expect(fonts.some((font) => font.familyName === expectedFamily && font.glyphCount > 0)).toBe(true)
      } finally {
        await session.detach()
      }
    }
    if (region.name === 'index-sidebar') {
      const bounds = await target.boundingBox()
      if (!bounds) throw new Error('sidebar bounds missing')
      const scroll = await page.evaluate(() => ({ x: scrollX, y: scrollY }))
      const visible = await page.screenshot({ fullPage: true, clip: { x: bounds.x + scroll.x, y: bounds.y + scroll.y, width: bounds.width, height: 900 }, animations: 'disabled' })
      expect(visible).toMatchSnapshot(`${region.name}-${mode}.png`, { maxDiffPixelRatio: 0.001 })
    } else {
      await expect(target).toHaveScreenshot(`${region.name}-${mode}.png`, { maxDiffPixelRatio: 0.001 })
    }
  })
}
