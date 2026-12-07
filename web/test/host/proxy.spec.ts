import { expect, test, type Request } from '@playwright/test';
import { readFile } from 'node:fs/promises';
import type { Development } from '../../../examples/minimal-host/src/dev.ts';
import { openBrowser, openSandbox, signIn, startEnvironment, waitReady } from './session.ts';

// 운영 모드(`sandboxer serve`)에서 호스트 서명 JWT가 프록시 세션이 되어 게스트가 실제로 부팅하고, 만료 전에 연장되고, 연장이 멈추면 Wisp가 끊긴다.
let dev: Development;
const GRANT_SECONDS = 20;
test.beforeAll(async () => {
  dev = await startEnvironment('serve', { portBase: 18136, mode: 'serve', host: { sdk: { proxyGrantTtlSeconds: GRANT_SECONDS } } });
});
test.afterAll(async () => { await dev?.stop(); });

const serverLog = async () => (await readFile(dev.logFile, 'utf8')).split('\n');

test('serve mode: the guest boots through a proxy session, the grant is extended before it ends, and Wisp is cut when extending stops', async () => {
  const browser = await openBrowser({}, [/Failed to load resource: the server responded with a status of 401/]);
  try {
    const posts: { status: number; at: number; body: string }[] = [];
    const dnsHeaders: { name: string; header: string | undefined; status: number }[] = [];
    browser.context.on('requestfinished', async (request: Request) => {
      const url = new URL(request.url());
      if (url.pathname === '/sessions' && request.method() === 'POST') {
        const response = await request.response();
        posts.push({ status: response?.status() ?? 0, at: Date.now(), body: request.postData() ?? '' });
      }
      if (url.pathname === '/dns') {
        const response = await request.response();
        dnsHeaders.push({ name: url.searchParams.get('name') ?? '', header: (await request.allHeaders())['x-sandboxer-session'], status: response?.status() ?? 0 });
      }
    });
    const hostPage = await browser.open();
    await signIn(hostPage, dev.host.url, 'alice');
    const sandbox = await openSandbox(hostPage);
    const wisp: string[] = [];
    sandbox.on('console', (m) => { if (m.text().includes('[net]')) wisp.push(m.text()); });
    await waitReady(sandbox);
    const session = dev.host.host.sessionForUser('user:alice')!;

    // 운영 서버에서 게스트가 부팅했고(Ready) 호스트 요청이 돈다.
    expect((await session.exec({ shell: 'echo booted-in-serve-mode' })).stdout.toString()).toBe('booted-in-serve-mode\n');
    expect(posts[0]?.status, 'the grant became a proxy session').toBe(201);
    expect(JSON.parse(posts[0].body)).toEqual({ token: expect.stringMatching(/^[\w-]+\.[\w-]+\.[\w-]+$/) });
    const opened = (await serverLog()).filter((line) => line.includes('proxy session opened'));
    expect(opened).toHaveLength(1);
    expect(opened.join('\n'), 'the session id never appears in the server log').not.toMatch(/[A-Za-z0-9_-]{22,}/);
    expect(wisp.some((line) => line.includes('wisp connected') && /\/wisp\/[A-Za-z0-9_-]{20,}\//.test(line)), 'Wisp URL carries the proxy session id').toBe(true);

    // 게스트의 이름 풀이가 프록시 세션 머리글을 달고 서버에 받아들여진다(없으면 운영 서버가 거절한다).
    await session.exec({ shell: 'getent hosts example.com || true' });
    await expect.poll(() => dnsHeaders.length, { timeout: 30_000 }).toBeGreaterThan(0);
    expect(dnsHeaders.every((d) => d.header && d.header.length >= 20), 'every guest DNS lookup carries the session header').toBe(true);
    expect(dnsHeaders.every((d) => d.status === 200), JSON.stringify(dnsHeaders)).toBe(true);

    // 처음 grant의 만료(20초)를 넘겨도 Wisp가 열려 있고, 그동안 연장이 일어난다.
    const firstAt = posts[0].at;
    await expect.poll(() => Date.now() - firstAt, { timeout: 60_000, intervals: [1000] }).toBeGreaterThan((GRANT_SECONDS + 6) * 1000);
    expect(posts.filter((p) => p.status === 200).length, 'the grant was extended').toBeGreaterThanOrEqual(1);
    expect(JSON.parse(posts[1].body).session, 'extensions name the same proxy session').toMatch(/^[\w-]{20,}$/);
    expect(wisp.some((line) => /wisp (closed|disconnected|error)/i.test(line)), 'Wisp is still connected after the first grant would have ended').toBe(false);
    expect((await serverLog()).some((line) => line.includes('proxy session closed')), 'the proxy session is still open').toBe(false);
    await expect(sandbox.locator('[data-badge="network"]')).toHaveCount(0);

    // 호스트가 연장을 멈추면 만료 때 서버가 Wisp를 끊고, 세션과 요청은 그대로다.
    session.proxyGrants = false;
    const stoppedAt = Date.now();
    await expect.poll(async () => (await serverLog()).some((line) => line.includes('proxy session closed') && line.includes('reason=expired')), { timeout: 60_000, intervals: [1000] }).toBe(true);
    expect(Date.now() - stoppedAt, 'it ended around the last grant\'s expiry').toBeLessThan((GRANT_SECONDS + 15) * 1000);
    await expect(sandbox.locator('[data-badge="network"]')).toContainText('Network disconnected', { timeout: 20_000 });
    expect((await session.exec({ shell: 'echo still-here-without-network' })).stdout.toString()).toBe('still-here-without-network\n');
    const closed = (await serverLog()).find((line) => line.includes('proxy session closed'))!;
    expect(closed).toMatch(/extensions=[1-9]/);
    expect(browser.problems).toEqual([]);
  } finally {
    await browser.close();
  }
});
