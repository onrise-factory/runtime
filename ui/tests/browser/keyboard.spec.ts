import { expect, test } from '@playwright/test'
import type { Locator, Page } from '@playwright/test'

async function tabTo(page: Page, target: Locator) {
  for (let index = 0; index < 300; index++) {
    await page.keyboard.press('Tab')
    if (await target.evaluate((element) => document.activeElement === element)) return
  }
  throw new Error(`keyboard tab order did not reach ${target}`)
}

async function expectCobaltFocus(target: Locator) {
  const focus = await target.evaluate((element) => {
    const style = getComputedStyle(element)
    const ring = getComputedStyle(document.documentElement).getPropertyValue('--onrise-color-ring').trim()
    const context = document.createElement('canvas').getContext('2d')!
    context.fillStyle = ring
    const expected = context.fillStyle
    context.fillStyle = style.outlineColor
    return { actual: context.fillStyle, expected, width: style.outlineWidth, kind: style.outlineStyle, offset: style.outlineOffset, visible: element.matches(':focus-visible') }
  })
  expect(focus.actual, await target.evaluate((element) => element.outerHTML.slice(0, 240))).toBe(focus.expected)
  expect(focus.width).toBe('2px')
  expect(focus.kind).toBe('solid')
  expect(focus.offset).toBe('2px')
  expect(focus.visible).toBe(true)
}

for (const mode of ['light', 'dark'] as const) test(`every mounted gallery control exposes visible Cobalt keyboard focus in ${mode}`, async ({ page }) => {
  await page.addInitScript((chosen) => localStorage.setItem('onrise-ui-mode', chosen), mode)
  await page.goto('/gallery.html')
  for (const name of ['Tokens & theme', 'Components', 'Run detail', 'Approval']) {
    await page.getByRole('button', { name }).click()
    const controls = page.locator('.component-gallery button:not([disabled]):not([tabindex="-1"]), .component-gallery a[href], .component-gallery input:not([disabled]), .component-gallery textarea:not([disabled]), .component-gallery [tabindex="0"]')
    for (let index = 0, count = await controls.count(); index < count; index++) {
      const target = controls.nth(index)
      if (!await target.isVisible()) continue
      await tabTo(page, target)
      await expectCobaltFocus(target)
    }
  }
})

