import { defineConfig, devices } from '@playwright/test'

export default defineConfig({
  testDir: './tests/visual',
  reporter: [['list']],
  snapshotPathTemplate: '{testDir}/reference/{arg}{ext}',
  expect: { toHaveScreenshot: { maxDiffPixelRatio: 0.001, animations: 'disabled' } },
  use: { baseURL: 'http://127.0.0.1:4310', viewport: { width: 1440, height: 900 }, deviceScaleFactor: 1, headless: false, launchOptions: { executablePath: process.env.ONRISE_CHROME_EXECUTABLE } },
  webServer: { command: 'node tests/serve-static.mjs', url: 'http://127.0.0.1:4310', reuseExistingServer: false },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'], viewport: { width: 1440, height: 900 }, deviceScaleFactor: 1 } }],
})
