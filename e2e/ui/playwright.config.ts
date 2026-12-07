import { defineConfig } from '@playwright/test'

// Drives the real app through the `wails dev` dev-server URL (Go backend + Wails
// IPC over websocket). Start it first with e2e/scripts/ui-dev.sh.
export default defineConfig({
  testDir: '.',
  testMatch: /.*\.spec\.ts/,
  workers: 1,
  fullyParallel: false,
  timeout: 90_000,
  expect: { timeout: 15_000 },
  reporter: [['list'], ['json', { outputFile: '../results/ui-tests.json' }]],
  outputDir: 'test-results',
  use: {
    baseURL: process.env.KAFKALET_DEV_URL ?? 'http://localhost:34115',
    viewport: { width: 1440, height: 900 },
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
  },
})
