import { expect, test } from '@playwright/test'

const regions = [
  { page: 'Components', name: 'index-sidebar', actual: '.sidebar-story .onrise-sidebar' },
  { page: 'Components', name: 'index-table', actual: '.index-table-story .table-viewport' },
  { page: 'Components', name: 'index-badge', actual: '.status-badge[data-token="running"]' },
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
    await page.addInitScript((chosen) => localStorage.setItem('onrise-ui-mode', chosen), mode)
    await page.goto('/gallery.html')
    await page.getByRole('button', { name: region.page }).click()
    if ('open' in region) {
      await page.getByRole('button', { name: 'Reject', exact: true }).first().focus()
      await page.keyboard.press('Enter')
    }
    await expect(page.locator(region.actual).first()).toHaveScreenshot(`${region.name}-${mode}.png`, { maxDiffPixelRatio: 0.001 })
  })
}
