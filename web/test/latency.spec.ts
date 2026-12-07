import { expect } from '@playwright/test';
import { test } from './session';
import { measureClicks } from './click';

test('guest button click latency', async ({ guestPage }) => {
  await expect(guestPage.getByRole('status')).toHaveText('Ready', { timeout: 150000 });
  await guestPage.waitForFunction(
    () =>
      document.querySelector('canvas')?.getContext('2d')?.getImageData(210, 370, 1, 1).data[0] ===
      237,
  );
  expect(await measureClicks(guestPage)).toBeLessThanOrEqual(200);
});
