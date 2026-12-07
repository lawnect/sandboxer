import { generateKeyPairSync } from 'node:crypto';
import { mkdir } from 'node:fs/promises';
import { join } from 'node:path';
import { request, type APIRequestContext, type Page } from '@playwright/test';
import { expect, openPage, origin, startConsole, test, type Scene } from './fixture.ts';

// 화면 캡처. SANDBOXER_CAPTURE_DIR에 화면마다 라이트 1440, 다크 1440, 좁은 390 이미지를 저장한다.
// SANDBOXER_CAPTURE_IMAGE_SOURCE에 이미지 폴더를 주면 읽기만 하는 심볼릭 링크로 이어 개요·이미지 화면에 실제 이미지를 보인다.
const outDir = process.env.SANDBOXER_CAPTURE_DIR;
const imageSource = process.env.SANDBOXER_CAPTURE_IMAGE_SOURCE;

const scenes: (Scene & { name: string })[] = [
  { name: 'light-1440', colorScheme: 'light', width: 1440, height: 900 },
  { name: 'dark-1440', colorScheme: 'dark', width: 1440, height: 900 },
  { name: '390', colorScheme: 'light', width: 390, height: 844 },
];

const adminName = 'owner';
const adminPassword = 'correct horse battery staple';
const apiBase = `${origin}/admin/api/v1`;

function publicJwk(): string {
  return JSON.stringify(generateKeyPairSync('ed25519').publicKey.export({ format: 'jwk' }));
}

type Seeded = { api: APIRequestContext };

// 화면에 보여 줄 데이터를 API로 채운다(호스트·키·소프트웨어·네트워크·관리자).
async function seed(code: string): Promise<Seeded> {
  const api = await request.newContext({ extraHTTPHeaders: { Origin: origin } });
  const check = async (response: Awaited<ReturnType<APIRequestContext['post']>>, what: string) => {
    if (!response.ok()) throw new Error(`${what}: ${response.status()} ${await response.text()}`);
    return response;
  };
  await check(await api.post(`${apiBase}/setup`, { data: { code, name: adminName, password: adminPassword } }), 'setup');
  const login = await check(await api.post(`${apiBase}/login`, { data: { name: adminName, password: adminPassword } }), 'login');
  const csrf = ((await login.json()) as { csrfToken: string }).csrfToken;
  const headers = { 'X-CSRF-Token': csrf };
  const post = async (path: string, data: unknown, what: string) => check(await api.post(`${apiBase}${path}`, { data, headers }), what);
  const put = async (path: string, data: unknown, what: string) => check(await api.put(`${apiBase}${path}`, { data, headers }), what);

  await post('/hosts', { id: 'docs-site', name: 'Documentation site', origins: ['https://docs.example.com', 'https://help.example.com'], authorizeUrl: 'https://docs.example.com/sandbox/authorize', websocketUrl: 'wss://docs.example.com/sandbox/ws', keys: [{ kid: 'docs-2026', publicKey: publicJwk() }] }, 'host docs');
  await post('/hosts/docs-site/keys', { kid: 'docs-2027', publicKey: publicJwk() }, 'host docs key');
  await post('/hosts', { id: 'support-portal', name: 'Support portal', origins: ['https://support.example.org'], authorizeUrl: 'https://support.example.org/sandbox/authorize', websocketUrl: 'wss://support.example.org/sandbox/ws', keys: [{ kid: 'support-main', publicKey: publicJwk() }] }, 'host support');
  await post('/hosts', { id: 'training', name: 'Training platform', origins: ['https://learn.example.net'], authorizeUrl: 'https://learn.example.net/sandbox/authorize', websocketUrl: 'wss://learn.example.net/sandbox/ws', enabled: false }, 'host training');
  await post('/hosts', { id: 'partner-demo', name: 'Partner demo', origins: ['https://demo.partner.example'], authorizeUrl: 'https://demo.partner.example/sandbox/authorize', websocketUrl: 'wss://demo.partner.example/sandbox/ws', keys: [{ kid: 'demo-1', publicKey: publicJwk() }] }, 'host demo');
  await put('/software', { debian: ['ffmpeg', 'fonts-noto-cjk', 'libreoffice-writer'], pip: ['matplotlib', 'numpy', 'pandas'], npm: ['prettier', 'typescript'] }, 'software');
  await put('/network', {
    upstreamProxy: { url: 'http://egress-proxy.internal:3128', username: 'relay', password: 'a-long-proxy-password' },
    deniedCidrs: ['203.0.113.0/24', '198.51.100.17'],
    allowedPorts: [80, 443, 8080, 8443],
    maxConnectionsPerSession: 24,
    maxNewConnectionsPerSecond: 40,
  }, 'network');
  await post('/admins', { name: 'reviewer', password: 'another long password' }, 'admin reviewer');
  await post('/admins', { name: 'night-ops', password: 'yet another long password' }, 'admin night-ops');
  return { api };
}

