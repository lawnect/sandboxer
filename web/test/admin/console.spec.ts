import { generateKeyPairSync } from 'node:crypto';
import { writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import type { Page } from '@playwright/test';
import { expect, openPage, origin, test, type Console } from './fixture.ts';

const adminName = 'owner';
const adminPassword = 'correct horse battery staple';

const wide = { colorScheme: 'light', width: 1440, height: 900 } as const;

// 새 Ed25519 공개 키를 JWK 문자열로 만든다. 개인 키는 이 시험 밖으로 나가지 않는다.
function newPublicJwk(): string {
  const { publicKey } = generateKeyPairSync('ed25519');
  return JSON.stringify(publicKey.export({ format: 'jwk' }));
}

async function createFirstAdmin(page: Page, server: Console, prefix = ''): Promise<void> {
  await page.goto(`${origin}${prefix}/`);
  await page.locator('#setup-code').fill(await server.setupCode());
  await page.locator('#admin-name').fill(adminName);
  await page.locator('#admin-password').fill(adminPassword);
  await page.locator('button[type=submit]').click();
}

async function signIn(page: Page): Promise<void> {
  await page.locator('#admin-name').fill(adminName);
  await page.locator('#admin-password').fill(adminPassword);
  await page.locator('button[type=submit]').click();
}

async function addOrigin(page: Page, value: string): Promise<void> {
  const input = page.locator('#host-origins');
  await input.fill(value);
  await input.press('Enter');
}

test('setup code, first administrator, sign-in, host lifecycle with name confirmation', async ({ consoleServer }) => {
  await openPage(wide, async (page, problems) => {
    // 첫 화면은 설정 코드를 받는 관리자 만들기 화면이다.
    await page.goto(`${origin}/`);
    await expect(page.getByRole('heading', { level: 1, name: 'Set up administrator' })).toBeVisible();

    // 틀린 설정 코드는 사람이 읽는 문장으로 거절된다.
    await page.locator('#setup-code').fill('not-the-code');
    await page.locator('#admin-name').fill(adminName);
    await page.locator('#admin-password').fill(adminPassword);
    await page.locator('button[type=submit]').click();
    await expect(page.getByRole('alert')).toContainText('Invalid setup code');
    await expect(page.getByRole('alert')).not.toContainText('invalid_setup_code');

    // 올바른 설정 코드로 첫 관리자를 만들면 바로 로그인된다.
    await page.locator('#setup-code').fill(await consoleServer.setupCode());
    await page.locator('button[type=submit]').click();
    await expect(page.getByRole('heading', { level: 1, name: 'Overview' })).toBeVisible();

    // 설정 코드는 한 번만 쓸 수 있다: 로그아웃하면 로그인 화면이 나오고, 같은 코드로 다시 만들 수 없다.
    await page.getByRole('button', { name: 'Sign out' }).click();
    await expect(page.getByRole('heading', { level: 1, name: 'Sign in' })).toBeVisible();
    await expect(page.locator('#setup-code')).toHaveCount(0);

    // 틀린 암호는 거절하고, 맞는 암호로 로그인한다.
    await page.locator('#admin-name').fill(adminName);
    await page.locator('#admin-password').fill('wrong password here');
    await page.locator('button[type=submit]').click();
    await expect(page.getByRole('alert')).toContainText('Invalid username or password.');
    await signIn(page);
    await expect(page.getByRole('heading', { level: 1, name: 'Overview' })).toBeVisible();

    // 호스트 목록은 처음에 비어 있다.
    await page.getByRole('link', { name: 'Hosts', exact: true }).first().click();
    await expect(page.getByRole('heading', { level: 1, name: 'Hosts' })).toBeVisible();
    await expect(page.getByText('No hosts configured')).toBeVisible();

    // http 주소는 거절되고 입력한 값이 문장에 나온다.
    await page.getByRole('link', { name: 'Add host' }).click();
    await expect(page.getByRole('heading', { level: 1, name: 'Add host' })).toBeVisible();
    await page.locator('#host-id').fill('docs-site');
    await page.locator('#host-name').fill('Documentation site');
    await addOrigin(page, 'http://insecure.example');
    await page.getByRole('button', { name: 'Create host' }).click();
    await expect(page.getByText('Origin must start with https://.')).toBeVisible();

    // 시작 주소는 비워 둘 수 없고, 허용 주소 밖의 사이트와 알맞지 않은 스킴은 칸 아래에 사람이 읽는 문장으로 거절된다.
    await page.getByRole('button', { name: 'Remove http://insecure.example' }).click();
    await addOrigin(page, 'https://docs.example.com');
    await page.getByRole('button', { name: 'Create host' }).click();
    await expect(page.getByText('Authorize URL is required.')).toBeVisible();
    await page.locator('#host-authorize-url').fill('https://elsewhere.example.org/sandbox/authorize');
    await page.getByRole('button', { name: 'Create host' }).click();
    await expect(page.getByText('URL origin must match one of the allowed origins above.')).toBeVisible();
    await page.locator('#host-authorize-url').fill('https://docs.example.com/sandbox/authorize');
    await page.getByRole('button', { name: 'Create host' }).click();
    await expect(page.getByText('WebSocket URL is required.')).toBeVisible();
    await page.locator('#host-websocket-url').fill('https://docs.example.com/sandbox/ws');
    await page.getByRole('button', { name: 'Create host' }).click();
    await expect(page.getByText('WebSocket URL must start with wss://.')).toBeVisible();
    await expect(page.locator('[data-invalid]').filter({ has: page.locator('#host-websocket-url') })).toContainText('WebSocket URL must start with wss://.');

    // 올바른 주소와 키로 호스트를 만든다.
    await page.locator('#host-websocket-url').fill('wss://docs.example.com/sandbox/ws');
    await page.locator('#first-kid').fill('docs-2026');
    await page.locator('#first-key').fill(newPublicJwk());
    await page.getByRole('button', { name: 'Create host' }).click();
    await expect(page.getByRole('heading', { level: 1, name: 'Documentation site' })).toBeVisible();
    await expect(page.getByText('docs-2026', { exact: true })).toBeVisible();
    await expect(page).toHaveURL(`${origin}/hosts/docs-site`);
    await expect(page.locator('#host-authorize-url')).toHaveValue('https://docs.example.com/sandbox/authorize');
    await expect(page.locator('#host-websocket-url')).toHaveValue('wss://docs.example.com/sandbox/ws');

    // 키를 하나 더 붙이고, 개인 키처럼 보이는 입력은 거절된다.
    await page.locator('#new-key').fill('-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----');
    await page.getByRole('button', { name: 'Add key' }).click();
    await expect(page.getByRole('alert')).toContainText('Private keys are not allowed. Paste the public key only.');
    await page.locator('#new-kid').fill('docs-2027');
    await page.locator('#new-key').fill(newPublicJwk());
    await page.getByRole('button', { name: 'Add key' }).click();
    await expect(page.getByText('docs-2027', { exact: true })).toBeVisible();

    // 고친 값이 있을 때만 되돌리기·저장이 보인다.
    await expect(page.getByRole('button', { name: 'Save', exact: true })).toHaveCount(0);
    await page.locator('#host-name').fill('Docs site (renamed)');
    await expect(page.getByRole('button', { name: 'Save', exact: true })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Revert' })).toBeVisible();
    await page.getByRole('button', { name: 'Revert' }).click();
    await expect(page.locator('#host-name')).toHaveValue('Documentation site');
    await expect(page.getByRole('button', { name: 'Save', exact: true })).toHaveCount(0);

    // 연결 주소만 고쳐도 저장이 열리고, 저장하면 새 값이 남는다.
    await page.locator('#host-websocket-url').fill('wss://docs.example.com/v2/ws');
    await expect(page.getByRole('button', { name: 'Save', exact: true })).toBeVisible();
    await page.getByRole('button', { name: 'Revert' }).click();
    await expect(page.locator('#host-websocket-url')).toHaveValue('wss://docs.example.com/sandbox/ws');

    // 이름을 고쳐 저장하고 목록에서 확인한다.
    await page.locator('#host-name').fill('Docs site (renamed)');
    await page.locator('#host-websocket-url').fill('wss://docs.example.com/v2/ws');
    await page.getByRole('button', { name: 'Save', exact: true }).click();
    await expect(page.getByText('Host updated.')).toBeVisible();
    await expect(page.locator('#host-websocket-url')).toHaveValue('wss://docs.example.com/v2/ws');
    await expect(page.getByRole('heading', { level: 1, name: 'Docs site (renamed)' })).toBeVisible();
    await page.getByRole('link', { name: 'Hosts', exact: true }).first().click();
    await expect(page.getByRole('link', { name: 'Docs site (renamed)' })).toBeVisible();
    await expect(page.getByRole('table', { name: 'Hosts' })).toContainText('docs-site');

    // 삭제는 이름을 그대로 입력해야 진행된다.
    await page.getByRole('link', { name: 'Docs site (renamed)' }).click();
    await page.getByRole('button', { name: 'Delete', exact: true }).click();
    const confirm = page.getByRole('alertdialog');
    await expect(confirm).toBeVisible();
    const submit = confirm.getByRole('button', { name: 'Delete host' });
    await expect(submit).toBeDisabled();
    await confirm.getByRole('textbox').fill('Docs site');
    await expect(submit).toBeDisabled();
    await confirm.getByRole('textbox').fill('Docs site (renamed)');
    await expect(submit).toBeEnabled();
    await submit.click();
    await expect(page.getByText('Host deleted.')).toBeVisible();
    await expect(page.getByText('No hosts configured')).toBeVisible();

    expect(problems).toEqual([]);
  });
});

test('software and network settings are saved, applied, audited, and secrets stay hidden', async ({ consoleServer }) => {
  await openPage(wide, async (page, problems) => {
    const bodies: string[] = [];
    page.on('response', async (response) => {
      if (!response.url().includes('/admin/api/v1/')) return;
      try { bodies.push(await response.text()); } catch { /* 본문이 없는 응답이다. */ }
    });

    await createFirstAdmin(page, consoleServer);
    await expect(page.getByRole('heading', { level: 1, name: 'Overview' })).toBeVisible();

    // 소프트웨어: 잘못된 이름은 어느 패키지인지 알려 주며 거절된다.
    await page.getByRole('link', { name: 'Software', exact: true }).first().click();
    await expect(page.getByRole('heading', { level: 1, name: 'Software' })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Save', exact: true })).toHaveCount(0);
    await page.locator('#software-debian').fill('Not_A_Package!');
    await page.locator('#software-debian').press('Enter');
    await page.getByRole('button', { name: 'Save', exact: true }).click();
    await expect(page.getByRole('region', { name: /^Debian packages/ }).getByRole('alert')).toContainText('"Not_A_Package!" is not a valid package name.');
    await page.getByRole('button', { name: 'Remove Not_A_Package!' }).click();

    for (const [id, name] of [['debian', 'ffmpeg'], ['pip', 'numpy'], ['npm', 'typescript']] as const) {
      await page.locator(`#software-${id}`).fill(name);
      await page.locator(`#software-${id}`).press('Enter');
    }
    await page.getByRole('button', { name: 'Save', exact: true }).click();
    await expect(page.getByText('Software lists saved.')).toBeVisible();
    await page.reload();
    await expect(page.getByRole('button', { name: 'Remove ffmpeg' })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Remove numpy' })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Remove typescript' })).toBeVisible();

    // 네트워크: 상위 프록시와 암호, 허용 포트, 차단 범위, 제한을 저장한다.
    await page.getByRole('link', { name: 'Network', exact: true }).first().click();
    await expect(page.getByRole('heading', { level: 1, name: 'Network' })).toBeVisible();
    await page.locator('#use-proxy').click();
    await page.locator('#proxy-url').fill('proxy.example:3128');
    await page.locator('#proxy-user').fill('relay');
    await page.locator('#proxy-password').fill('proxy-secret-pw-12345');
    await page.getByRole('button', { name: 'Save', exact: true }).click();
    await expect(page.getByText('Enter a valid proxy URL without a path or credentials (e.g., http://proxy.example:3128).')).toBeVisible();
    await page.locator('#proxy-url').fill('http://proxy.example:3128');
    await page.locator('#allowed-ports').fill('8080');
    await page.locator('#allowed-ports').press('Enter');
    await page.locator('#denied-cidrs').fill('203.0.113.0/24');
    await page.locator('#denied-cidrs').press('Enter');
    await page.locator('#max-connections').fill('16');
    await page.locator('#max-rate').fill('20');
    await page.getByRole('button', { name: 'Save', exact: true }).click();
    await expect(page.getByText('Network settings saved and applied.')).toBeVisible();

    // 다시 열면 값은 남아 있고 암호는 저장됐다는 표시만 있다.
    await page.reload();
    await expect(page.locator('#proxy-url')).toHaveValue('http://proxy.example:3128');
    await expect(page.locator('#proxy-user')).toHaveValue('relay');
    await expect(page.locator('#proxy-password')).toHaveValue('');
    await expect(page.locator('#proxy-password')).toHaveAttribute('placeholder', 'Saved — leave blank to keep current password');
    await expect(page.getByRole('button', { name: 'Remove 8080' })).toBeVisible();
    await expect(page.locator('#max-connections')).toHaveValue('16');

    // 변경 기록에 두 번의 저장이 사람이 읽는 문장으로 남고, 비밀은 어디에도 없다.
    await page.getByRole('link', { name: 'Audit log', exact: true }).first().click();
    await expect(page.getByRole('heading', { level: 1, name: 'Audit log' })).toBeVisible();
    const table = page.getByRole('table', { name: 'Audit log' });
    await expect(table).toContainText('Software lists updated');
    await expect(table).toContainText('Network settings updated');
    await expect(table).toContainText('Initial administrator created');
    await page.getByLabel('Category').selectOption('network.');
    await expect(table).toContainText('Network settings updated');
    await expect(table).not.toContainText('Software lists updated');
    await page.getByLabel('Search audit log…').fill('ffmpeg');
    await page.getByLabel('Category').selectOption('');
    await expect(table).toContainText('Software lists updated');
    await expect(table).not.toContainText('Network settings updated');
    expect(await page.locator('body').innerText()).not.toContain('proxy-secret-pw-12345');
    expect(bodies.join('\n')).not.toContain('proxy-secret-pw-12345');

    // 로그아웃하면 로그인 화면으로 돌아가고, 관리 화면 주소로 다시 와도 로그인을 요구한다.
    await page.getByRole('button', { name: 'Sign out' }).click();
    await expect(page.getByRole('heading', { level: 1, name: 'Sign in' })).toBeVisible();
    await page.goto(`${origin}/network`);
    await expect(page.getByRole('heading', { level: 1, name: 'Sign in' })).toBeVisible();

    expect(problems).toEqual([]);
  });
});

test('Korean screens (/ko): setup, validation, navigation, language switch', async ({ consoleServer }) => {
  await openPage(wide, async (page, problems) => {
    await page.goto(`${origin}/ko`);
    await expect(page.getByRole('heading', { level: 1, name: '초기 관리자 설정' })).toBeVisible();
    await createFirstAdmin(page, consoleServer, '/ko');
    await expect(page.getByRole('heading', { level: 1, name: '개요' })).toBeVisible();
    await expect(page).toHaveURL(`${origin}/ko/`);
    await expect(page.locator('html')).toHaveAttribute('lang', 'ko');

    // 메뉴와 호스트 화면의 문구가 한국어이고, 주소는 /ko 아래에 머무른다.
    await page.getByRole('link', { name: '호스트', exact: true }).first().click();
    await expect(page).toHaveURL(`${origin}/ko/hosts`);
    await expect(page.getByRole('heading', { level: 1, name: '호스트' })).toBeVisible();
    await expect(page.getByText('등록된 호스트가 없습니다')).toBeVisible();
    await page.getByRole('link', { name: '호스트 추가' }).click();
    await page.locator('#host-id').fill('docs-site');
    await page.locator('#host-name').fill('문서 사이트');
    await addOrigin(page, 'http://insecure.example');
    await page.getByRole('button', { name: '호스트 생성' }).click();
    await expect(page.getByText('http://insecure.example: 출처는 https://로 시작해야 합니다.')).toBeVisible();
    await page.getByRole('button', { name: 'http://insecure.example 삭제' }).click();
    await addOrigin(page, 'https://docs.example.com');
    await page.getByRole('button', { name: '호스트 생성' }).click();
    await expect(page.getByText('인증 URL을 입력해 주세요.')).toBeVisible();
    await page.locator('#host-authorize-url').fill('https://docs.example.com/sandbox/authorize');
    await page.locator('#host-websocket-url').fill('ws://docs.example.com/sandbox/ws');
    await page.getByRole('button', { name: '호스트 생성' }).click();
    await expect(page.getByText('WebSocket URL은 wss://로 시작해야 합니다.')).toBeVisible();
    await page.locator('#host-websocket-url').fill('wss://docs.example.com/sandbox/ws');
    await page.getByRole('button', { name: '호스트 생성' }).click();
    await expect(page.getByRole('heading', { level: 1, name: '문서 사이트' })).toBeVisible();
    await expect(page.getByText('호스트가 생성되었습니다.')).toBeVisible();

    // 감사 로그도 한국어 문장으로 나온다.
    await page.getByRole('link', { name: '감사 로그', exact: true }).first().click();
    const table = page.getByRole('table', { name: '감사 로그' });
    await expect(table).toContainText('호스트 추가');
    await expect(table).toContainText('초기 관리자 생성');

    // 언어 전환은 같은 화면의 영어 주소로 옮긴다.
    await page.getByRole('link', { name: 'Switch to English' }).click();
    await expect(page).toHaveURL(`${origin}/audit`);
    await expect(page.getByRole('heading', { level: 1, name: 'Audit log' })).toBeVisible();

    await page.getByRole('button', { name: 'Sign out' }).click();
    await expect(page.getByRole('heading', { level: 1, name: 'Sign in' })).toBeVisible();
    expect(problems).toEqual([]);
  });
});

test('administrators: add, change a password, delete, and the protections on the last and own account', async ({ consoleServer }) => {
  await openPage(wide, async (page, problems) => {
    await createFirstAdmin(page, consoleServer);
    await page.getByRole('link', { name: 'Administrators', exact: true }).first().click();
    await expect(page.getByRole('heading', { level: 1, name: 'Administrators' })).toBeVisible();
    // 내 계정에는 삭제 단추가 없다.
    await expect(page.getByRole('button', { name: `Delete ${adminName}` })).toHaveCount(0);

    await page.getByRole('button', { name: 'Add administrator' }).click();
    const dialog = page.getByRole('dialog');
    await dialog.locator('#add-admin-name').fill('helper');
    await dialog.locator('#add-admin-password').fill('short');
    await dialog.getByRole('button', { name: 'Add administrator' }).click();
    // 12자 미만은 브라우저 검사에 걸려 서버로 가지 않는다.
    await expect(dialog.locator('#add-admin-password')).toHaveAttribute('minlength', '12');
    await dialog.locator('#add-admin-password').fill('a long enough password');
    await dialog.getByRole('button', { name: 'Add administrator' }).click();
    await expect(page.getByText('Administrator added.')).toBeVisible();
    await expect(dialog).toBeHidden();
    await expect(page.getByRole('table', { name: 'Administrators' })).toContainText('helper');

    // 같은 이름은 다시 만들 수 없다.
    await page.getByRole('button', { name: 'Add administrator' }).click();
    await dialog.locator('#add-admin-name').fill('helper');
    await dialog.locator('#add-admin-password').fill('a long enough password');
    await dialog.getByRole('button', { name: 'Add administrator' }).click();
    await expect(dialog.getByRole('alert')).toContainText('An administrator with this username already exists.');
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    await expect(dialog).toBeHidden();

    // 내 암호를 바꿀 때는 현재 암호가 필요하다.
    await page.getByRole('button', { name: `Change password for ${adminName}` }).click();
    await dialog.locator('#current-password').fill('not my password at all');
    await dialog.locator('#new-password').fill('another long password');
    await dialog.getByRole('button', { name: 'Update password' }).click();
    await expect(dialog.getByText('Current password is incorrect.')).toBeVisible();
    await dialog.locator('#current-password').fill(adminPassword);
    await dialog.getByRole('button', { name: 'Update password' }).click();
    await expect(page.getByText('Password updated.')).toBeVisible();
    await expect(dialog).toBeHidden();

    // 다른 관리자는 이름을 입력해 삭제한다. 앞 단추의 말풍선이 위 줄을 덮고 있을 수 있어 먼저 닫는다.
    await page.keyboard.press('Escape');
    await page.getByRole('button', { name: 'Delete helper' }).click();
    const confirm = page.getByRole('alertdialog');
    await confirm.getByRole('textbox').fill('helper');
    await confirm.getByRole('button', { name: 'Delete administrator' }).click();
    await expect(page.getByText('Administrator deleted.')).toBeVisible();
    await expect(page.getByRole('table', { name: 'Administrators' })).not.toContainText('helper');

    expect(problems).toEqual([]);
  });
});

test('image build from the console: progress and log, one at a time, success and failure', async ({ builderServer }) => {
  await openPage(wide, async (page, problems) => {
    await createFirstAdmin(page, builderServer);
    await page.getByRole('link', { name: 'Images', exact: true }).first().click();
    await expect(page.getByRole('heading', { level: 1, name: 'Images' })).toBeVisible();
    await expect(page.getByText('No images built yet')).toBeVisible();

    // 빌드가 도는 동안 단추는 막히고, 로그가 줄 단위로 늘어난다.
    await page.getByRole('button', { name: 'Build image' }).click();
    await expect(page.getByRole('button', { name: 'Building…' })).toBeDisabled();
    const log = page.getByRole('textbox', { name: 'Build log' });
    await expect(log).toHaveValue(/step 2 of 5/);
    await expect(page.getByText('Image build completed.')).toBeVisible({ timeout: 20_000 });
    const history = page.getByRole('table', { name: 'Build history' });
    await expect(history).toContainText('Succeeded');
    await expect(page.getByRole('button', { name: 'Build image' })).toBeEnabled();

    // 실패한 빌드는 결과와 로그의 마지막 줄로 이유가 남는다.
    await writeFile(join(builderServer.workDir, 'fake-tools', 'fail'), '');
    await page.getByRole('button', { name: 'Build image' }).click();
    await expect(page.getByText('Image build failed. Check the build log for details.')).toBeVisible({ timeout: 20_000 });
    await expect(history).toContainText('Failed');
    await expect(log).toHaveValue(/the package mirror could not be reached/);

    // 감사 로그에 시작과 끝이 남는다.
    await page.getByRole('link', { name: 'Audit log', exact: true }).first().click();
    const table = page.getByRole('table', { name: 'Audit log' });
    await expect(table).toContainText('Image build started');
    await expect(table).toContainText('Image build completed');
    await expect(table).toContainText('Image build failed');

    expect(problems).toEqual([]);
  });
});

test('SSO settings on administrators page: validation, secret hiding, audit, and login error notice', async ({ consoleServer }) => {
  await openPage(wide, async (page, problems) => {
    const bodies: string[] = [];
    page.on('response', async (response) => {
      if (!response.url().includes('/admin/api/v1/')) return;
      try { bodies.push(await response.text()); } catch { /* 본문이 없는 응답이다. */ }
    });

    await createFirstAdmin(page, consoleServer);
    await page.getByRole('link', { name: 'Administrators', exact: true }).first().click();
    const ssoCard = page.getByRole('region', { name: /^SSO/ });
    await expect(ssoCard).toBeVisible();

    // 잘못된 http 발급자로 연결 테스트하면 입력칸 아래에 안내가 나온다.
    await ssoCard.locator('#sso-issuer').fill('http://idp.example.com');
    await ssoCard.getByRole('button', { name: 'Test' }).click();
    await expect(ssoCard.getByText('Enter an https:// URL.')).toBeVisible();

    // 허용 사용자/그룹 없이 활성화 저장을 누르면 거절된다.
    await ssoCard.locator('#sso-enabled').click();
    await ssoCard.locator('#sso-issuer').fill('https://idp.example.com');
    await ssoCard.locator('#sso-client-id').fill('sandboxer-console');
    await ssoCard.getByRole('button', { name: 'Save' }).click();
    await expect(ssoCard.getByRole('alert')).toContainText('Turning SSO on requires an https:// issuer URL');

    // 허용 사용자와 시크릿을 채워 저장하면 새로고침 뒤에도 남고, 시크릿 원문은 응답에 없다.
    await ssoCard.locator('#sso-label').fill('Corp IdP');
    await ssoCard.locator('#sso-client-secret').fill('oidc-top-secret-5678');
    await ssoCard.locator('#sso-users').fill('alice@example.com');
    await ssoCard.locator('#sso-users').press('Enter');
    await ssoCard.locator('#sso-groups').fill('sandboxer-admins');
    await ssoCard.locator('#sso-groups').press('Enter');
    await ssoCard.getByRole('button', { name: 'Save' }).click();
    await expect(page.getByText('SSO settings saved.')).toBeVisible();

    await page.reload();
    await expect(ssoCard.locator('#sso-issuer')).toHaveValue('https://idp.example.com');
    await expect(ssoCard.locator('#sso-client-secret')).toHaveValue('');
    await expect(ssoCard.locator('#sso-client-secret')).toHaveAttribute('placeholder', /…5678/);
    await expect(ssoCard.getByRole('button', { name: 'Remove alice@example.com' })).toBeVisible();
    await expect(ssoCard.getByRole('button', { name: 'Remove sandboxer-admins' })).toBeVisible();
    expect(bodies.join('\n')).not.toContain('oidc-top-secret-5678');

    // 감사 로그에 기록된다.
    await page.getByRole('link', { name: 'Audit log', exact: true }).first().click();
    await expect(page.getByRole('table', { name: 'Audit log' })).toContainText('SSO settings updated');

    // 로그아웃 후 ?sso_error= 쿼리는 사람 말로 보여 주고 주소에서 지운다.
    await page.getByRole('button', { name: 'Sign out' }).click();
    await expect(page.getByRole('heading', { level: 1, name: 'Sign in' })).toBeVisible();
    await page.goto(`${origin}/?sso_error=not_allowed`);
    await expect(page.getByRole('alert')).toContainText('This account is not allowed to sign in.');
    await expect(page).toHaveURL(`${origin}/`);

    expect(problems).toEqual([]);
  });
});
