import { defineConfig } from 'vite';
import solid from 'vite-plugin-solid';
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
      shared: {
        'solid-js': { singleton: true },
        'solid-js/web': { singleton: true },
        'solid-js/store': { singleton: true },
        '@voidable/ui': { singleton: true },
      },
    }),
  ],
  build: { target: 'esnext', outDir: 'dist' },
});
