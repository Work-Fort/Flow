import { defineConfig } from 'vite';
import solid from '@solidjs/vite-plugin';
import { federation } from '@module-federation/vite';

export default defineConfig({
  plugins: [
    solid(),
    federation({
      name: 'flow',
      filename: 'remoteEntry.js',
      exposes: {
        './index': './src/index.tsx',
      },
      // Solid is intentionally not shared: each remote bundles its own copy
      // (Solid 2 permanently unshared, #workfort#1092).
      shared: {
        '@voidable/ui': { singleton: true },
      },
    }),
  ],
  build: { target: 'esnext', outDir: 'dist' },
});
