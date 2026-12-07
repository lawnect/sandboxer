import { expect, test } from '@playwright/test';
import type { Development } from '../../../examples/minimal-host/src/dev.ts';
import { openBrowser, openSandbox, signIn, startEnvironment, waitReady } from './session.ts';

let dev: Development;
test.beforeAll(async () => { dev = await startEnvironment('steal', { portBase: 18132 }); });
test.afterAll(async () => { await dev?.stop(); });

test('a window that does not answer is replaced after a few seconds, and it learns it lost the sandbox', async () => {
  const browser = await openBrowser();
  try {
    const hostPage = await browser.open();
    await signIn(hostPage, dev.host.url, 'alice');
    const first = await openSandbox(hostPage);
    await waitReady(first);
    const oldSession = dev.host.host.sessionForUser('user:alice')!;
    const closed: string[] = [];
    oldSession.on('closed', ({ reason }) => closed.push(reason));

    // 첫 창의 자바스크립트를 15초 동안 붙잡아 채널 요청에 답하지 못하게 한다(헤드리스에서는 CDP 정지가 잠금을 쥔 창에 먹지 않는다).
    void first.evaluate(() => { const end = Date.now() + 15_000; while (Date.now() < end); });

    const startedAt = Date.now();
    const second = await openSandbox(hostPage);
    await waitReady(second);
    const waited = Date.now() - startedAt;
    expect(waited, 'it waited for an answer before taking over').toBeGreaterThan(3500);
    await expect.poll(() => dev.host.host.sessionForUser('user:alice')?.id, { timeout: 30_000 }).not.toBe(oldSession.id);
    await expect.poll(() => closed.length, { timeout: 15_000 }).toBeGreaterThan(0);
    // 호스트가 앞 세션을 끝낸 이유도 먼저 일어난 쪽이다: 새 창이 준비되어 호스트가 넘겨받으면 superseded, 그 전에 붙잡혔던 첫 창이 깨어나
    // 잠금을 잃었다고 알리면 stolen. 새 창의 확인 단계·부팅 시간에 따라 순서가 바뀐다.
    expect(closed[0]).toMatch(/^(stolen|superseded)$/);
    // 새 창이 요청을 받는다.
    expect((await dev.host.host.sessionForUser('user:alice')!.exec({ shell: 'echo stolen-and-running' })).stdout.toString()).toBe('stolen-and-running\n');

    // 붙잡힌 시간이 끝나면 첫 창은 잠금을 잃었음을 알고 멈춘다. 쌓여 있던 넘김 요청은 오래돼서 받지 않는다.
    // 잠금을 잃은 것(stolen)과 호스트가 앞 세션을 끝낸 것(superseded) 가운데 먼저 알아챈 쪽이 이유가 된다. 보이는 문장은 같다.
    await expect(first.locator('section.host-panel')).toHaveAttribute('data-ended', /^(stolen|superseded)$/, { timeout: 30_000 });
    await expect(first.locator('section.host-panel')).toContainText('was opened in another window');
    await expect(first.getByRole('status').first()).toHaveText('Session ended');
    // 두 번째 창은 영향이 없다.
    await expect(second.locator('[data-host-bar]')).toBeVisible();
    expect((await dev.host.host.sessionForUser('user:alice')!.exec({ shell: 'echo still-running' })).stdout.toString()).toBe('still-running\n');
  } finally {
    await browser.close();
  }
});
