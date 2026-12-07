import { expect, type Page } from '@playwright/test';
import { createHash, randomBytes } from 'node:crypto';
import { mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { bootGuest, clickGuest, inspectGuest, openLocalPage, test } from './session';

const sha256 = (data: Buffer | Uint8Array) => createHash('sha256').update(data).digest('hex');
const guestSha = async (guest: Awaited<ReturnType<typeof inspectGuest>>, name: string) =>
  (await guest.exec('sha256sum', ['/home/browser/Downloads/' + name])).split(' ')[0];

async function openPanel(page: Page) {
  await page.locator('[data-action="files"]').click();
  await expect(page.getByRole('dialog')).toBeVisible();
}
const row = (page: Page, name: string) => page.locator(`[data-file="${name}"]`);

async function download(page: Page, name: string, directory: string) {
  const pending = page.waitForEvent('download', { timeout: 60_000 });
  await row(page, name).getByRole('button', { name: 'Download' }).click();
  const saved = await pending;
  expect(saved.suggestedFilename()).toBe(name);
  const path = join(directory, 'saved-' + name);
  await saved.saveAs(path);
  return readFile(path);
}

test('files go up and down with matching hashes', async ({ guestPage }, info) => {
  const guest = await bootGuest(guestPage);
  const work = await mkdtemp(join(process.env.TEST_OUTPUT_DIR || tmpdir(), 'files-'));
  const captures = process.env.CAPTURE_DIR;
  try {
    await guest.exec('sh', ['-c', 'rm -rf /home/browser/Downloads/* /home/browser/Downloads/.sandboxer-upload-*']);
    await openPanel(guestPage);

    // 올리기: 이름에 공백과 한글이 든 파일
    const small = randomBytes(5 * 1024 * 1024 + 123);
    await guestPage.locator('input[type=file]').setInputFiles({ name: '올린 파일.bin', mimeType: 'application/octet-stream', buffer: small });
    await expect(guestPage.locator('[data-job=upload][data-state=done]')).toHaveCount(1, { timeout: 60_000 });
    expect(await guestSha(guest, '올린 파일.bin')).toBe(sha256(small));
    console.log('upload_sha256_match', sha256(small), small.length);
    await expect(row(guestPage, '올린 파일.bin')).toBeVisible();

    // 같은 이름을 다시 올리면 번호가 붙고 앞 파일은 그대로다.
    await guestPage.locator('input[type=file]').setInputFiles({ name: '올린 파일.bin', mimeType: 'application/octet-stream', buffer: small.subarray(0, 1000) });
    await expect(row(guestPage, '올린 파일 (1).bin')).toBeVisible({ timeout: 60_000 });
    expect(await guestSha(guest, '올린 파일.bin')).toBe(sha256(small));

    // 내려받기: 올린 파일을 다시 받아 해시가 같은지 본다.
    const back = await download(guestPage, '올린 파일.bin', work);
    expect(sha256(back)).toBe(sha256(small));
    console.log('download_sha256_match', sha256(back), back.length);

    // 경로 조각이 든 이름은 거절되고 다운로드 폴더 밖에 아무것도 생기지 않는다.
    await guestPage.locator('input[type=file]').setInputFiles({ name: '../escape.txt', mimeType: 'text/plain', buffer: Buffer.from('x') });
    await expect(guestPage.locator('[data-job=upload][data-state=failed]').first()).toBeVisible({ timeout: 30_000 });
    expect(await guest.exec('sh', ['-c', 'ls /home/browser/escape.txt /home/browser/Downloads/escape.txt 2>&1; true'])).toContain('No such file');
    const failed = guestPage.locator('[data-job=upload][data-state=failed]').first();
    const reason = failed.locator('[role=alert]');
    console.log('path_component_rejected', (await reason.textContent())?.trim());
    // 게스트의 영어 이유 대신 종류에 맞는 사람용 문장이 보인다.
    await expect(reason).toHaveAttribute('data-failure', 'name');
    await expect(reason).toHaveText('Invalid file name. Rename the file and try again.');
    await expect(guestPage.locator('[data-job=upload][data-state=done] .meta').first()).toHaveText(/Done · \d/);
    // 실패 사유는 그 줄 안에 놓이고 제목·설명을 덮지 않는다.
    const rowBox = await failed.boundingBox();
    const reasonBox = await reason.boundingBox();
    expect(rowBox && reasonBox && reasonBox.y >= rowBox.y && reasonBox.y + reasonBox.height <= rowBox.y + rowBox.height + 1).toBe(true);

    // 게스트 Chromium이 내려받은 파일도 목록에 보이고 받을 수 있다.
    const page = `<!doctype html><meta charset="utf-8"><title>DL loading</title>
<button id="b" style="position:fixed;inset:0;font-size:40px">Download</button>
<script>b.onclick=()=>{const a=new Uint8Array(2000000);for(let i=0;i<a.length;i++)a[i]=(i*7+(i%251))&255;const l=document.createElement('a');l.href=URL.createObjectURL(new Blob([a]));l.download='chromium.bin';l.click();document.title='DL clicked'};requestAnimationFrame(()=>requestAnimationFrame(()=>{document.title='DL ready'}))</script>`;
    await guestPage.keyboard.press('Escape');
    await expect(guestPage.getByRole('dialog')).toBeHidden();
    await openLocalPage(guestPage, guest, 'dl.html', page);
    await expect.poll(async () => (await guest.title()).trim(), { timeout: 30_000 }).toContain('DL ready');
    await clickGuest(guestPage, 300, 400);
    await expect.poll(async () => (await guest.title()).trim(), { timeout: 30_000 }).toContain('DL clicked');
    const expected = Buffer.alloc(2000000);
    for (let i = 0; i < expected.length; i++) expected[i] = (i * 7 + (i % 251)) & 255;
    await openPanel(guestPage);
    await expect(row(guestPage, 'chromium.bin')).toBeVisible({ timeout: 60_000 });
    const made = await download(guestPage, 'chromium.bin', work);
    expect(sha256(made)).toBe(sha256(expected));
    console.log('guest_browser_download_sha256_match', sha256(made), made.length);
    if (captures) {
      await mkdir(captures, { recursive: true });
      await guestPage.screenshot({ path: join(captures, 'files-panel.png') });
    }

    // 큰 파일: 진행이 0과 100 사이에서 보이고 끝나면 해시가 같다.
    const big = join(work, 'big.bin');
    const chunk = randomBytes(1024 * 1024);
    await writeFile(big, Buffer.concat(Array.from({ length: 128 }, () => chunk)));
    await guestPage.evaluate(() => {
      const seen = new Set<number>();
      (window as unknown as { seen: Set<number> }).seen = seen;
      new MutationObserver(() => {
        for (const bar of document.querySelectorAll('[role=progressbar]')) {
          const value = Number(bar.getAttribute('aria-valuenow'));
          if (Number.isFinite(value)) seen.add(Math.round(value));
        }
      }).observe(document.body, { subtree: true, attributes: true, attributeFilter: ['aria-valuenow'] });
    });
    await guestPage.locator('input[type=file]').setInputFiles(big);
    await expect.poll(() => guestPage.locator('[role=progressbar]').first().getAttribute('aria-valuenow'), { timeout: 30_000 }).not.toBeNull();
    if (captures) await guestPage.screenshot({ path: join(captures, 'files-panel-progress.png') });
    await expect(guestPage.locator('[data-job=upload][data-state=done]', { hasText: 'big.bin' })).toBeVisible({ timeout: 120_000 });
    const seen = await guestPage.evaluate(() => [...(window as unknown as { seen: Set<number> }).seen].sort((a, b) => a - b));
    console.log('big_upload_progress_values', JSON.stringify(seen));
    expect(seen.some((v) => v > 0 && v < 100)).toBe(true);
    expect(await guestSha(guest, 'big.bin')).toBe(sha256(await readFile(big)));
    console.log('big_upload_sha256_match', 128 * 1024 * 1024);
  } finally {
    await guest.exec('sh', ['-c', 'rm -rf /home/browser/Downloads/* /home/browser/Downloads/.sandboxer-upload-*']).catch(() => {});
    await guest.close();
    await rm(work, { recursive: true, force: true });
    void info;
  }
});
