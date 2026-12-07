import { chromium, test as base, expect, type Page } from '@playwright/test';
import { mkdir, mkdtemp, rm } from 'node:fs/promises';
import { join } from 'node:path';
import { tmpdir } from 'node:os';

export const origin = process.env.SANDBOXER_ORIGIN || 'http://127.0.0.1:8080';
// TEST_VIEWPORT=960x684처럼 주면 그 크기의 창으로 연다. 게스트 화면 크기가 창을 따라가므로 해상도별 지연을 같은 시험으로 잰다.
function viewport() {
  const match = /^(\d+)x(\d+)$/.exec(process.env.TEST_VIEWPORT ?? '');
  return match ? { width: Number(match[1]), height: Number(match[2]) } : { width: 1440, height: 900 };
}
export const test = base.extend<{ guestPage: Page }>({
  guestPage: async ({}, use, info) => {
    const executablePath = process.env.CHROMIUM_EXECUTABLE;
    if (!executablePath) throw Error('Set CHROMIUM_EXECUTABLE');
    const root = process.env.TEST_OUTPUT_DIR || tmpdir();
    await mkdir(root, { recursive: true });
    const profile = await mkdtemp(join(root, 'guest-profile-'));
    try {
      const narrow = info.title.startsWith('narrow');
      const colorScheme = info.title.startsWith('dark') ? 'dark' : 'light';
      const context = await chromium.launchPersistentContext(profile, {
        executablePath,
        headless: true,
        deviceScaleFactor: 1,
        colorScheme,
        viewport: narrow ? { width: 390, height: 844 } : viewport(),
        // 클립보드 시험이 호스트 클립보드를 읽고 쓰도록 시험 프로필에만 권한을 준다.
        permissions: ['clipboard-read', 'clipboard-write'],
      });
      try {
        const page = context.pages()[0];
        const errors: string[] = [];
        page.on('pageerror', (e) => {
          errors.push(e.message);
          console.error(e);
        });
        page.on('console', (m) => {
          if (m.type() === 'error') errors.push(m.text());
          console.log(m.type(), m.text().slice(0, 700));
        });
        page.on('requestfailed', (r) => console.error('request failed', r.url(), r.failure()));
        await page.emulateMedia({ colorScheme });
        const response = await page.goto(origin);
        expect(response?.status()).toBe(200);
        expect(await page.evaluate(() => crossOriginIsolated)).toBe(true);
        await use(page);
        expect(errors).toEqual([]);
      } finally {
        await context.close();
      }
    } finally {
      await rm(profile, { recursive: true, force: true });
    }
  },
});

export async function typeURL(page: Page, url: string) {
  // 호스트 클립보드를 거치지 않고 게스트 키보드의 물리 키를 누른다.
  for (const ch of url) {
    if (ch === ':') await page.keyboard.press('Shift+Semicolon');
    else if (ch === '/') await page.keyboard.press('Slash');
    else if (ch === '.') await page.keyboard.press('Period');
    else if (/^[a-z]$/.test(ch)) await page.keyboard.press('Key' + ch.toUpperCase());
    else throw Error('Unsupported test URL character: ' + ch);
    // 사람이 치는 속도에 가깝게 키 사이를 둔다. 간격 없이 몰아 보내면 느린 컴퓨터에서 게스트의 입력 대기열이 넘쳐 글자가 빠진다.
    await page.waitForTimeout(12);
  }
  await page.keyboard.press('Enter');
}

export async function clickGuest(page: Page, x: number, y: number) {
  const canvas = page.locator('canvas');
  const box = await canvas.boundingBox();
  if (!box) throw Error('Missing guest canvas');
  const size = await canvas.evaluate((c: HTMLCanvasElement) => ({ w: c.width, h: c.height }));
  await page.mouse.click(box.x + (x * box.width) / size.w, box.y + (y * box.height) / size.h);
}