// 찍기 전에 토스트가 사라지고 열고 닫는 애니메이션이 끝날 때까지 기다린다(끝없이 도는 스피너는 제외).
// 넓은 화면은 사이드바까지 페이지 높이를 채우게 화면 높이를 늘려 찍고, 좁은 화면은 전체 쪽을 그대로 찍는다.
async function shot(page: Page, scene: Scene & { name: string }, screen: string, file = scene.name, viewportOnly = false): Promise<void> {
  await expect(page.locator('[data-sonner-toast]')).toHaveCount(0, { timeout: 10_000 });
  const settle = () => page.evaluate(() => Promise.all(document.getAnimations()
    .filter((animation) => animation.effect?.getComputedTiming().iterations !== Infinity)
    .map((animation) => animation.finished.catch(() => undefined))).then(() => new Promise<void>((done) => requestAnimationFrame(() => requestAnimationFrame(() => done())))));
  await settle();
  await page.mouse.move(0, 0);
  const path = join(outDir!, `${screen}-${file}.png`);
  const viewport = page.viewportSize();
  const full = await page.evaluate(() => document.documentElement.scrollHeight);
  if (viewportOnly) {
    await page.screenshot({ path });
  } else if (viewport && viewport.width >= 768 && full > viewport.height) {
    await page.setViewportSize({ width: viewport.width, height: full });
    await settle();
    await page.screenshot({ path });
    await page.setViewportSize(viewport);
  } else {
    await page.screenshot({ path, fullPage: true });
  }
}

async function signIn(page: Page): Promise<void> {
  await page.locator('#admin-name').fill(adminName);
  await page.locator('#admin-password').fill(adminPassword);
  await page.locator('button[type=submit]').click();
  await expect(page.getByRole('heading', { level: 1, name: /^(Overview|개요)$/ })).toBeVisible();
}

