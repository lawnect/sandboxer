import { chromium, expect, test, type BrowserContext, type Page } from '@playwright/test';
import { readFile, mkdir, mkdtemp, rm } from 'node:fs/promises';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { origin, pagePaint } from './session';

// 서버가 이미지 요청마다 남기는 줄(`image-request path=… range="…" status=… bytes=…`)에서 보낸 바이트를 센다.
// 시험 서버의 표준 오류를 SERVER_LOG 파일로 받아 두고, 시작마다 파일 크기를 기준점으로 삼아 그 뒤의 줄만 센다.
const serverLog = process.env.SERVER_LOG;
async function logSize() {
  if (!serverLog) throw Error('Set SERVER_LOG to the dev server log file');
  return (await readFile(serverLog)).length;
}
async function imageTraffic(since: number) {
  const text = (await readFile(serverLog!)).subarray(since).toString();
  let bytes = 0;
  const ranges: string[] = [];
  for (const line of text.split('\n')) {
    const match = /image-request path=(\S+) range="([^"]*)" status=(\d+) bytes=(\d+)/.exec(line);
    if (!match || !match[1].endsWith('.erofs')) continue;
    bytes += Number(match[4]);
    ranges.push(match[2]);
  }
  return { bytes, requests: ranges.length, ranges };
}

type Stats = { image: string; hits: number; misses: number; mismatches: number; networkBytes: number; storedChunks: number; storeFailures: number };
async function workerStats(page: Page): Promise<Stats> {
  return page.evaluate(
    () =>
      new Promise<Stats>((resolve, reject) => {
        const channel = new MessageChannel();
        channel.port1.onmessage = (event) => resolve(event.data);
        const controller = navigator.serviceWorker.controller;
        if (!controller) return reject(Error('The page is not controlled by the chunk cache'));
        controller.postMessage({ type: 'stats' }, [channel.port2]);
        setTimeout(() => reject(Error('No stats from the chunk cache')), 5000);
      }),
  );
}

async function start(context: BrowserContext, label: string) {
  const since = await logSize();
  const page = await context.newPage();
  const logs: string[] = [];
  const begin = Date.now();
  await page.goto(origin);
  await expect(page.getByRole('status').first()).toHaveText('Ready', { timeout: 200_000 });
  const readyMs = Date.now() - begin;
  const paint = await pagePaint(page, [237, 243, 245]);
  const atPaint = await imageTraffic(since);
  // 시작 페이지가 그려진 뒤에도 게스트가 이미지를 더 읽는다. 5초 더 기다린 뒤의 합계로 판정한다.
  await page.waitForTimeout(5000);
  const traffic = await imageTraffic(since);
  console.log(label, JSON.stringify({ ready_ms: readyMs, first_paint_ms: Math.round(paint), image_bytes_at_first_paint: atPaint.bytes, image_bytes: traffic.bytes, image_requests: traffic.requests }));
  return { page, traffic, logs, paint, readyMs };
}

