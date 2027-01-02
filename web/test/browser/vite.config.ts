// SPDX-License-Identifier: Apache-2.0
// Serves the app in the host page of the browser checks, without federation.
import { defineConfig } from 'vite';
import solid from '@solidjs/vite-plugin';

export default defineConfig({
  root: new URL('../..', import.meta.url).pathname,
  cacheDir: 'node_modules/.vite-browser',
  // Found up front, so no page reloads in the middle of a check.
  optimizeDeps: { entries: ['test/browser/host.html'] },
  plugins: [solid()],
});
