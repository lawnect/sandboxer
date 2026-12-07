import { expect, test } from '@playwright/test';
import { mkdir } from 'node:fs/promises';
import { join } from 'node:path';
import type { Development } from '../../../examples/minimal-host/src/dev.ts';
import { openBrowser, openSandbox, signIn, startEnvironment, waitReady, type Scene } from './session.ts';

// 화면 캡처. CAPTURE_DIR에 장면마다 상단 막대(AI 제어·이용자 제어)와 최소 호스트 화면을 저장한다.
const outDir = process.env.CAPTURE_DIR || process.env.SANDBOXER_CAPTURE_DIR;
const scenes: (Scene & { name: string })[] = [
  { name: 'light-1440', colorScheme: 'light', width: 1440, height: 900 },
  { name: 'dark-1440', colorScheme: 'dark', width: 1440, height: 900 },
  { name: '390', colorScheme: 'light', width: 390, height: 844 },
];

let dev: Development;
test.beforeAll(async () => {
  if (!outDir) throw Error('Set CAPTURE_DIR');
  await mkdir(outDir, { recursive: true });
  dev = await startEnvironment('capture', { portBase: 18120, host: { sdk: { proxyGrantTtlSeconds: 600 } } });
});
test.afterAll(async () => { await dev?.stop(); });

for (const scene of scenes) {
  test(`host top bar and minimal host screen, ${scene.name}`, async () => {
    const browser = await openBrowser(scene);
    try {
      const user = 'cap-' + scene.name;
      const hostPage = await browser.open();
      await signIn(hostPage, dev.host.url, user);
      await hostPage.screenshot({ path: join(outDir!, `host-signed-in-${scene.name}.png`) });
      const sandbox = await openSandbox(hostPage);
      await waitReady(sandbox);
      const session = dev.host.host.sessionForUser('user:' + user)!;
      await expect(sandbox.locator('[data-badge="control"]')).toContainText('AI in control');
      await sandbox.screenshot({ path: join(outDir!, `bar-ai-control-${scene.name}.png`) });

      // 이용자가 화면을 만지면 제어가 넘어오고, 그동안 온 요청은 줄을 선다.
      await sandbox.locator('canvas').click({ position: { x: 80, y: 80 } });
      await expect(sandbox.locator('[data-badge="control"]')).toContainText('You have control');
      const waiting = session.exec({ shell: 'echo waiting' });
      await expect(sandbox.locator('[data-held]')).toBeVisible();
      await sandbox.screenshot({ path: join(outDir!, `bar-user-control-${scene.name}.png`) });
      await sandbox.locator('[data-action="give-back"]').click();
      expect((await waiting).stdout.toString()).toBe('waiting\n');
      await expect(sandbox.locator('[data-badge="control"]')).toContainText('AI in control');

      // 호스트 화면에 샌드박스 상태가 보인다.
      await hostPage.bringToFront();
      await expect(hostPage.locator('#sandbox-state')).toHaveAttribute('data-state', 'agent', { timeout: 20_000 });
      await hostPage.screenshot({ path: join(outDir!, `host-open-${scene.name}.png`) });
      await hostPage.goto(dev.host.url + '/developer');
      await expect(hostPage.locator('#sandbox-state')).toHaveAttribute('data-state', 'agent', { timeout: 20_000 });
      await hostPage.locator('#command').fill('uname -a');
      await hostPage.getByRole('button', { name: 'Run' }).click();
      await expect(hostPage.locator('#exec-out')).toContainText('Linux', { timeout: 60_000 });
      await hostPage.screenshot({ path: join(outDir!, `host-console-${scene.name}.png`), fullPage: true });
      expect(browser.problems).toEqual([]);
    } finally {
      await browser.close();
    }
  });
}
