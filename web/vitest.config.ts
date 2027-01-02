import { configDefaults, defineConfig } from 'vitest/config';
import solid from '@solidjs/vite-plugin';

export default defineConfig({
  plugins: [solid()],
  // test/browser runs in a real browser: `pnpm test:browser`.
  test: {
    environment: 'jsdom',
    setupFiles: ['./test/no-browser-storage.setup.ts'],
    exclude: [...configDefaults.exclude, 'test/browser/**'],
  },
});
