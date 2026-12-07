import { expect } from '@playwright/test';
import { mkdir } from 'node:fs/promises';
import { join } from 'node:path';
import { bootGuest, openLocalPage, test } from './session';

// 한국어·일본어·중국어(간체·번체)·이모지가 게스트에서 실제 글자로 그려지는지 화면 화소로 확인한다.
// 글꼴이 없으면 모든 글자가 같은 빈 상자로 그려져 줄끼리 같아지고, 색 이모지는 노란색·빨간색이 나오지 않는다.
const rows = [
  ['ko', '한국어 글자 가나다'],
  ['ja', '日本語 ひらがな カタカナ'],
  ['zh-CN', '简体中文 汉字 骨直'],
  ['zh-TW', '繁體中文 漢字 骨直'],
  ['emoji', '😀 🎉 🍎 🐱'],
] as const;
const ROW_TOP = 130;
const ROW_STEP = 100;
const ROW_HEIGHT = 88;

test('guest draws korean japanese chinese and emoji glyphs', async ({ guestPage }) => {
  const guest = await bootGuest(guestPage);
  const html =
    '<!doctype html><meta charset="utf-8"><title>fonts</title><style>html,body{margin:0;background:#fff}div{position:absolute;left:24px;width:1100px;height:' +
    ROW_HEIGHT + 'px;font-size:56px;line-height:' + ROW_HEIGHT + 'px;color:#000;white-space:nowrap;overflow:hidden}</style>' +
    rows.map(([lang, text], i) => '<div lang="' + lang + '" style="top:' + (ROW_TOP + i * ROW_STEP - 90) + 'px">' + text + '</div>').join('');
  // 페이지 안의 스타일 속성은 게스트 Chromium에서 쓰는 것이라 호스트 CSP와 무관하다.
  await openLocalPage(guestPage, guest, 'fonts.html', html);
  const measure = () =>
    guestPage.locator('canvas').evaluate(
      (canvas: HTMLCanvasElement, geometry) => {
        const ctx = canvas.getContext('2d')!;
        return geometry.rows.map((row: { top: number }) => {
          const { data, width, height } = ctx.getImageData(24, row.top, 1100, geometry.height);
          let dark = 0, yellow = 0, red = 0, hash = 2166136261;
          for (let i = 0; i < data.length; i += 4) {
            const r = data[i], g = data[i + 1], b = data[i + 2];
            if (r < 120 && g < 120 && b < 120) dark++;
            if (r > 200 && g > 160 && b < 90) yellow++;
            if (r > 180 && g < 90 && b < 90) red++;
            hash = Math.imul(hash ^ (r | (g << 8) | (b << 16)), 16777619) >>> 0;
          }
          return { dark, yellow, red, hash, width, height };
        });
      },
      { rows: rows.map((_, i) => ({ top: ROW_TOP + i * ROW_STEP })), height: ROW_HEIGHT },
    );
  let result = await measure();
  await expect
    .poll(async () => (result = await measure())[4].yellow, { timeout: 30_000, message: 'color emoji never appeared' })
    .toBeGreaterThan(200);
  await expect.poll(async () => (result = await measure())[0].dark, { timeout: 30_000 }).toBeGreaterThan(300);
  console.log('guest_font_rows', JSON.stringify(result.map((r, i) => ({ lang: rows[i][0], dark: r.dark, yellow: r.yellow, red: r.red, hash: r.hash }))));
  for (const [i, row] of result.slice(0, 4).entries()) expect(row.dark, rows[i][0]).toBeGreaterThan(300);
  // 글자가 서로 다른 줄은 화소도 서로 달라야 한다.
  expect(new Set(result.map((r) => r.hash)).size).toBe(rows.length);
  expect(result[4].red).toBeGreaterThan(100);
  const captures = process.env.CAPTURE_DIR;
  if (!captures) throw Error('Set CAPTURE_DIR');
  await mkdir(captures, { recursive: true });
  await guestPage.screenshot({ path: join(captures, 'guest-fonts.png') });
  await guest.close();
});
