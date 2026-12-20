import { closeSync, openSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { defineConfig } from 'vite';
import { svelte } from '@sveltejs/vite-plugin-svelte';
import tailwindcss from '@tailwindcss/vite';
import { onshelfServiceWorker } from './src/lib/sw-build.mjs';

// emptyOutDir wipes dist/, including the tracked dist/.keep placeholder that
// keeps web/embed.go compiling. Recreate it after the bundle is written.
// 'a' creates the file without truncating an existing one.
function keepDistPlaceholder() {
  return {
    name: 'onshelf-keep-dist-placeholder',
    apply: 'build',
    closeBundle: {
      order: 'post',
      handler() {
        closeSync(openSync(fileURLToPath(new URL('./dist/.keep', import.meta.url)), 'a'));
      }
    }
  };
}

export default defineConfig({
  plugins: [
    tailwindcss(),
    svelte(),
    onshelfServiceWorker(fileURLToPath(new URL('./src/sw.js', import.meta.url))),
    keepDistPlaceholder()
  ],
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
