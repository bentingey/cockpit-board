import { defineConfig } from 'vite';
import { svelte } from '@sveltejs/vite-plugin-svelte';

// `npm run dev` serves the board on :5173 and hands /api to a local `go run ./api`,
// or to a running one: COCKPIT_API=https://cockpit.example.com npm run dev
// changeOrigin, because a reverse proxy in front of it may pick the site by the Host header.
const api = { '/api': { target: process.env.COCKPIT_API || 'http://127.0.0.1:7070', changeOrigin: true } };

export default defineConfig({
  plugins: [svelte()],
  server: { proxy: api },
  preview: { proxy: api },
  build: { outDir: 'dist', emptyOutDir: true, assetsInlineLimit: 0 },
});
