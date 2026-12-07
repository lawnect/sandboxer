import { expect } from '@playwright/test';
import { mkdir } from 'node:fs/promises';
import { join } from 'node:path';
import { test } from './session';

// 상단 바: 전체 화면의 키보드 잠금 호출, 단축키 안내 말풍선, 이미지 캐시 상태 말풍선.
test('top bar asks for keyboard lock in full screen and explains shortcuts', async ({ guestPage }) => {
  const captures = process.env.CAPTURE_DIR;
  if (!captures) throw Error('Set CAPTURE_DIR');
  await mkdir(captures, { recursive: true });
  // 호출 순서만 본다. 실제로 브라우저 단축키가 게스트로 넘어가는지는 창이 있는 브라우저에서만 확인할 수 있다.
  await guestPage.addInitScript(() => {
    const calls: string[] = [];
    (window as unknown as { keyboardCalls: string[] }).keyboardCalls = calls;
    const keyboard = (navigator as Navigator & { keyboard?: { lock(codes?: string[]): Promise<void>; unlock(): void } }).keyboard;
    if (!keyboard) return;
    const lock = keyboard.lock.bind(keyboard);
    const unlock = keyboard.unlock.bind(keyboard);
    keyboard.lock = (...args) => { calls.push('lock'); return lock(...args); };
    keyboard.unlock = () => { calls.push('unlock'); unlock(); };
  });
  await guestPage.reload();
  await expect(guestPage.getByRole('status').first()).toHaveText('Ready', { timeout: 150_000 });
  expect(await guestPage.evaluate(() => 'keyboard' in navigator)).toBe(true);

  // 단축키 안내: 전체 화면에서만 모든 키가 게스트로 간다는 한계를 말풍선이 알려 준다.
  await guestPage.getByRole('button', { name: 'Keyboard shortcuts' }).hover();
  const tip = guestPage.locator('[data-slot="tooltip-content"]', { hasText: 'In a normal window' });
  await expect(tip).toContainText('In a normal window, the browser reserves certain shortcuts', { timeout: 10_000 });
  await expect(tip).toContainText('Hold Esc to exit full screen');
  await guestPage.screenshot({ path: join(captures, 'tooltip-shortcuts.png') });
  await guestPage.mouse.move(700, 500);

  // 이미지 캐시 상태 말풍선과 브라우저가 알려 주는 보관 상태.
  const persisted = await guestPage.evaluate(async () => ({ persisted: await navigator.storage.persisted(), controlled: !!navigator.serviceWorker.controller }));
  console.log('storage_persisted', JSON.stringify(persisted));
  await guestPage.getByRole('button', { name: 'Image cache' }).hover();
  const cacheTip = guestPage.locator('[data-slot="tooltip-content"]', { hasText: 'Image cache:' });
  await expect(cacheTip).toBeVisible({ timeout: 10_000 });
  console.log('cache_tooltip', (await cacheTip.textContent())?.trim());
  await guestPage.screenshot({ path: join(captures, 'tooltip-cache.png') });
  await guestPage.mouse.move(700, 500);

  // 헤드리스 Chromium은 창이 없어 requestFullscreen()을 거절한다(TypeError: not granted).
  // 그래서 전체 화면 상태와 fullscreenchange를 직접 만들어 앱이 들어갈 때 잠그고 나올 때 푸는지만 본다.
  // 실제로 브라우저 단축키(Ctrl/Cmd+W 등)가 게스트로 넘어가는지는 여기서 확인하지 못한다.
  const calls = () => guestPage.evaluate(() => (window as unknown as { keyboardCalls: string[] }).keyboardCalls);
  await guestPage.evaluate(() => {
    Object.defineProperty(document, 'fullscreenElement', { configurable: true, get: () => document.documentElement });
    document.dispatchEvent(new Event('fullscreenchange'));
  });
  await expect.poll(calls, { timeout: 10_000 }).toContain('lock');
  await expect(guestPage.getByRole('button', { name: 'Exit full screen' })).toBeVisible();
  await guestPage.evaluate(() => {
    Object.defineProperty(document, 'fullscreenElement', { configurable: true, get: () => null });
    document.dispatchEvent(new Event('fullscreenchange'));
  });
  await expect.poll(calls, { timeout: 10_000 }).toContain('unlock');
  console.log('keyboard_calls', JSON.stringify(await calls()));
  // 진짜 전체 화면 요청이 거절돼도 앱이 멈추지 않고 이유를 화면에 남긴다.
  await guestPage.getByRole('button', { name: 'Enter full screen' }).click();
  await expect(guestPage.getByRole('alert')).toBeVisible({ timeout: 5000 });
  console.log('fullscreen_refusal_shown', (await guestPage.getByRole('alert').textContent())?.trim());
});
