import { fileURLToPath } from 'node:url';
import { defineConfig } from 'vite';
import { svelte } from '@sveltejs/vite-plugin-svelte';
import tailwindcss from '@tailwindcss/vite';
import { onshelfServiceWorker } from './src/lib/sw-build.mjs';

export default defineConfig({
  plugins: [tailwindcss(), svelte(), onshelfServiceWorker(fileURLToPath(new URL('./src/sw.js', import.meta.url)))],
  build: {
    outDir: 'dist',
    emptyOutDir: true
  },
  server: {
    proxy: {
      '/api': 'http://localhost:8085'
    }
  }
});
