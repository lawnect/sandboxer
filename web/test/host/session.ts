import { chromium, expect, type BrowserContext, type Page } from '@playwright/test';
import { mkdir, mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { startDevelopment, type Development, type DevelopmentOptions } from '../../../examples/minimal-host/src/dev.ts';

export const imageDir = process.env.SANDBOXER_IMAGE_DIR || process.env.IMG || '';
const root = process.env.TEST_OUTPUT_DIR || tmpdir();
// 시험이 정한 포트(18120~18139)를 이만큼 옮긴다. 다른 시험이 같은 범위를 쓰는 동안 다른 범위에서 돌릴 때 지정한다.
const portOffset = Number(process.env.SANDBOXER_HOST_PORT_OFFSET || 0);
// 시험이 쓰는 포트 하나를 위 오프셋만큼 옮긴 값. 시험이 직접 여는 포트(Pebble, 프록시)에도 같은 규칙을 쓴다.
export const hostPort = (port: number) => port + portOffset;

// 샌드박스 서버(개발 또는 운영 모드)와 최소 호스트를 한 번에 띄운다. 서버 로그는 시험 출력 폴더의 logs에 남는다.
export async function startEnvironment(name: string, options: Partial<DevelopmentOptions> & { portBase: number }): Promise<Development> {
  if (!imageDir) throw Error('Set SANDBOXER_IMAGE_DIR to the guest image directory');
  await mkdir(join(root, 'logs'), { recursive: true });
  // 페이지는 매번 새로 빌드한다(오래된 빌드로 시험이 통과하는 일을 막는다).
  return startDevelopment({ imageDir, logFile: join(root, 'logs', `${name}-server.log`), rebuild: true, ...options, portBase: options.portBase + portOffset });
}

export type Scene = { colorScheme?: 'light' | 'dark'; width?: number; height?: number };
export type Browser = { context: BrowserContext; problems: string[]; open(): Promise<Page>; close(): Promise<void> };

// 새 임시 프로필의 헤드리스 Chromium. 콘솔 오류·페이지 오류·CSP 위반은 problems에 모인다(시험이 끝에 비어 있는지 본다).
// launchArgs는 Chromium 명령줄을 더한다(TLS 시험이 도메인을 127.0.0.1에 묶거나 시험용 CA를 믿게 할 때 쓴다).
export async function openBrowser(scene: Scene = {}, allow: RegExp[] = [], launchArgs: string[] = []): Promise<Browser> {
  const executablePath = process.env.CHROMIUM_EXECUTABLE;
  if (!executablePath) throw Error('Set CHROMIUM_EXECUTABLE');
  await mkdir(root, { recursive: true });
  const profile = await mkdtemp(join(root, 'host-profile-'));
  const colorScheme = scene.colorScheme ?? 'light';
  const context = await chromium.launchPersistentContext(profile, {
    executablePath, headless: true, deviceScaleFactor: 1, colorScheme, locale: 'en-US', args: launchArgs,
    viewport: { width: scene.width ?? 1440, height: scene.height ?? 900 },
    permissions: ['clipboard-read', 'clipboard-write'],
  });
  const problems: string[] = [];
  const watch = (page: Page) => {
    page.on('pageerror', (e) => problems.push('page error: ' + e.message));
    page.on('console', (m) => {
      const line = m.type() + ' ' + m.text().slice(0, 600);
      console.log(line);
      if (m.type() === 'error' && !allow.some((pattern) => pattern.test(m.text()))) problems.push('console: ' + m.text());
    });
    page.on('requestfailed', (r) => {
      const line = 'request failed: ' + r.url().replace(/\/wisp\/[A-Za-z0-9_-]{20,}/, '/wisp/[session]') + ' ' + r.failure()?.errorText;
      console.log(line);
    });
  };
  context.on('page', watch);
  for (const page of context.pages()) watch(page);
  return {
    context, problems,
    open: async () => context.newPage(),
    close: async () => { await context.close().catch(() => {}); await rm(profile, { recursive: true, force: true }); },
  };
}

// 호스트 화면에서 이름만 넣고 로그인한다.
export async function signIn(page: Page, hostUrl: string, name: string) {
  await page.goto(hostUrl);
  await page.locator('#username').fill(name);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page.locator('#user-name')).toHaveText(name);
}

// [샌드박스 시작]을 눌러 새 창을 얻고, 새 창의 요청 확인에서 [확인]을 누른다.
export async function openSandbox(hostPage: Page): Promise<Page> {
  const [popup] = await Promise.all([hostPage.waitForEvent('popup'), hostPage.getByRole('button', { name: 'Start sandbox' }).click()]);
  await confirmRequest(popup);
  return popup;
}

// 샌드박스 창의 요청 확인("<호스트> is requesting access to your sandbox")에서 [확인]을 누른다.
export async function confirmRequest(sandbox: Page) {
  await expect(sandbox.locator('[data-host-request]')).toContainText('Example Host is requesting access to your sandbox', { timeout: 60_000 });
  await sandbox.locator('[data-action="confirm"]').click();
}

// 샌드박스 창이 호스트 흐름을 마치고 게스트까지 'Ready'가 될 때까지 기다린다.
export async function waitReady(sandbox: Page, timeout = 240_000) {
  await expect(sandbox.getByRole('status').first()).toHaveText('Ready', { timeout });
  await expect(sandbox.locator('[data-host-bar]')).toBeVisible();
}
