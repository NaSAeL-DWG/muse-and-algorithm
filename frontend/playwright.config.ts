import { defineConfig } from '@playwright/test'

export default defineConfig({
  testDir: './tests/browser',
  outputDir: `../.runtime/playwright/${Date.now()}`,
  workers: 1,
  use: {
    baseURL: 'http://127.0.0.1:18173',
    channel: process.platform === 'win32' ? 'msedge' : undefined,
    trace: 'retain-on-failure',
  },
  webServer: {
    command: 'npm run dev -- --port 18173 --strictPort',
    url: 'http://127.0.0.1:18173',
    reuseExistingServer: false,
  },
})
