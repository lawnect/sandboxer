import { defineConfig } from '@playwright/test';
import { join } from 'node:path';
import { tmpdir } from 'node:os';

// 화면 캡처 전용 설정. 밝은 테마 1440, 어두운 테마 1440, 좁은 화면 390으로 찍는다.
export default defineConfig({
  testDir: '.',
  testMatch: 'capture.spec.ts',
  workers: 1,
  retries: 0,
  timeout: 420_000,
  reporter: 'list',
  outputDir: join(process.env.TEST_OUTPUT_DIR || tmpdir(), 'playwright-host-capture-results'),
});
