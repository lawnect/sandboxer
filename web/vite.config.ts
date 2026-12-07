import { fileURLToPath } from 'node:url';
import { defineConfig } from 'vite';
import { svelte } from '@sveltejs/vite-plugin-svelte';
import tailwind from '@tailwindcss/vite';
import icons from 'unplugin-icons/vite';
import { copySDK } from './sdk-assets.ts';
const local = (path: string) => fileURLToPath(new URL(path, import.meta.url));
export default defineConfig({
  root: local('./'), resolve: {alias: {$lib: local('./src/lib')}},
  plugins: [tailwind(), svelte({configFile: local('./svelte.config.ts')}), icons({compiler: 'svelte'}), {
    name: 'guest-sdk', async writeBundle() { await copySDK(local('./dist/sdk')); }
  }],
  build: {
    assetsInlineLimit: 0, modulePreload: false,
    // 서비스 워커는 페이지 번들과 따로 만들어 루트에 `chunk-cache.js`로 둔다. 범위가 사이트 전체여야 하고 해시가 붙으면 갱신이 어렵다.
    rollupOptions: {
      input: {main: local('./index.html'), admin: local('./admin/index.html'), 'chunk-cache': local('./src/chunk-cache/sw.ts')},
      output: {entryFileNames: (chunk) => chunk.name === 'chunk-cache' ? 'chunk-cache.js' : 'assets/[name]-[hash].js'},
    },
  },
});
