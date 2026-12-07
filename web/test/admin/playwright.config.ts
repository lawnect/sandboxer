import { defineConfig } from '@playwright/test';
import { join } from 'node:path';
import { tmpdir } from 'node:os';

// 관리 콘솔 화면 시험. 서버는 시험이 직접 빌드해 띄우므로 이미지나 게스트가 필요 없다.
export default defineConfig({
  testDir: '.',
  testIgnore: 'capture.spec.ts',
  workers: 1,
  retries: 0,
  timeout: 120_000,
  reporter: 'list',
  outputDir: join(process.env.TEST_OUTPUT_DIR || tmpdir(), 'playwright-admin-results'),
});
