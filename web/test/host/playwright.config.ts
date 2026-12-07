import { defineConfig } from '@playwright/test';
import { join } from 'node:path';
import { tmpdir } from 'node:os';

// 호스트 연결 시험. 시험이 샌드박스 서버와 최소 호스트를 직접 띄우므로 따로 띄워 둘 서버는 없고, 게스트 이미지 폴더(SANDBOXER_IMAGE_DIR)만 필요하다.
export default defineConfig({
  testDir: '.',
  testMatch: '*.spec.ts',
  testIgnore: 'capture.spec.ts',
  workers: 1,
  retries: 0,
  timeout: 420_000,
  reporter: 'list',
  outputDir: join(process.env.TEST_OUTPUT_DIR || tmpdir(), 'playwright-host-results'),
});
