import { expect, test, type Page } from '@playwright/test';
import { WebSocket } from 'ws';
import type { Development } from '../../../examples/minimal-host/src/dev.ts';
import { confirmRequest, openBrowser, openSandbox, signIn, startEnvironment, waitReady, type Browser } from './session.ts';

// 한 번 부팅한 샌드박스 하나로 호스트 흐름의 여러 장면을 차례로 본다(앞 시험이 만든 상태를 뒤 시험이 이어 쓴다).
test.describe.configure({ mode: 'serial' });

let dev: Development;
let browser: Browser;
let hostPage: Page;
let sandbox: Page;
// 샌드박스 창이 호스트와 주고받은 메시지(시험이 토큰 교체와 요청 시작 순서를 본다).
const received: { t: string; resumeToken?: string; sessionId?: string }[] = [];
const started: number[] = [];
// 게스트 에이전트가 명령을 시작하며 남긴 줄: 요청 번호는 페이지가 에이전트로 보낸 순서대로 매겨진다.
const guestStarts: { request: number; word: string }[] = [];

const alice = () => {
  const session = dev.host.host.sessionForUser('user:alice');
  if (!session) throw Error('alice has no sandbox');
  return session;
};

test.beforeAll(async () => {
  dev = await startEnvironment('flow', { portBase: 18120, rebuild: true });
  browser = await openBrowser();
  hostPage = await browser.open();
  await signIn(hostPage, dev.host.url, 'alice');
  sandbox = await openSandbox(hostPage);
  sandbox.on('websocket', (socket) => {
    if (!socket.url().includes('/sandbox/ws')) return;
    socket.on('framereceived', ({ payload }) => received.push(JSON.parse(String(payload))));
  });
  sandbox.on('console', (message) => {
    const found = /Host host request started \{"id":(\d+)/.exec(message.text());
    if (found) started.push(Number(found[1]));
    const guest = /request (\d+): exec pid \d+ as agent: \/bin\/sh -c echo (one|two|three)\b/.exec(message.text());
    if (guest) guestStarts.push({ request: Number(guest[1]), word: guest[2] });
  });
  await waitReady(sandbox);
});
test.afterAll(async () => {
  await browser?.close();
  await dev?.stop();
});

test('login, open, boot, and the host console runs commands, lists files and drives the browser', async () => {
  expect(await sandbox.evaluate(() => crossOriginIsolated)).toBe(true);
  await expect(sandbox.locator('[data-host-label]')).toContainText('Example Host');
  await expect(sandbox.locator('[data-host-label]')).toContainText('alice');
  await expect(sandbox.locator('[data-badge="control"]')).toContainText('AI in control');
  // 이용자 화면은 상태만 보이고 콘솔이 없다. 에이전트 요청은 개발자 도구에서 보낸다.
  await expect(hostPage.locator('#sandbox-state')).toHaveAttribute('data-state', 'agent', { timeout: 20_000 });
  await expect(hostPage.locator('#sandbox-state')).toContainText('AI active');
  await expect(hostPage.locator('#command')).toHaveCount(0);
  await hostPage.goto(dev.host.url + '/developer');
  await expect(hostPage.locator('#sandbox-state')).toHaveAttribute('data-state', 'agent', { timeout: 20_000 });

  await hostPage.locator('#command').fill('echo hello-from-guest; id -un');
  await hostPage.getByRole('button', { name: 'Run' }).click();
  await expect(hostPage.locator('#exec-out')).toContainText('hello-from-guest', { timeout: 60_000 });
  await expect(hostPage.locator('#exec-out')).toContainText('agent');
  await expect(hostPage.locator('#exec-out')).toHaveAttribute('data-exit', '0');

  await hostPage.getByRole('button', { name: 'List files' }).click();
  await expect(hostPage.locator('#files-out li').first()).toBeVisible({ timeout: 30_000 });

  await hostPage.locator('#address').fill('file:///opt/sandboxer/share/start.html');
  await hostPage.getByRole('button', { name: 'Open URL' }).click();
  await expect(hostPage.locator('#browser-out')).toContainText('start.html', { timeout: 60_000 });
  await hostPage.getByRole('button', { name: 'Take screenshot' }).click();
  await expect(hostPage.locator('#shot')).toBeVisible({ timeout: 60_000 });
  const size = await hostPage.locator('#shot').evaluate((img: HTMLImageElement) => ({ w: img.naturalWidth, h: img.naturalHeight }));
  expect(size.w).toBeGreaterThan(100);
});

test('the user taking control holds agent requests, and giving control back runs them in order', async () => {
  const session = alice();
  await sandbox.locator('canvas').click({ position: { x: 200, y: 200 } });
  await expect(sandbox.locator('[data-host-bar]')).toHaveAttribute('data-control', 'user');
  await expect(sandbox.locator('[data-badge="control"]')).toContainText('You have control');
  await expect.poll(() => session.control).toBe('user');
  await expect(hostPage.locator('#sandbox-state')).toHaveAttribute('data-state', 'user', { timeout: 10_000 });

  // 화면 찍기와 읽기도 붙잡힌다. 순서를 보려고 파일에 이어 쓴다.
  const before = started.length;
  const ids: Promise<unknown>[] = [
    session.exec({ shell: 'echo one >> /tmp/order.txt' }),
    session.browser.screenshot(),
    session.exec({ shell: 'echo two >> /tmp/order.txt' }),
    session.browser.read(),
    session.exec({ shell: 'echo three >> /tmp/order.txt' }),
  ];
  await expect(sandbox.locator('[data-held]')).toContainText('5 queued', { timeout: 10_000 });
  await sandbox.waitForTimeout(1500);
  expect(started.length, 'no request may start while the user has control').toBe(before);
  expect(await sandbox.evaluate(() => (window as unknown as { x?: number }).x)).toBeUndefined();

  await sandbox.getByRole('button', { name: 'Return to AI' }).click();
  await expect(sandbox.locator('[data-host-bar]')).toHaveAttribute('data-control', 'agent');
  await expect.poll(() => session.control).toBe('agent');
  await Promise.all(ids);
  const run = started.slice(before);
  expect(run).toHaveLength(5);
  expect(run, 'requests are sent to the guest in the order they arrived').toEqual([...run].sort((a, b) => a - b));
  const order = ['one', 'two', 'three'].map((word) => guestStarts.find((g) => g.word === word)?.request);
  expect(order.every((n) => typeof n === 'number'), 'the guest log shows all three commands').toBe(true);
  expect(order, 'the guest received them in arrival order').toEqual([...order].sort((a, b) => a! - b!));
  // 게스트 에이전트는 요청을 서로 겹쳐 실행하므로 파일에 쓰인 순서까지는 약속하지 않는다. 약속은 위의 "도착한 순서대로 에이전트에 보낸다"이다.
  // 세 줄이 다 쓰였는지는 다섯 요청이 모두 끝난 뒤 따로 읽어 본다(마지막 명령 안에서 읽으면 겹쳐 도는 "two"보다 먼저 읽을 수 있다).
  const written = await session.exec({ shell: 'cat /tmp/order.txt' });
  expect(written.stdout.toString().trim().split('\n').sort()).toEqual(['one', 'three', 'two']);
  await expect(sandbox.locator('[data-held]')).toHaveCount(0);
});

test('a dropped connection resumes with a rotated token, and a used token is refused', async () => {
  const session = alice();
  const id = session.id;
  const first = received.find((m) => m.t === 'welcome')!.resumeToken!;
  expect(first).toBeTruthy();
  session.dropConnection();
  await expect.poll(() => session.connected, { timeout: 30_000 }).toBe(true);
  expect(alice().id, 'the same session continues').toBe(id);
  await expect(sandbox.locator('[data-badge="reconnecting"]')).toHaveCount(0, { timeout: 10_000 });
  const resumed = received.filter((m) => m.t === 'resumed');
  expect(resumed.length).toBeGreaterThanOrEqual(1);
  expect(resumed.at(-1)!.resumeToken).not.toBe(first);
  // 다시 붙은 뒤에도 요청이 돈다.
  const out = await session.exec({ shell: 'echo after-resume' });
  expect(out.stdout.toString()).toBe('after-resume\n');

  // 이미 쓴 토큰으로 다른 곳에서 붙으려 하면 거절된다.
  const reply = await new Promise<{ t: string; reason?: string }>((resolve, reject) => {
    const ws = new WebSocket(dev.host.url.replace(/^http/, 'ws') + '/sandbox/ws', { headers: { origin: dev.sandboxUrl } });
    ws.on('open', () => ws.send(JSON.stringify({ t: 'resume', protocolVersion: 1, resumeToken: first })));
    ws.on('message', (data) => { resolve(JSON.parse(String(data))); ws.close(); });
    ws.on('error', reject);
  });
  expect(reply).toEqual({ t: 'reject', reason: 'invalid_resume' });
  expect(session.connected, 'the refused attempt must not disturb the real connection').toBe(true);
});

test('hidden and frozen windows are reported to the host and shown in the top bar', async () => {
  // 헤드리스 Chromium에서는 창을 실제로 가리거나 정지시킬 수 없다(CDP 정지는 잠금을 쥔 창에 먹지 않는다). 브라우저가 보내는 것과 같은 문서 이벤트를 일으켜 본다.
  const session = alice();
  await sandbox.evaluate(() => {
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'hidden' });
    document.dispatchEvent(new Event('visibilitychange'));
  });
  await expect.poll(() => session.visibility).toBe('hidden');
  await expect(sandbox.locator('[data-badge="visibility"]')).toContainText('Tab hidden');
  await sandbox.evaluate(() => document.dispatchEvent(new Event('freeze')));
  await expect.poll(() => session.visibility).toBe('frozen');
  await expect(sandbox.locator('[data-badge="visibility"]')).toContainText('Paused by browser');
  await sandbox.evaluate(() => {
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'visible' });
    document.dispatchEvent(new Event('resume'));
  });
  await expect.poll(() => session.visibility).toBe('visible');
  await expect(sandbox.locator('[data-badge="visibility"]')).toHaveCount(0);
});

