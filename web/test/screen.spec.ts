import { expect, type Page } from '@playwright/test';
import { mkdir } from 'node:fs/promises';
import { join } from 'node:path';
import { isIPv4 } from 'node:net';
import { clickGuest, inspectGuest, pagePaint, settledFrame, test, typeURL } from './session';

for (const name of ['light', 'dark', 'narrow'] as const) {
  test(name + ' guest window', async ({ guestPage: page }) => {
    const scheme = name === 'dark' ? 'dark' : 'light';
    const ready = page.getByRole('status');
    const [paint] = await Promise.all([
      pagePaint(page, [237, 243, 245]),
      expect(ready).toHaveText('Ready', { timeout: 150_000 }),
    ]);
    console.log(name, 'start_page_first_observed_ms', paint.toFixed(1));
    expect(await page.locator('html').evaluate((el) => el.classList.contains('dark'))).toBe(
      scheme === 'dark',
    );
    const settled = await settledFrame(page, true);
    console.log(name, 'settled_tab_ms', await settled.jsonValue());
    const captures = process.env.CAPTURE_DIR;
    if (!captures) throw Error('Set CAPTURE_DIR');
    await mkdir(captures, { recursive: true });
    await page.screenshot({ path: join(captures, name + '.png') });
    const canvas = page.locator('canvas');
    const box = await canvas.boundingBox();
    const size = await canvas.evaluate((c: HTMLCanvasElement) => ({
      width: c.width,
      height: c.height,
    }));
    expect(box).not.toBeNull();
    const x = box!.x + (240 * box!.width) / size.width;
    const y = box!.y + (62 * box!.height) / size.height;
    const latency = await canvas.evaluateHandle((c: HTMLCanvasElement) => ({
      measured: new Promise<number>((resolve, reject) => {
        c.addEventListener(
          'pointerdown',
          () => {
            const ctx = c.getContext('2d')!;
            // 포인터가 닿지 않는 주소 표시줄 텍스트 영역을 비교한다.
            const sample = () => ctx.getImageData(330, 51, 80, 22).data;
            const before = sample();
            const begin = performance.now();
            const next = () => {
              const now = sample();
              let changed = 0;
              for (let i = 0; i < now.length; i += 4) {
                if (
                  Math.abs(now[i] - before[i]) +
                    Math.abs(now[i + 1] - before[i + 1]) +
                    Math.abs(now[i + 2] - before[i + 2]) >
                  32
                )
                  changed++;
              }
              if (changed >= 100) resolve(performance.now() - begin);
              else if (performance.now() - begin > 8000)
                reject(Error('No guest address bar focus paint'));
              else requestAnimationFrame(next);
            };
            requestAnimationFrame(next);
          },
          { once: true },
        );
      }),
    }));
    await page.mouse.click(x, y);
    console.log(
      name,
      'click_to_address_bar_paint_ms',
      (await latency.evaluate((handle) => handle.measured)).toFixed(1),
    );
    await latency.dispose();
    await page.keyboard.press('Control+a');
    await typeURL(page, 'file:///opt/sandboxer/share/input.html');
    const opened = await pagePaint(page, [182, 221, 207]);
    console.log(name, 'typed_file_page_observed_ms', opened.toFixed(1));

    if (name === 'light') {
      const guest = await inspectGuest(page);
      try {
        const policy = JSON.parse(
          await guest.exec('cat', ['/etc/chromium/policies/managed/network.json']),
        );
        expect(policy).toMatchObject({ DnsOverHttpsMode: 'off', QuicAllowed: false });
        console.log('guest_chromium_network_policy', JSON.stringify(policy));
        const answer = await guest.exec('getent', ['ahostsv4', 'example.com']);
        const addresses = [
          ...new Set(
            answer
              .trim()
              .split('\n')
              .map((row) => row.split(/\s+/)[0]),
          ),
        ];
        expect(addresses.length).toBeGreaterThan(0);
        for (const ip of addresses) {
          expect(isIPv4(ip)).toBe(true);
          expect(ip).not.toMatch(/^198\.(18|19)\./);
        }
        console.log('guest_dns_example_com', addresses);
        await clickGuest(page, 240, 62);
        await page.keyboard.press('Control+a');
        await typeURL(page, 'https://example.com');
        await expect
          .poll(async () => (await guest.title()).trim(), { timeout: 60000 })
          .toContain('Example Domain');
        await settledFrame(page, false);
        await page.screenshot({ path: join(captures, 'example-com.png') });
        const body = await copySelection(
          page,
          guest.clipboard,
          'Control+a',
          /documentation examples/i,
        );
        console.log('guest_https_document', (await guest.title()).trim(), body.split('\n')[0]);
        const url = await copySelection(
          page,
          guest.clipboard,
          'Control+l',
          /^https:\/\/example\.com\/?$/,
        );
        console.log('guest_https_url', url);
      } finally {
        await guest.close();
      }
    }
  });
}

async function copySelection(
  page: Page,
  read: () => Promise<string>,
  select: string,
  pattern: RegExp,
) {
  let value = '';
  await expect(async () => {
    await page.keyboard.press(select);
    await page.keyboard.press('Control+c');
    value = (await read()).trim();
    expect(value).toMatch(pattern);
  }).toPass({ timeout: 15000 });
  return value;
}
