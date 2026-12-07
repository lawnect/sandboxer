import { expect } from '@playwright/test';
import { mkdir } from 'node:fs/promises';
import { join } from 'node:path';
import { bootGuest, clickGuest, test, typeURL } from './session';

// 게스트 Chromium의 관리 정책(로그인 권유 끄기)이 실제로 적용됐는지 chrome://policy와 프로필 메뉴 화면으로 확인한다.
test('guest chromium policy turns browser sign-in off', async ({ guestPage }) => {
  const guest = await bootGuest(guestPage);
  const captures = process.env.CAPTURE_DIR;
  if (!captures) throw Error('Set CAPTURE_DIR');
  await mkdir(captures, { recursive: true });
  await clickGuest(guestPage, 240, 62);
  await guestPage.keyboard.press('Control+a');
  await typeURL(guestPage, 'chrome://policy');
  await expect.poll(async () => (await guest.title()).trim(), { timeout: 30_000 }).toContain('Policies');
  let text = '';
  // 정책 표는 느린 게스트에서 몇 초 뒤에 그려진다. 표가 그려지고 본문에 초점이 있어야 복사된다.
  await expect(async () => {
    await clickGuest(guestPage, 640, 236);
    await guestPage.keyboard.press('Control+a');
    await guestPage.keyboard.press('Control+c');
    text = await guest.clipboard();
    expect(text).toContain('BrowserSignin');
  }).toPass({ timeout: 30_000 });
  const lines = text.split('\n').map((l) => l.trim()).filter(Boolean);
  const at = (name: string) => lines.slice(lines.indexOf(name), lines.indexOf(name) + 6).join(' | ');
  console.log('guest_policy_BrowserSignin', at('BrowserSignin'));
  console.log('guest_policy_SyncDisabled', at('SyncDisabled'));
  console.log('guest_policy_PromptForDownloadLocation', at('PromptForDownloadLocation'));
  expect(at('BrowserSignin')).toMatch(/BrowserSignin \| 0\b/);
  expect(at('SyncDisabled')).toMatch(/SyncDisabled \| true\b/);
  await guestPage.screenshot({ path: join(captures, 'guest-policy.png') });
  // 프로필 단추를 눌러 나오는 메뉴를 화면으로 남긴다(로그인 권유가 없는지 눈으로 확인한다).
  await clickGuest(guestPage, 1236, 63);
  await guestPage.waitForTimeout(1500);
  await guestPage.screenshot({ path: join(captures, 'guest-profile-menu.png') });
  await guest.close();
});