test('a second launch for the same user is handed to the open window and the new window closes', async () => {
  const oldSession = alice();
  const closedReasons: string[] = [];
  oldSession.on('closed', ({ reason }) => closedReasons.push(reason));
  const newWindowLogs: string[] = [];
  // 앞 시험이 개발자 도구에 있으므로 시작 단추가 있는 이용자 화면으로 돌아간다.
  await hostPage.goto(dev.host.url);
  await expect(hostPage.locator('#sandbox-state')).toHaveAttribute('data-state', 'agent', { timeout: 20_000 });
  const [popup] = await Promise.all([hostPage.waitForEvent('popup'), hostPage.getByRole('button', { name: 'Start sandbox' }).click()]);
  popup.on('console', (m) => newWindowLogs.push(m.text()));
  await confirmRequest(popup);
  await popup.waitForEvent('close', { timeout: 60_000 });
  await expect.poll(() => alice().id, { timeout: 30_000 }).not.toBe(oldSession.id);
  expect(alice().connected).toBe(true);
  await expect.poll(() => closedReasons.length, { timeout: 15_000 }).toBeGreaterThan(0);
  expect(closedReasons[0]).toBe('superseded');
  expect(newWindowLogs.filter((line) => line.includes('Guest resources')), 'the new window must not boot another guest').toEqual([]);
  // 첫 창이 새 세션으로 이어 가고 요청이 돈다.
  await expect(sandbox.locator('[data-host-bar]')).toBeVisible();
  const out = await alice().exec({ shell: 'echo after-handover' });
  expect(out.stdout.toString()).toBe('after-handover\n');
  expect(browser.problems).toEqual([]);
});
