import { expect, test } from '@playwright/test';
import type { Development } from '../../../examples/minimal-host/src/dev.ts';
import { openBrowser, openSandbox, signIn, startEnvironment, waitReady } from './session.ts';

// 호스트가 연결 끊김을 기다려 주는 시간(여기서는 1초)보다 오래 끊기면, 돌아온 창은 세션이 끝났음을 알려 준다.
let dev: Development;
test.beforeAll(async () => { dev = await startEnvironment('resume', { portBase: 18137, host: { sdk: { resumeGraceSeconds: 1 } } }); });
test.afterAll(async () => { await dev?.stop(); });

test('a connection lost for longer than the host waits ends the session on screen', async () => {
  // 오프라인 동안 브라우저가 남기는 네트워크 오류 줄은 시험이 일부러 만든 것이다.
  const browser = await openBrowser({}, [/Failed to load resource/, /WebSocket connection to .* failed/]);
  try {
    const hostPage = await browser.open();
    await signIn(hostPage, dev.host.url, 'alice');
    const sandbox = await openSandbox(hostPage);
    await waitReady(sandbox);
    const session = dev.host.host.sessionForUser('user:alice')!;
    const closed: string[] = [];
    session.on('closed', ({ reason }) => closed.push(reason));

    // 샌드박스 창만 오프라인으로 만든 채 호스트가 연결을 끊게 한다.
    await browser.context.setOffline(true);
    session.dropConnection();
    await expect(sandbox.locator('[data-badge="reconnecting"]')).toContainText('Reconnecting', { timeout: 15_000 });
    await expect.poll(() => closed, { timeout: 15_000 }).toEqual(['connection_lost']);

    // 네트워크가 돌아오면 다시 붙으려 하지만 호스트는 이 세션을 알지 못한다.
    await browser.context.setOffline(false);
    const panel = sandbox.locator('section.host-panel');
    await expect(panel).toHaveAttribute('data-ended', 'invalid_resume', { timeout: 60_000 });
    await expect(panel).toContainText('no longer recognized by the host');
    await expect(sandbox.getByRole('status').first()).toHaveText('Session ended');
    await expect(sandbox.locator('[data-badge="reconnecting"]')).toHaveCount(0);
    // 다시 열 수 있다.
    await expect(panel.locator('[data-action="reopen"]')).toBeVisible();
    expect(dev.host.host.sessions().filter((s) => !s.isClosed)).toHaveLength(0);
  } finally {
    await browser.close();
  }
});