test('all gallery controls work from the keyboard with Cobalt focus', async ({ page }) => {
  await page.goto('/gallery.html')
  await tabTo(page, page.getByRole('button', { name: 'Tokens & theme' }))
  await expect(page.getByRole('button', { name: 'Tokens & theme' })).toBeFocused()
  const costInput = page.getByRole('textbox', { name: 'Max cost per run' })
  await tabTo(page, costInput)
  await expectCobaltFocus(costInput)
  await tabTo(page, page.getByRole('button', { name: 'Components' }))
  await page.keyboard.press('Enter')
  const nav = page.getByRole('navigation', { name: 'Main navigation' }).first()
  await tabTo(page, nav.getByRole('button', { name: 'Collapse sidebar' }))
  await expectCobaltFocus(nav.getByRole('button', { name: 'Collapse sidebar' }))
  await page.keyboard.press('Enter')
  await expect(nav.getByRole('button', { name: 'Expand sidebar' })).toBeFocused()
  await tabTo(page, nav.getByRole('button', { name: 'Toggle color theme' }))
  await expectCobaltFocus(nav.getByRole('button', { name: 'Toggle color theme' }))
  await page.keyboard.press('Enter')
  await expect(page.locator('html')).toHaveAttribute('data-mode', 'dark')
  const table = page.locator('.stress-table-story .onrise-data-table')
  await tabTo(page, table.getByRole('button', { name: 'Compact' }))
  await expectCobaltFocus(table.getByRole('button', { name: 'Compact' }))
  await page.keyboard.press('Enter')
  await expect(table.getByRole('button', { name: 'Compact' })).toHaveAttribute('aria-pressed', 'true')
  await tabTo(page, table.getByRole('button', { name: 'Next page' }))
  await expectCobaltFocus(table.getByRole('button', { name: 'Next page' }))
  await page.keyboard.press('Enter')
  await expect(table.getByText('Page 2 of 2')).toBeVisible()
  await tabTo(page, table.getByRole('button', { name: 'Previous page' }))
  await page.keyboard.press('Enter')
  await expect(table.getByText('Page 1 of 2')).toBeVisible()
  await tabTo(page, page.getByRole('button', { name: 'Run detail' }))
  await page.keyboard.press('Enter')
  const tab = page.getByRole('tab', { name: 'Transcript' })
  await tabTo(page, tab)
  await expectCobaltFocus(tab)
  await page.keyboard.press('End')
  const filesTab = page.getByRole('tab', { name: 'Files changed' })
  await expect(filesTab).toHaveAttribute('aria-selected', 'true')
  await expect(filesTab).toBeFocused()
  await expectCobaltFocus(filesTab)
  await page.keyboard.press('Home')
  await expect(tab).toHaveAttribute('aria-selected', 'true')
  await expect(tab).toBeFocused()
  await page.keyboard.press('ArrowRight')
  const checksTab = page.getByRole('tab', { name: 'Checks' })
  await expect(checksTab).toHaveAttribute('aria-selected', 'true')
  await expect(checksTab).toBeFocused()
  await expectCobaltFocus(checksTab)
  await page.keyboard.press('ArrowLeft')
  await expect(tab).toHaveAttribute('aria-selected', 'true')
  await tabTo(page, page.getByRole('button', { name: 'Approval' }))
  await page.keyboard.press('Enter')
  const opener = page.getByRole('button', { name: 'Reject', exact: true }).first()
  await tabTo(page, opener)
  await expectCobaltFocus(opener)
  await page.keyboard.press('Enter')
  await expect(page.locator('dialog[open]')).toBeVisible()
  await expect(page.getByRole('textbox', { name: 'Reason' })).toBeFocused()
  await page.keyboard.press('Shift+Tab')
  await expect(page.getByRole('button', { name: 'Close dialog' })).toBeFocused()
  await page.keyboard.press('Tab')
  await expect(page.getByRole('textbox', { name: 'Reason' })).toBeFocused()
  for (let index = 0; index < 5; index++) {
    await page.keyboard.press('Tab')
    expect(await page.evaluate(() => document.activeElement?.closest('dialog') !== null)).toBe(true)
  }
  await page.keyboard.press('Escape')
  await expect(opener).toBeFocused()
  await page.keyboard.press('Enter')
  await tabTo(page, page.getByRole('button', { name: 'Cancel' }))
  await expectCobaltFocus(page.getByRole('button', { name: 'Cancel' }))
  await page.keyboard.press('Enter')
  await expect(opener).toBeFocused()
  await page.keyboard.press('Enter')
  await tabTo(page, page.getByRole('button', { name: 'Close dialog' }))
  await expectCobaltFocus(page.getByRole('button', { name: 'Close dialog' }))
  await page.keyboard.press('Enter')
  await expect(opener).toBeFocused()
  await page.keyboard.press('Enter')
  await page.keyboard.type('Needs changes')
  await tabTo(page, page.getByRole('button', { name: 'Reject run' }))
  await expectCobaltFocus(page.getByRole('button', { name: 'Reject run' }))
  await page.keyboard.press('Enter')
  await expect(opener).toBeFocused()
})

for (const mode of ['light', 'dark'] as const) test(`stress transcript wraps and long title row retains its height in ${mode}`, async ({ page }) => {
  await page.addInitScript((chosen) => localStorage.setItem('onrise-ui-mode', chosen), mode)
  await page.goto('/gallery.html')
  await page.getByRole('button', { name: 'Run detail' }).click()
  const lines = page.getByTestId('transcript-line')
  await expect(lines).toHaveCount(514)
  expect(await lines.nth(14).textContent()).toHaveLength(2000)
  expect(await lines.nth(513).textContent()).toHaveLength(2000)
  expect(await lines.nth(14).evaluate((line) => getComputedStyle(line).fontFamily)).toMatch(/mono/)
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
  await page.getByRole('button', { name: 'Components' }).click()
  const table = page.locator('.stress-table-story .onrise-data-table')
  const longHeight = await table.locator('tbody tr').first().evaluate((row) => row.getBoundingClientRect().height)
  await table.getByRole('button', { name: 'Next page' }).click()
  const normalHeight = await table.locator('tbody tr').first().evaluate((row) => row.getBoundingClientRect().height)
  expect(longHeight).toBe(normalHeight)
  await table.getByRole('button', { name: 'Compact' }).click()
  expect(await table.locator('tbody tr').first().evaluate((row) => row.getBoundingClientRect().height)).toBe(28)
  await table.getByRole('button', { name: 'Previous page' }).click()
  expect(await table.locator('tbody tr').first().evaluate((row) => row.getBoundingClientRect().height)).toBe(28)
})