export async function inspectGuest(page: Page) {
  // 시험 프로필의 실제 SDK 객체를 찾는다. 앱에 디버그 포트나 명령 API를 추가하지 않는다.
  const cdp = await page.context().newCDPSession(page);
  const proto = await cdp.send('Runtime.evaluate', {
    expression:
      'import(' + JSON.stringify(new URL(page.url()).origin + '/sdk/web.mjs') + ').then(m=>m.WorkerKernel.prototype)',
    awaitPromise: true,
    objectGroup: 'guest-inspection',
  });
  if (!proto.result.objectId)
    throw Error('SDK prototype unavailable: ' + JSON.stringify(proto.exceptionDetails));
  const objects = await cdp.send('Runtime.queryObjects', {
    prototypeObjectId: proto.result.objectId,
    objectGroup: 'guest-inspection',
  });
  const objectId = objects.objects.objectId;
  async function exec(file: string, args: string[], input?: string, user = 'browser', timeoutMs = 12000) {
    const result = await cdp.send('Runtime.callFunctionOn', {
      objectId,
      arguments: [{ value: file }, { value: args }, { value: input ?? '' }, { value: user }, { value: timeoutMs }],
      functionDeclaration: `async function(file,args,input,user,timeoutMs) {
        if(this.length!==1) throw Error("Expected one running guest");
        const r=await this[0].exec(file,args,{user,input,signal:AbortSignal.timeout(timeoutMs)});
        if(r.signal || r.exitCode!==0) throw Error(file+": "+r.stderr);
        return r.stdout;
      }`,
      returnByValue: true,
      awaitPromise: true,
    });
    if (result.exceptionDetails)
      throw Error(result.exceptionDetails.exception?.description || result.exceptionDetails.text);
    return String(result.result.value);
  }
  const x = (file: string, args: string[]) =>
    exec('env', ['DISPLAY=:0', 'XAUTHORITY=/run/sandboxer-display/authority', file, ...args]);
  return {
    exec,
    // 창이 아직 없거나 바뀌는 중이면 빈 이름으로 본다. 부르는 쪽이 기다리며 다시 읽는다.
    title: () =>
      x('xdotool', ['search', '--onlyvisible', '--class', '^chromium$', 'getwindowname', '%@']).catch(() => ''),
    // 게스트 클립보드의 글자. 붙여넣기와 같은 게스트 명령이 읽는다(소유자가 없으면 빈 글자).
    clipboard: () => exec('/opt/sandboxer/bin/sandboxer-guest', ['clipboard', 'read']),
    close: () => cdp.detach(),
  };
}

// 게스트에 시험 페이지를 쓰고 주소창에 물리 키로 쳐서 연다. 이름은 typeURL이 칠 수 있는 글자(소문자와 점)만 쓴다.
export async function openLocalPage(page: Page, guest: Awaited<ReturnType<typeof inspectGuest>>, name: string, html: string) {
  await guest.exec('tee', ['/home/browser/' + name], html);
  await clickGuest(page, 240, 62);
  await page.keyboard.press('Control+a');
  await typeURL(page, 'file:///home/browser/' + name);
}

// 호스트 브라우저가 macOS인지. 붙여넣기 같은 단축키가 Cmd인지 Ctrl인지 가른다.
export const accelerator = (page: Page) =>
  page.evaluate(() => (/mac/i.test(navigator.platform) ? 'Meta' : 'Control'));

// 게스트 화면의 시작 페이지 배경색이 그려질 때까지 기다린다. 이 색이 보이기 전의 키 입력은 게스트 창이 없어 사라진다.
export async function pagePaint(page: Page, rgb: number[]) {
  const mark = await page.waitForFunction(
    (color) => {
      const canvas = document.querySelector('canvas');
      const ctx = canvas?.getContext('2d');
      if (!ctx || !canvas) return false;
      for (const x of [0.12, 0.83]) {
        const pixel = ctx.getImageData(
          Math.floor(canvas.width * x),
          Math.floor(canvas.height * 0.7),
          1,
          1,
        ).data;
        if (!color.every((v, i) => v === pixel[i])) return false;
      }
      return performance.now();
    },
    rgb,
    { timeout: 150_000, polling: 'raf' },
  );
  return Number(await mark.jsonValue());
}

// 도구 모음이 그려져 입력을 받을 수 있을 때까지 기다린다. 시작 페이지 배경만 보이는 때는 주소창이 아직 키를 못 받는다.
export async function settledFrame(page: Page, localIcon: boolean) {
  return page.waitForFunction(
    (requireIcon) => {
      const ctx = document.querySelector('canvas')!.getContext('2d')!;
      if (requireIcon) {
        const tab = ctx.getImageData(28, 4, 46, 30).data;
        let accent = 0;
        for (let i = 0; i < tab.length; i += 4)
          if (tab[i] === 22 && tab[i + 1] === 118 && tab[i + 2] === 140) accent++;
        if (accent < 12) return false;
      }
      // 좁은 창에서는 Chromium이 앞으로 버튼을 감춘다. 왼쪽 도구 모음에서 빈 중심과 원호 및 화살촉을 찾는다.
      const strip = ctx.getImageData(32, 52, 100, 20);
      const value = (x: number, y: number) => strip.data[(y * strip.width + x) * 4];
      for (let left = 0; left <= strip.width - 20; left++) {
        const stroke = (x: number, y: number) => Math.abs(value(left + x, y) - value(left, 0)) > 45;
        if (
          stroke(5, 10) &&
          stroke(5, 12) &&
          stroke(9, 5) &&
          stroke(10, 15) &&
          stroke(13, 14) &&
          stroke(14, 8) &&
          !stroke(10, 10) &&
          !stroke(9, 11) &&
          !stroke(10, 2)
        )
          return performance.now();
      }
      return false;
    },
    localIcon,
    { polling: 'raf', timeout: 30000 },
  );
}

// 화면이 'Ready'가 되고 게스트 Chromium의 시작 페이지와 도구 모음이 그려질 때까지 기다린 뒤 게스트 점검 손잡이를 돌려준다.
export async function bootGuest(page: Page) {
  await expect(page.getByRole('status').first()).toHaveText('Ready', { timeout: 150_000 });
  await pagePaint(page, [237, 243, 245]);
  await settledFrame(page, true);
  return inspectGuest(page);
}
