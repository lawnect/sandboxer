import { expect, test, type Page } from '@playwright/test';
import type { Development } from '../../../examples/minimal-host/src/dev.ts';
import { confirmRequest, openBrowser, openSandbox, signIn, startEnvironment, type Browser } from './session.ts';

// 남의 code나 어긋난 state를 실은 링크, 모르는 호스트, 잘못된 조각: 호스트에 말을 걸기 전에 또는 호스트가 거절해서 막힌다.
let dev: Development;
let browser: Browser;
test.beforeAll(async () => {
  dev = await startEnvironment('links', { portBase: 18124 });
  // 시험이 일부러 만든 거절은 브라우저가 콘솔 오류로 남기고, 페이지도 실패 이유를 한 줄로 남긴다(둘 다 허용하고 이유 줄은 아래에서 따로 본다).
  browser = await openBrowser({}, [/Failed to load resource: the server responded with a status of (401|404)/, /^Host launch failed /]);
});
test.afterAll(async () => {
  await browser?.close();
  await dev?.stop();
});

const hostSockets = (page: Page) => {
  const sockets: string[] = [];
  page.on('websocket', (socket) => { if (socket.url().includes('/sandbox/ws')) sockets.push(socket.url()); });
  return sockets;
};
const panel = (page: Page) => page.locator('section.host-panel');
const bobsReturn = (state: string) =>
  dev.host.host.authorize({ user: { id: 'user:bob', displayName: 'bob' }, state, redirect: dev.sandboxUrl + '/' });
const stateOf = (url: string) => new URLSearchParams(new URL(url).hash.slice(1)).get('state')!;

test('a new window asks which host is requesting before anything goes to the host; cancel stops there and a confirmed window is not asked again', async () => {
  const page = await browser.open();
  const sockets = hostSockets(page);
  let authorizeCalls = 0;
  await page.route(dev.host.url + '/sandbox/authorize*', (route) => { authorizeCalls += 1; return route.continue(); });
  await page.goto(dev.sandboxUrl + '/#host=example-host');
  const request = page.locator('[data-host-request]');
  await expect(request).toContainText('Example Host is requesting access to your sandbox');
  await expect(page.getByRole('status').first()).toHaveText('Awaiting confirmation');
  await expect(page.locator('[data-host-bar]')).toHaveCount(0);
  await page.waitForTimeout(500);
  expect(authorizeCalls, 'nothing goes to the host before the user confirms').toBe(0);

  // 취소: 시험이 연 창은 스크립트가 연 창이 아니어서 닫히지 않는다. 끝난 안내와 [다시 열기]가 남는다.
  await page.locator('[data-action="cancel"]').click();
  await expect(panel(page)).toHaveAttribute('data-ended', 'declined');
  await expect(panel(page)).toContainText('You cancelled the request');
  await expect(page.locator('[data-host-bar]')).toHaveCount(0);
  expect(authorizeCalls).toBe(0);
  expect(sockets).toEqual([]);

  // 다시 열기는 다시 묻는다. 확인하면 로그인 왕복으로 간다(로그인하지 않은 창이라 호스트의 로그인 화면에 닿는다).
  await page.getByRole('button', { name: 'Reopen' }).click();
  await confirmRequest(page);
  await expect.poll(() => authorizeCalls).toBe(1);
  await expect(page.locator('#username')).toBeVisible();
  // 같은 창에서 다시 들어오면 묻지 않고 곧바로 로그인 왕복으로 간다.
  await page.goto(dev.sandboxUrl + '/#host=example-host');
  await expect.poll(() => authorizeCalls).toBe(2);
  await expect(page.locator('#username')).toBeVisible();
  await page.close();
});

test('another user\'s code in a link this window never started is refused without contacting the host', async () => {
  const page = await browser.open();
  const sockets = hostSockets(page);
  const logs: string[] = [];
  page.on('console', (message) => logs.push(message.text()));
  await page.goto(bobsReturn('S'.repeat(32)));
  await expect(panel(page)).toHaveAttribute('data-ended', 'state_mismatch');
  await expect(panel(page)).toContainText('state did not match this window');
  await expect(page.getByRole('status').first()).toHaveText('Session ended');
  expect(new URL(page.url()).hash, 'the code and the state are gone from the address').toBe('#host=example-host');
  expect(sockets, 'the page never opened a connection to the host').toEqual([]);
  expect(dev.host.host.sessions()).toHaveLength(0);
  expect(logs, 'the real reason is logged').toContain('Host launch failed state_mismatch');
  expect(logs.join('\n'), 'the code never reaches the log').not.toMatch(/code=/);
  await page.close();
});

