import { defineConfig } from '@playwright/test';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
export default defineConfig({
  testDir: '.', testIgnore: ['admin/**', 'host/**'], workers: 1, retries: 0, timeout: 220_000, reporter: 'list',
  outputDir: join(process.env.TEST_OUTPUT_DIR || tmpdir(), 'playwright-results'),
});