test('image chunks are cached, verified and replaced', async () => {
  test.setTimeout(900_000);
  const executablePath = process.env.CHROMIUM_EXECUTABLE;
  if (!executablePath) throw Error('Set CHROMIUM_EXECUTABLE');
  const root = process.env.TEST_OUTPUT_DIR || tmpdir();
  await mkdir(root, { recursive: true });
  const profile = await mkdtemp(join(root, 'cache-profile-'));
  const context = await chromium.launchPersistentContext(profile, { executablePath, headless: true, deviceScaleFactor: 1, viewport: { width: 1440, height: 900 } });
  try {
    // 처음 시작: 부팅이 읽은 조각을 모두 서버에서 받아 보관한다.
    const first = await start(context, 'first_start');
    expect(first.traffic.bytes).toBeGreaterThan(50 * 1024 * 1024);
    const firstStats = await workerStats(first.page);
    console.log('first_start_worker_stats', JSON.stringify(firstStats));
    expect(firstStats.storeFailures).toBe(0);
    expect(firstStats.storedChunks).toBeGreaterThan(100);
    // 보관이 끝나기 전에 닫지 않는다.
    await first.page.waitForTimeout(3000);
    await first.page.close();

    // 두 번째 시작: 서버에서 받는 이미지 바이트가 10 MB 이하여야 한다.
    const second = await start(context, 'second_start');
    expect(second.traffic.bytes).toBeLessThanOrEqual(10 * 1024 * 1024);
    const secondStats = await workerStats(second.page);
    console.log('second_start_worker_stats', JSON.stringify(secondStats));
    expect(secondStats.hits).toBeGreaterThan(100);
    expect(secondStats.mismatches).toBe(0);

    // 조각 하나를 변조한다: 0번 조각은 부팅 때마다 읽는다. 변조한 조각은 검증에서 걸러지고 서버에서 다시 받는다.
    const tampered = await second.page.evaluate(async () => {
      const top = await (await navigator.storage.getDirectory()).getDirectoryHandle('sandboxer-chunks');
      for await (const [name, handle] of top.entries()) {
        if (handle.kind !== 'directory') continue;
        const file = await (handle as FileSystemDirectoryHandle).getFileHandle('0');
        const bytes = new Uint8Array(await (await file.getFile()).arrayBuffer());
        bytes[bytes.length >> 1] ^= 0xff;
        const writable = await file.createWritable();
        await writable.write(bytes);
        await writable.close();
        return { image: name, length: bytes.length };
      }
      throw Error('No stored chunks');
    });
    console.log('tampered_chunk', JSON.stringify(tampered));
    await second.page.close();

    const third = await start(context, 'third_start_after_tamper');
    const thirdStats = await workerStats(third.page);
    console.log('third_start_worker_stats', JSON.stringify(thirdStats));
    expect(thirdStats.mismatches).toBeGreaterThanOrEqual(1);
    // 0번 조각을 다시 받았고 나머지는 보관본에서 나왔다.
    expect(third.traffic.ranges.some((r) => r.startsWith('bytes=0-'))).toBe(true);
    expect(third.traffic.bytes).toBeLessThanOrEqual(10 * 1024 * 1024);

    // 이미지가 바뀐 뒤의 시작을 흉내 낸다. 서비스 워커는 시작할 때마다 지금 이미지가 아닌 조각 폴더를 지운다.
    // 같은 브라우저에서 살아 있는 워커는 이미 한 번 정리했으므로, 워커를 지우고 옛 이미지의 폴더를 놓은 뒤 다시 시작한다.
    await third.page.evaluate(async () => {
      await (await navigator.serviceWorker.getRegistration())?.unregister();
      const top = await (await navigator.storage.getDirectory()).getDirectoryHandle('sandboxer-chunks');
      const stale = await top.getDirectoryHandle('0'.repeat(64), { create: true });
      const file = await (await stale.getFileHandle('0', { create: true })).createWritable();
      await file.write(new Uint8Array(1024));
      await file.close();
    });
    await third.page.close();
    const fourth = await start(context, 'fourth_start_old_image_cleanup');
    // 새로 깔린 워커도 이미 보관한 조각을 그대로 쓴다.
    expect(fourth.traffic.bytes).toBeLessThanOrEqual(10 * 1024 * 1024);
    await expect
      .poll(
        () =>
          fourth.page.evaluate(async () => {
            const top = await (await navigator.storage.getDirectory()).getDirectoryHandle('sandboxer-chunks');
            const names: string[] = [];
            for await (const name of top.keys()) names.push(name);
            return names;
          }),
        { timeout: 20_000 },
      )
      .toEqual([tampered.image]);
    console.log('old_image_chunks_removed', true);
    await fourth.page.close();
  } finally {
    await context.close();
    await rm(profile, { recursive: true, force: true });
  }
});