test('a window that started a launch refuses a return that carries another state', async () => {
  const page = await browser.open();
  const sockets = hostSockets(page);
  const planted = bobsReturn('P'.repeat(32));
  await page.route(dev.host.url + '/sandbox/authorize*', (route) => {
    const redirect = new URL(route.request().url()).searchParams.get('redirect')!;
    // 호스트 대신 공격자가 답한다: 자기 code와 다른 state.
    return route.fulfill({ status: 302, headers: { Location: planted.replace(dev.sandboxUrl + '/', redirect) } });
  });
  await page.goto(dev.sandboxUrl + '/#host=example-host');
  await confirmRequest(page);
  await expect(panel(page)).toHaveAttribute('data-ended', 'state_mismatch');
  expect(sockets).toEqual([]);
  expect(dev.host.host.sessions()).toHaveLength(0);
  await page.close();
});

test('the right state with a code the host never issued is refused by the host', async () => {
  const page = await browser.open();
  await page.route(dev.host.url + '/sandbox/authorize*', (route) => {
    const url = new URL(route.request().url());
    return route.fulfill({ status: 302, headers: { Location: url.searchParams.get('redirect') + '#host=example-host&code=' + 'z'.repeat(32) + '&state=' + url.searchParams.get('state') } });
  });
  await page.goto(dev.sandboxUrl + '/#host=example-host');
  await confirmRequest(page);
  await expect(panel(page)).toHaveAttribute('data-ended', 'invalid_code');
  await expect(panel(page)).toContainText('expired or was already used');
  expect(dev.host.host.sessions()).toHaveLength(0);
  await page.close();
});

test('a code works once: replaying the same return in a window that holds the right state is refused', async () => {
  const hostPage = await browser.open();
  await signIn(hostPage, dev.host.url, 'carol');
  let back = '';
  await browser.context.route(dev.host.url + '/sandbox/authorize*', async (route) => {
    const response = await route.fetch({ maxRedirects: 0 });
    back = response.headers().location ?? '';
    await route.fulfill({ response });
  });
  const sandbox = await openSandbox(hostPage);
  await expect(sandbox.locator('[data-host-bar]')).toBeVisible({ timeout: 60_000 });
  await sandbox.close();
  await browser.context.unroute(dev.host.url + '/sandbox/authorize*');
  expect(back).toContain('#host=example-host&code=');
  // 같은 state를 가진 창을 만들어 같은 code를 다시 내민다.
  const replay = await browser.open();
  // 샌드박스 창의 출처에만 심는다(호스트 화면에는 심지 않는다). 시험 포트를 옮겨도 맞도록 환경이 정한 주소에서 읽는다.
  await replay.addInitScript(([state, origin]) => {
    if (window.location.origin === origin) sessionStorage.setItem('sandboxer.launch', JSON.stringify({ hostId: 'example-host', state, at: Date.now() }));
  }, [stateOf(back), new URL(dev.sandboxUrl).origin]);
  await replay.goto(back);
  await expect(panel(replay)).toHaveAttribute('data-ended', 'invalid_code', { timeout: 30_000 });
  await replay.close();
  await hostPage.close();
});

test('a host this sandbox does not know, and malformed fragments, end with a clear message', async () => {
  const unknown = await browser.open();
  await unknown.goto(dev.sandboxUrl + '/#host=nobody-here');
  await expect(panel(unknown)).toHaveAttribute('data-ended', 'unknown_host');
  await expect(panel(unknown)).toContainText('is not registered or has been disabled');
  await unknown.close();
  for (const fragment of ['#host=UPPER', '#host=example-host&code=short&state=also-short', '#host=example-host&code=' + 'a'.repeat(32)]) {
    const page = await browser.open();
    await page.goto(dev.sandboxUrl + '/' + fragment);
    await expect(panel(page)).toHaveAttribute('data-ended', 'invalid_link');
    expect(new URL(page.url()).hash, 'nothing from the fragment stays in the address').toBe('');
    await page.close();
  }
  expect(browser.problems).toEqual([]);
});
