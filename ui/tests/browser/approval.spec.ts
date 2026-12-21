import { expect, test } from '@playwright/test'

for (const mode of ['light', 'dark'] as const) test(`approval colour follows state instead of row position in ${mode}`, async ({ page }) => {
  await page.addInitScript((chosen) => localStorage.setItem('onrise-ui-mode', chosen), mode)
  await page.goto('/gallery.html')
  await page.getByRole('button', { name: 'Approval' }).click()

  const colour = (selector: string) => page.locator(selector).evaluate((element) => getComputedStyle(element).backgroundColor)
  const firstApproved = await colour('[aria-label="design approval gate"] .approver-row:first-child .approver-state')
  const firstWaiting = await colour('[aria-label="specification approval gate"] .approver-row:first-child .approver-state')
  expect(firstWaiting).toBe('rgba(0, 0, 0, 0)')

  const laterApproved = await colour('[aria-label="reordered approval gate"] .approver-row:last-child .approver-state')
  expect(laterApproved).toBe(firstApproved)
  expect(laterApproved).not.toBe(firstWaiting)
})
