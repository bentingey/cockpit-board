import { existsSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { defineConfig } from 'vite';
import { svelte } from '@sveltejs/vite-plugin-svelte';

// `npm run dev` serves the board on :5173 and hands /api to a local `go run ./api`,
// or to a running one: COCKPIT_API=https://cockpit.example.com npm run dev
// changeOrigin, because a reverse proxy in front of it may pick the site by the Host header.
const api = { '/api': { target: process.env.COCKPIT_API || 'http://127.0.0.1:7070', changeOrigin: true } };

// `$overlay` is a fork's own additions to the page (web/overlay/index.js) when there are any,
// else src/overlay.js, which adds nothing.
const here = (p) => fileURLToPath(new URL(p, import.meta.url));
const overlay = existsSync(here('overlay/index.js')) ? here('overlay/index.js') : here('src/overlay.js');

export default defineConfig({
  plugins: [svelte()],
  resolve: { alias: { $overlay: overlay } },
  server: { proxy: api },
  preview: { proxy: api },
  build: { outDir: 'dist', emptyOutDir: true, assetsInlineLimit: 0 },
});
