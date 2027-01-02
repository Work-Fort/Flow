// SPDX-License-Identifier: Apache-2.0
import { defineConfig } from '@playwright/test';

const PORT = 5199;

export default defineConfig({
  testDir: 'test/browser',
  testMatch: '*.spec.ts',
  fullyParallel: true,
  workers: 4,
  timeout: 30_000,
  reporter: 'list',
  use: { baseURL: `http://127.0.0.1:${PORT}` },
  projects: [
    { name: 'chromium', use: { browserName: 'chromium' } },
    // The engine of the desktop app on Linux, for what it may paint differently.
    { name: 'webkit', use: { browserName: 'webkit' }, testMatch: 'quick-view-pictures.spec.ts' },
  ],
  webServer: {
    command: `pnpm exec vite --config test/browser/vite.config.ts --host 127.0.0.1 --port ${PORT} --strictPort`,
    url: `http://127.0.0.1:${PORT}/test/browser/host.html`,
    timeout: 60_000,
  },
});
