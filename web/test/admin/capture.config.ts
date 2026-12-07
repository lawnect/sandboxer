import { defineConfig } from '@playwright/test';
import { join } from 'node:path';
import { tmpdir } from 'node:os';

// 화면 캡처 전용 설정. 라이트·다크 1440px, 좁은 화면 390px로 화면마다 찍는다.
export default defineConfig({
  testDir: '.',
  testMatch: 'capture.spec.ts',
  workers: 1,
  retries: 0,
  timeout: 240_000,
  reporter: 'list',
  outputDir: join(process.env.TEST_OUTPUT_DIR || tmpdir(), 'playwright-admin-capture-results'),
});