test('capture every screen', async () => {
  if (!outDir) throw new Error('Set SANDBOXER_CAPTURE_DIR');
  await mkdir(outDir!, { recursive: true });
  process.env.SANDBOXER_FAKE_STEP_MS = '1600';
  const server = await startConsole({ builder: true, linkImageFrom: imageSource });
  try {
    // 첫 관리자를 만들기 전의 설정 화면
    for (const scene of scenes) {
      await openPage(scene, async (page, problems) => {
        await page.goto(`${origin}/`);
        await expect(page.getByRole('heading', { level: 1, name: 'Set up administrator' })).toBeVisible();
        await shot(page, scene, 'setup');
        await page.locator('#setup-code').fill('not-the-code');
        await page.locator('#admin-name').fill('owner');
        await page.locator('#admin-password').fill(adminPassword);
        await page.locator('button[type=submit]').click();
        await expect(page.getByRole('alert')).toBeVisible();
        await shot(page, scene, 'setup-error');
        expect(problems).toEqual([]);
      });
    }
    const seeded = await seed(await server.setupCode());
    await seeded.api.dispose();

    for (const scene of scenes) {
      await openPage(scene, async (page, problems) => {
        await page.goto(`${origin}/`);
        await expect(page.getByRole('heading', { level: 1, name: 'Sign in' })).toBeVisible();
        await shot(page, scene, 'login');
        await page.locator('#admin-name').fill(adminName);
        await page.locator('#admin-password').fill('wrong password here');
        await page.locator('button[type=submit]').click();
        await expect(page.getByRole('alert')).toBeVisible();
        await shot(page, scene, 'login-error');
        await signIn(page);

        await expect(page.getByRole('region', { name: 'Recent activity' })).toContainText('Signed in');
        await shot(page, scene, 'overview');

        await page.goto(`${origin}/hosts`);
        await expect(page.getByRole('table', { name: 'Hosts' })).toBeVisible();
        await shot(page, scene, 'hosts');
        await page.goto(`${origin}/hosts?q=portal`);
        await expect(page.getByRole('table', { name: 'Hosts' })).toContainText('Support portal');
        await shot(page, scene, 'hosts-search');

        await page.goto(`${origin}/hosts/docs-site`);
        await expect(page.getByRole('heading', { level: 1, name: 'Documentation site' })).toBeVisible();
        await shot(page, scene, 'host-detail');
        await page.locator('#host-name').fill('Documentation site (draft)');
        await shot(page, scene, 'host-detail-edited');
        await page.getByRole('button', { name: 'Delete', exact: true }).click();
        await expect(page.getByRole('alertdialog')).toBeVisible();
        await page.getByRole('alertdialog').getByRole('textbox').fill('Documentation site');
        await shot(page, scene, 'host-delete-confirm', scene.name, true);
        await page.keyboard.press('Escape');
        await expect(page.getByRole('alertdialog')).toBeHidden();

        await page.goto(`${origin}/hosts/new`);
        await expect(page.getByRole('heading', { level: 1, name: 'Add host' })).toBeVisible();
        await shot(page, scene, 'host-new');
        await page.locator('#host-id').fill('Bad ID');
        await page.locator('#host-name').fill('Example');
        await page.locator('#host-origins').fill('http://example.com');
        await page.locator('#host-origins').press('Enter');
        await page.getByRole('button', { name: 'Create host' }).click();
        await expect(page.getByText('Use lowercase letters, digits, and hyphens', { exact: false })).toBeVisible();
        await shot(page, scene, 'host-new-error');

        await page.goto(`${origin}/software`);
        await expect(page.getByRole('button', { name: 'Remove ffmpeg' })).toBeVisible();
        await shot(page, scene, 'software');

        await page.goto(`${origin}/network`);
        await expect(page.locator('#proxy-url')).toHaveValue('http://egress-proxy.internal:3128');
        await shot(page, scene, 'network');

        await page.goto(`${origin}/images`);
        await expect(page.getByRole('heading', { level: 1, name: 'Images' })).toBeVisible();
        await expect(page.getByRole('button', { name: 'Build image' })).toBeEnabled();
        await shot(page, scene, 'images');
        await page.getByRole('button', { name: 'Build image' }).click();
        await expect(page.getByText('Image build started.')).toBeVisible();
        // 앞선 빌드의 로그가 남아 있을 수 있으므로 끝났다는 줄이 없는 새 로그에서 세 번째 단계가 찍힐 때까지 기다린다.
        await expect(page.getByRole('textbox', { name: 'Build log' })).toHaveValue(/^(?![\s\S]*\ndone)[\s\S]*step 3 of 5/, { timeout: 15_000 });
        await shot(page, scene, 'images-building');
        await expect(page.getByText('Image build completed.')).toBeVisible({ timeout: 30_000 });
        await shot(page, scene, 'images-built');

        await page.goto(`${origin}/admins`);
        await expect(page.getByRole('table', { name: 'Administrators' })).toContainText('night-ops');
        await shot(page, scene, 'admins');
        await page.getByRole('button', { name: 'Add administrator' }).click();
        await expect(page.getByRole('dialog')).toBeVisible();
        await shot(page, scene, 'admin-add', scene.name, true);
        await page.keyboard.press('Escape');
        await expect(page.getByRole('dialog')).toBeHidden();
        await page.getByRole('button', { name: `Change password for ${adminName}` }).click();
        await expect(page.getByRole('dialog')).toBeVisible();
        await shot(page, scene, 'admin-password', scene.name, true);
        await page.keyboard.press('Escape');

        await page.goto(`${origin}/audit`);
        await expect(page.getByRole('table', { name: 'Audit log' })).toContainText('Software lists updated');
        await shot(page, scene, 'audit');
        await page.goto(`${origin}/audit?category=host.`);
        await expect(page.getByRole('table', { name: 'Audit log' })).toContainText('Host added');
        await shot(page, scene, 'audit-filtered');

        if (scene.width < 500) {
          await page.goto(`${origin}/`);
          await page.getByRole('button', { name: 'Toggle sidebar' }).click();
          await expect(page.getByRole('dialog').getByRole('link', { name: 'Audit log' })).toBeVisible();
          await page.waitForTimeout(600);
          await shot(page, scene, 'menu', scene.name, true);
        }
        expect(problems).toEqual([]);
      });
    }

    // 한국어 화면(라이트 1440)
    await openPage(scenes[0], async (page, problems) => {
      await page.goto(`${origin}/ko`);
      await expect(page.getByRole('heading', { level: 1, name: '로그인' })).toBeVisible();
      await shot(page, scenes[0], 'login', 'ko-light-1440');
      await page.locator('#admin-name').fill(adminName);
      await page.locator('#admin-password').fill(adminPassword);
      await page.locator('button[type=submit]').click();
      await expect(page.getByRole('heading', { level: 1, name: '개요' })).toBeVisible();
      await expect(page.getByText('최근 활동')).toBeVisible();
      await shot(page, scenes[0], 'overview', 'ko-light-1440');
      for (const [path, heading, screen] of [['/ko/hosts', '호스트', 'hosts'], ['/ko/hosts/docs-site', 'Documentation site', 'host-detail'], ['/ko/software', '소프트웨어', 'software'], ['/ko/network', '네트워크', 'network'], ['/ko/images', '이미지', 'images'], ['/ko/admins', '관리자', 'admins'], ['/ko/audit', '감사 로그', 'audit']] as const) {
        await page.goto(`${origin}${path}`);
        await expect(page.getByRole('heading', { level: 1, name: heading })).toBeVisible();
        await page.waitForLoadState('networkidle');
        await shot(page, scenes[0], screen, 'ko-light-1440');
      }
      expect(problems).toEqual([]);
    });
  } finally {
    await server.stop();
  }
});
