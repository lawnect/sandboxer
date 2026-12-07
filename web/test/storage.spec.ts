import { expect, test, type Page } from '@playwright/test';
import { execFile, spawn, type ChildProcess } from 'node:child_process';
import { once } from 'node:events';
import { mkdir, mkdtemp, readdir, readFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { promisify } from 'node:util';
import { inspectGuest, origin } from './session';
import { Chrome, diskOpenTimes, injectStorageFaults, inspectStorage, openSandbox, saveNow, settle, sh, visit, waitForTitle, withProfile, type Sandbox, type StorageFaults } from './storage';

// 저장 시험(M5). 서버와 이미지는 다른 시험과 같다(README의 Checks 참고). 모든 시험은 새 프로필에서 시작하고 끝나면 지운다.
// 브라우저를 직접 띄워 같은 프로필을 여러 번 열고 닫고, SIGKILL로 강제 종료도 한다.
test.describe.configure({ mode: 'serial' });
test.setTimeout(600_000);

const guestLauncher = '/opt/sandboxer/bin/sandboxer-guest';

// 게스트가 화면에 낸 그림이 아니라 게스트 안의 값으로 판정한다. 파일 내용은 sha256sum으로 비교한다.
const digest = async (s: Sandbox, path: string) => (await sh(s.guest, `sha256sum ${path}`)).split(' ')[0];

// `Home disk opened {...}` 로그에서 홈 디스크를 붙일 때의 검사 결과를 읽는다.
function mountReport(logs: string[]): { created?: boolean; fsck?: { exitCode: number; summary: string }; notes?: string[] } {
  const line = logs.find((l) => l.startsWith('Home disk opened '));
  if (!line) throw Error('The page did not log the home disk');
  return JSON.parse(line.slice('Home disk opened '.length));
}

async function check(s: Sandbox) {
  return JSON.parse(await sh(s.guest, `${guestLauncher} storage check`)) as { exitCode: number; output: string };
}

async function noPageErrors(s: Sandbox) {
  expect(s.errors, s.logs.filter((l) => l.startsWith('HTTP ')).join('\n')).toEqual([]);
}

test('files in /home stay after the browser is closed and opened again', async () => {
  await withProfile('storage-persist', async (profile) => {
    let chrome = await Chrome.start(profile);
    try {
      let s = await openSandbox(chrome);
      const first = diskOpenTimes(s.logs);
      console.log('first_open', JSON.stringify(first));
      expect(first.home).toMatchObject({ action: 'created', encrypted: true });
      expect(first.system).toMatchObject({ action: 'created', encrypted: true });
      expect(mountReport(s.logs).created).toBe(true);
      await sh(s.guest, 'echo persisted-content > /home/agent/x && chown agent:agent /home/agent/x && mkdir -p /home/agent/docs && echo nested > /home/agent/docs/y && chown -R agent:agent /home/agent/docs');
      // 시스템 층에 쓴 파일은 같은 이미지로 다시 열면 남는다.
      await sh(s.guest, 'echo system-change > /etc/sandboxer-system-mark');
      await saveNow(s.page);
      await noPageErrors(s);
      await chrome.end('SIGTERM');

      chrome = await Chrome.start(profile);
      s = await openSandbox(chrome);
      const second = diskOpenTimes(s.logs);
      console.log('second_open', JSON.stringify(second));
      expect(second.home.action).toBe('opened');
      expect(second.system.action).toBe('opened');
      expect(mountReport(s.logs).created).toBe(false);
      expect(await sh(s.guest, 'cat /home/agent/x /home/agent/docs/y')).toBe('persisted-content\nnested\n');
      expect(await sh(s.guest, 'cat /etc/sandboxer-system-mark')).toBe('system-change\n');
      // 홈은 이미지의 /home이 아니라 데이터 디스크이고, agent와 browser의 홈은 본인만 읽는다.
      expect((await sh(s.guest, 'mount')).split('\n').some((l) => / on \/home type ext4 /.test(l))).toBe(true);
      expect((await sh(s.guest, 'stat -c "%a %U" /home/agent /home/browser')).trim().split('\n')).toEqual(['700 agent', '700 browser']);
      const report = mountReport(s.logs);
      console.log('fsck_on_open', JSON.stringify(report.fsck));
      expect(report.fsck?.exitCode).toBe(0);
      const full = await check(s);
      console.log('fsck_full', full.output.split('\n').at(-1));
      expect(full.exitCode).toBe(0);
      await noPageErrors(s);
    } finally {
      await chrome.end('SIGKILL');
    }
  });
});

test('killing the browser keeps what was saved and the file system is clean afterwards', async () => {
  await withProfile('storage-kill', async (profile) => {
    let chrome = await Chrome.start(profile);
    try {
      let s = await openSandbox(chrome);
      await sh(s.guest, 'head -c 2000000 /dev/urandom > /home/agent/saved.bin && chown agent:agent /home/agent/saved.bin');
      const saved = await digest(s, '/home/agent/saved.bin');
      await saveNow(s.page);
      // 저장한 뒤에도 게스트가 계속 쓰는 중에 브라우저를 죽인다.
      await sh(s.guest, 'setsid sh -c "while :; do head -c 1000000 /dev/urandom > /home/agent/churn.bin; mv /home/agent/churn.bin /home/agent/churn2.bin; done" >/dev/null 2>&1 &');
      await s.page.waitForTimeout(1500);
      await chrome.end('SIGKILL');

      chrome = await Chrome.start(profile);
      s = await openSandbox(chrome);
      expect(await digest(s, '/home/agent/saved.bin')).toBe(saved);
      const report = mountReport(s.logs);
      console.log('fsck_after_kill_on_open', JSON.stringify(report.fsck));
      // 열 때의 검사(-p)는 저널을 되감고 끝나야 하고, 이어서 도는 전체 검사는 오류가 없어야 한다.
      expect([0, 1]).toContain(report.fsck?.exitCode);
      const full = await check(s);
      console.log('fsck_full_after_kill', full.output.split('\n').at(-1));
      expect(full.exitCode).toBe(0);
      await noPageErrors(s);
    } finally {
      await chrome.end('SIGKILL');
    }
  });
});

const marker = 'SANDBOXER-PLAINTEXT-MARKER-0123456789-abcdefghij';
const writeMarker = (s: Sandbox) =>
  sh(s.guest, `yes ${marker} | head -c 3000000 > /home/agent/marker.txt && chown agent:agent /home/agent/marker.txt && sync`);

// 프로필의 IndexedDB 파일(leveldb) 어디에도 이 글자가 있는지 센다. 저장소 파일 바이트에 평문이 닿는지 보는 가장 바깥 검사다.
async function countInProfile(profile: string, needle: string): Promise<number> {
  let found = 0;
  const walk = async (dir: string) => {
    for (const entry of await readdir(dir, { withFileTypes: true })) {
      const path = join(dir, entry.name);
      if (entry.isDirectory()) await walk(path);
      else if ((await readFile(path)).includes(needle)) found++;
    }
  };
  await walk(join(profile, 'Default', 'IndexedDB'));
  return found;
}

test('the disk is encrypted: no plaintext in IndexedDB records or in the browser files, unlike an unencrypted control', async () => {
  const run = async (label: string, dev: { key?: string; subject: string }) =>
    withProfile(label, async (profile) => {
      const chrome = await Chrome.start(profile);
      try {
        const s = await openSandbox(chrome, dev);
        await writeMarker(s);
        await saveNow(s.page);
        const stored = await inspectStorage(s.page, marker);
        const home = stored.disks.find((d) => d.name.endsWith('-home'))!;
        await noPageErrors(s);
        await chrome.end('SIGTERM');
        return { records: home.records, bytes: home.bytes, recordHits: stored.matches[home.name], fileHits: await countInProfile(profile, marker) };
      } finally {
        await chrome.end('SIGKILL');
      }
    });
  const encrypted = await run('storage-enc', { subject: 'enc' });
  const control = await run('storage-plain', { subject: 'plain', key: 'none' });
  console.log('encryption_scan', JSON.stringify({ encrypted, control }));
  expect(encrypted.records).toBeGreaterThan(40);
  expect(encrypted.recordHits).toBe(0);
  expect(encrypted.fileHits).toBe(0);
  // 대조: 같은 방법으로 평문 디스크에서는 글자가 보인다. 그래야 위 0이 의미가 있다.
  expect(control.recordHits).toBeGreaterThan(0);
  expect(control.fileHits).toBeGreaterThan(0);
});

test('another key is refused with a notice and nothing is changed; the right key still opens', async () => {
  await withProfile('storage-wrongkey', async (profile) => {
    let chrome = await Chrome.start(profile);
    try {
      let s = await openSandbox(chrome, { key: 'key-one' });
      await sh(s.guest, 'echo secret > /home/agent/s && chown agent:agent /home/agent/s');
      await saveNow(s.page);
      await chrome.end('SIGTERM');

      chrome = await Chrome.start(profile);
      s = await openSandbox(chrome, { key: 'key-two' }, undefined, false);
      const notice = s.page.locator('[data-notice="cannot-open"]');
      await expect(notice).toBeVisible({ timeout: 60_000 });
      await expect(notice).toContainText('Unable to open saved data');
      await expect(s.page.getByRole('status').first()).toHaveText('Error');
      // 안내에 내부 오류 문구가 나오지 않고, 초기화를 권한다.
      await expect(notice).not.toContainText(/StorageDiskError|wrong-key|Error:/);
      await expect(notice.getByRole('button', { name: 'Reset sandbox…' })).toBeVisible();
      expect(await inspectStorage(s.page).then((r) => r.disks.length)).toBeGreaterThanOrEqual(2);
      await noPageErrors(s);
      await chrome.end('SIGTERM');

      // 거절한 열기가 아무것도 쓰지 않았으니 맞는 열쇠로는 그대로 열린다.
      chrome = await Chrome.start(profile);
      s = await openSandbox(chrome, { key: 'key-one' });
      expect(await sh(s.guest, 'cat /home/agent/s')).toBe('secret\n');
      await noPageErrors(s);
    } finally {
      await chrome.end('SIGKILL');
    }
  });
});

// filefrag -v -b4096의 가장 긴 구간(시작, 끝: 4 KiB 단위의 장치 위치).
function longestExtent(output: string): { start: number; end: number } {
  let best = { start: 0, end: -1 };
  for (const line of output.split('\n')) {
    const match = /^\s*\d+:\s+\d+\.\.\s*\d+:\s+(\d+)\.\.\s*(\d+):/.exec(line);
    if (match && Number(match[2]) - Number(match[1]) > best.end - best.start) best = { start: Number(match[1]), end: Number(match[2]) };
  }
  if (best.end < 0) throw Error('filefrag printed no extents: ' + output);
  return best;
}

async function flipByteInSlot(page: Page, slot: number): Promise<void> {
  await page.evaluate(async (key) => {
    const [info] = (await indexedDB.databases()).filter((d) => d.name?.endsWith('-home'));
    const db = await new Promise<IDBDatabase>((resolve, reject) => {
      const open = indexedDB.open(info.name!);
      open.onsuccess = () => resolve(open.result);
      open.onerror = () => reject(open.error);
    });
    const tx = db.transaction('slots', 'readwrite');
    const store = tx.objectStore('slots');
    const record = await new Promise<Uint8Array>((resolve, reject) => {
      const get = store.get(key);
      get.onsuccess = () => resolve(get.result);
      get.onerror = () => reject(get.error);
    });
    if (!record) throw Error('No such slot: ' + key);
    record[100] ^= 0x01;
    store.put(record, key);
    await new Promise<void>((resolve, reject) => {
      tx.oncomplete = () => resolve();
      tx.onerror = () => reject(tx.error);
    });
    db.close();
  }, slot);
}

// 호스트 흐름이 답하지 않는 창에서 소유를 빼앗아도 그 창의 게스트는 아직 살아 있을 수 있다. 디스크가 소유 표식으로 앞선 연결의 쓰기를 막는지
// 빌드된 디스크 모듈(워커가 쓰는 것과 같은 파일)을 한 출처에서 직접 두 번 열어 본다.
test('the newest owner of a disk fences the earlier one: its writes fail and nothing it queued is stored', async () => {
  await withProfile('storage-fence', async (profile) => {
    const chrome = await Chrome.start(profile);
    try {
      const page = await chrome.newPage();
      await page.goto(origin + '/sdk/LICENSE');
      const result = await page.evaluate(async () => {
        // 빌드가 내는 모듈이라 정적 가져오기로는 형이 없다. 이름을 이어 붙여 형 검사가 따라가지 않게 한다.
        const { IdbSlotDisk, deleteDatabase } = await import(['/sdk', 'idb-disk.mjs'].join('/'));
        const name = 'sbx-fence-test';
        const size = 4 * 1024 * 1024;
        const fill = (byte: number) => new Uint8Array(4096).fill(byte);
        const first = (view: Uint8Array) => view[0];
        const readByte = async (disk: { read(off: number, views: Uint8Array[]): Promise<void> }, off: number) => {
          const view = new Uint8Array(4096);
          await disk.read(off, [view]);
          return first(view);
        };
        const out: Record<string, unknown> = {};
        try {
          const early = await IdbSlotDisk.open(name, size, { claim: true });
          await early.write(0, [fill(1)]);
          await early.flush();
          out.earlyWroteBeforeTakeover = await readByte(early, 0);
          // 더 나중에 연 소유자가 앞선 소유자의 저장된 내용을 본다.
          const late = await IdbSlotDisk.open(name, size, { claim: true });
          out.lateSawEarlyData = await readByte(late, 0);
          // 앞선 소유자의 쓰기는 이제 저장되지 않고 flush가 실패한다.
          await early.write(8192, [fill(7)]);
          try {
            await early.flush();
            out.earlyFlush = 'stored';
          } catch (cause) {
            out.earlyFlush = String(cause instanceof Error ? cause.message : cause);
          }
          // 나중 소유자는 정상으로 쓰고 읽고, 앞선 소유자가 쓰려던 자리는 비어 있다.
          await late.write(4096, [fill(2)]);
          await late.flush();
          out.lateWrote = await readByte(late, 4096);
          out.slotTheEarlyOwnerTried = await readByte(late, 8192);
          // 읽기만 하는 연결(열쇠 확인이 쓰는 것)은 소유자를 바꾸지 않는다: 그 뒤에도 나중 소유자의 쓰기가 계속된다.
          const reader = await IdbSlotDisk.open(name, size);
          await late.write(12288, [fill(3)]);
          await late.flush();
          out.lateStillWrites = await readByte(reader, 12288);
          reader.close();
          late.close();
          early.close();
        } finally {
          await deleteDatabase(name).catch(() => {});
        }
        return out;
      });
      console.log('fence', JSON.stringify(result));
      expect(result.earlyWroteBeforeTakeover).toBe(1);
      expect(result.lateSawEarlyData).toBe(1);
      expect(String(result.earlyFlush)).toContain('Another window took over this disk');
      expect(result.lateWrote).toBe(2);
      expect(result.slotTheEarlyOwnerTried, 'the fenced write was not stored').toBe(0);
      expect(result.lateStillWrites).toBe(3);
    } finally {
      await chrome.end('SIGKILL');
    }
  });
});

test('a changed block fails only the read that needs it', async () => {
  await withProfile('storage-tamper', async (profile) => {
    let chrome = await Chrome.start(profile);
    try {
      let s = await openSandbox(chrome);
      await sh(s.guest, 'head -c 1048576 /dev/urandom > /home/agent/target.bin; head -c 1048576 /dev/urandom > /home/agent/other.bin; chown agent:agent /home/agent/*.bin; sync');
      const other = await digest(s, '/home/agent/other.bin');
      const extent = longestExtent(await sh(s.guest, 'filefrag -v -b4096 /home/agent/target.bin'));
      // 64 KiB 블록 b는 4 KiB 단위로 16b..16b+15 칸이다. 파일 구간 안에 통째로 든 블록을 고른다.
      const block = Math.ceil(extent.start / 16);
      expect((block + 1) * 16 - 1).toBeLessThanOrEqual(extent.end);
      console.log('tamper_target', JSON.stringify({ extent, block, slot: block + 1 }));
      await saveNow(s.page);
      await chrome.end('SIGTERM');

      chrome = await Chrome.start(profile);
      const prep = await chrome.newPage();
      await prep.goto(origin + '/image/manifest.json');
      await flipByteInSlot(prep, block + 1);
      await prep.close();

      s = await openSandbox(chrome);
      // 다른 파일은 그대로 읽히고, 변조된 블록을 지나는 읽기만 실패한다.
      expect(await digest(s, '/home/agent/other.bin')).toBe(other);
      await expect(sh(s.guest, 'cat /home/agent/target.bin > /dev/null')).rejects.toThrow(/Input\/output error/);
      expect(await digest(s, '/home/agent/other.bin')).toBe(other);
      const notice = s.page.locator('[data-notice="cannot-open"]');
      await expect(notice).toBeVisible();
      await expect(s.page.locator('canvas')).toBeVisible();
      await noPageErrors(s);
    } finally {
      await chrome.end('SIGKILL');
    }
  });
});

test('two users on one host get separate disks', async () => {
  await withProfile('storage-users', async (profile) => {
    let chrome = await Chrome.start(profile);
    try {
      const open = async (subject: string) => openSandbox(chrome, { subject, displayName: subject });
      let s = await open('alice');
      await sh(s.guest, 'echo from-alice > /home/agent/who && chown agent:agent /home/agent/who');
      await saveNow(s.page);
      await chrome.end('SIGTERM');

      chrome = await Chrome.start(profile);
      s = await open('bob');
      expect(await sh(s.guest, 'ls /home/agent')).toBe('');
      await sh(s.guest, 'echo from-bob > /home/agent/who && chown agent:agent /home/agent/who');
      await saveNow(s.page);
      const stored = await inspectStorage(s.page);
      const homes = stored.disks.filter((d) => d.name.endsWith('-home'));
      console.log('user_databases', JSON.stringify(stored.disks.map((d) => d.name)));
      expect(homes).toHaveLength(2);
      expect(new Set(homes.map((d) => d.name)).size).toBe(2);
      // 이름에는 사용자 이름이 그대로 나오지 않는다.
      expect(stored.disks.some((d) => /alice|bob/.test(d.name))).toBe(false);
      await chrome.end('SIGTERM');

      chrome = await Chrome.start(profile);
      s = await open('alice');
      expect(await sh(s.guest, 'cat /home/agent/who')).toBe('from-alice\n');
      await chrome.end('SIGTERM');
      chrome = await Chrome.start(profile);
      s = await open('bob');
      expect(await sh(s.guest, 'cat /home/agent/who')).toBe('from-bob\n');
      await noPageErrors(s);
    } finally {
      await chrome.end('SIGKILL');
    }
  });
});

test('reset asks for the sandbox name and then removes every disk of the user', async () => {
  await withProfile('storage-reset', async (profile) => {
    const chrome = await Chrome.start(profile);
    try {
      const s = await openSandbox(chrome, { subject: 'carol', displayName: 'Carol Test' });
      await sh(s.guest, 'echo keep-me > /home/agent/x && chown agent:agent /home/agent/x');
      await saveNow(s.page);
      const before = await inspectStorage(s.page);
      expect(before.disks.map((d) => d.name.replace(/^sbx-[0-9a-f]{32}-/, '')).sort()).toEqual(['home', expect.stringMatching(/^system-/)]);
      await s.page.locator('[data-action="storage"]').click();
      await s.page.locator('[data-action="reset"]').click();
      const dialog = s.page.locator('[data-dialog="reset"]');
      await expect(dialog).toBeVisible();
      const confirm = dialog.getByRole('button', { name: 'Reset sandbox' });
      await expect(confirm).toBeDisabled();
      await dialog.getByRole('textbox').fill('carol');
      await expect(confirm).toBeDisabled();
      await dialog.getByRole('textbox').fill('Carol Test');
      await expect(confirm).toBeEnabled();
      // 취소하면 아무것도 지워지지 않는다.
      await dialog.getByRole('button', { name: 'Cancel' }).click();
      await expect(dialog).toBeHidden();
      expect(await sh(s.guest, 'cat /home/agent/x')).toBe('keep-me\n');
      await s.page.locator('[data-action="storage"]').click();
      await s.page.locator('[data-action="reset"]').click();
      await dialog.getByRole('textbox').fill('Carol Test');
      await Promise.all([s.page.waitForNavigation({ waitUntil: 'load', timeout: 60_000 }), confirm.click()]);
      await expect(s.page.getByRole('status').first()).toHaveText('Ready', { timeout: 200_000 });
      const guest = await inspectGuest(s.page);
      await expect(sh(guest, 'cat /home/agent/x')).rejects.toThrow(/No such file/);
      expect(mountReport(s.logs).created).toBe(true);
      const after = await inspectStorage(s.page);
      // 지운 뒤 새로 만든 디스크라 처음 상태와 같은 크기로 시작한다.
      expect(after.disks).toHaveLength(2);
      await noPageErrors(s);
    } finally {
      await chrome.end('SIGKILL');
    }
  });
});

test('usage is shown, the browser is asked to keep the data, and a full disk is announced', async () => {
  await withProfile('storage-capacity', async (profile) => {
    const chrome = await Chrome.start(profile);
    try {
      const s = await openSandbox(chrome, { settings: { diskSizeMiB: 1024 } });
      const persisted = await s.page.evaluate(() => navigator.storage.persisted());
      // 거절되면 저장 단추에 표시가 붙고 말풍선이 지워질 수 있다고 알린다(화면 위에 안내 상자를 얹지 않는다).
      const refused = s.page.locator('[data-indicator="persist-refused"]');
      await expect(refused).toHaveCount(persisted ? 0 : 1, { timeout: 30_000 });
      if (!persisted) {
        await s.page.locator('[data-action="storage"]').hover();
        await expect(s.page.locator('[data-slot="tooltip-content"]', { hasText: 'may clear saved data' })).toBeVisible({ timeout: 10_000 });
        await s.page.mouse.move(700, 500);
      }
      await s.page.locator('[data-action="storage"]').click();
      const panel = s.page.locator('[data-panel="storage"]');
      await expect(panel.locator('[data-fact="disk"]')).toHaveText(/^[\d.,]+ (MB|GB) of [\d.,]+ (MB|GB) used$/, { timeout: 30_000 });
      await expect(panel.locator('[data-fact="browser"]')).toHaveText(/^[\d.,]+ (B|KB|MB|GB) of [\d.,]+ (MB|GB) used$/);
      const persistence = panel.locator('[data-fact="persistence"]');
      await expect(persistence).toHaveAttribute('data-state', persisted ? 'granted' : 'refused');
      console.log('persistence', JSON.stringify({ persisted, text: await persistence.innerText() }));
      console.log('disk_fact', await panel.locator('[data-fact="disk"]').innerText(), 'browser_fact', await panel.locator('[data-fact="browser"]').innerText());
      await s.page.keyboard.press('Escape');

      // 디스크를 채운다. agent 계정은 예약 공간을 쓰지 못해 남은 양이 0이 되면 쓰기가 실패한다.
      await sh(s.guest, 'dd if=/dev/zero of=/home/agent/fill bs=1M count=2000 2>/dev/null; true', 'agent', 300_000);
      await saveNow(s.page);
      const full = s.page.locator('[data-notice="full"]');
      await expect(full).toBeVisible({ timeout: 30_000 });
      await expect(full).toContainText('Sandbox disk full');
      // 공간을 비우면 안내가 사라진다.
      await sh(s.guest, 'rm /home/agent/fill', 'agent');
      await saveNow(s.page);
      await expect(full).toHaveCount(0, { timeout: 30_000 });
      await noPageErrors(s);
    } finally {
      await chrome.end('SIGKILL');
    }
  });
});

test('the page saves on an interval and when the window is hidden', async () => {
  await withProfile('storage-sync', async (profile) => {
    let chrome = await Chrome.start(profile);
    try {
      let s = await openSandbox(chrome, { settings: { syncIntervalSeconds: 3 } });
      await s.page.locator('[data-action="storage"]').click();
      const stamp = s.page.locator('[data-fact="saved"]');
      const times: number[] = [];
      for (let i = 0; i < 3; i++) {
        await expect(stamp).not.toHaveAttribute('data-time', times.at(-1)?.toString() ?? 'none', { timeout: 20_000 });
        await expect(stamp).toHaveAttribute('data-time', /^\d+$/);
        times.push(Number(await stamp.getAttribute('data-time')));
      }
      console.log('interval_saves_ms_apart', JSON.stringify(times.slice(1).map((t, i) => t - times[i])));
      for (let i = 1; i < times.length; i++) expect(times[i] - times[i - 1]).toBeGreaterThanOrEqual(2500);
      await chrome.end('SIGTERM');

      // 주기를 길게 두면 숨김으로 바뀔 때에만 저장이 일어난다.
      chrome = await Chrome.start(profile);
      s = await openSandbox(chrome, { settings: { syncIntervalSeconds: 600 } });
      await s.page.locator('[data-action="storage"]').click();
      const stamp2 = s.page.locator('[data-fact="saved"]');
      await expect(stamp2).toHaveAttribute('data-time', '');
      await sh(s.guest, 'echo hidden-save > /home/agent/h && chown agent:agent /home/agent/h');
      await s.page.evaluate(() => {
        Object.defineProperty(document, 'visibilityState', { value: 'hidden', configurable: true });
        document.dispatchEvent(new Event('visibilitychange'));
      });
      await expect(stamp2).toHaveAttribute('data-time', /^\d+$/, { timeout: 20_000 });
      await noPageErrors(s);
    } finally {
      await chrome.end('SIGKILL');
    }
  });
});

// 게스트 안에서 쿠키를 심는 작은 서버(포트 80). 호스트의 서버는 게스트가 닿지 못하게 막혀 있어 게스트 안에서 돌린다.
const cookieServer = `require("http").createServer((req, res) => {
  const has = /sbx=1/.test(req.headers.cookie || "");
  res.setHeader("Content-Type", "text/html");
  if (!has) res.setHeader("Set-Cookie", "sbx=1; Max-Age=86400; Path=/");
  res.end("<title>" + (has ? "cookie-present" : "first-visit") + "</title>ok");
}).listen(80, "127.0.0.1");`;

// 게스트 Chromium의 주 프로세스(`--type=`이 없는 것)에만 TERM을 보내고 모두 끝날 때까지 기다린다.
const stopBrowserScript = `main=$(ps -u browser -o pid=,args= | grep "/usr/lib/chromium/chromium " | grep -v -e "--type=" -e grep | head -1 | awk '{print $1}')
test -n "$main" && kill -TERM $main
for i in $(seq 1 100); do pgrep -u browser -x chromium >/dev/null || exit 0; sleep 0.2; done
exit 1`;

// 실행 중인 Chromium이 실제로 쓰는 프로필 폴더. 에이전트 데몬이 session.start의 keepLogins로 고른 자리이므로 상태 파일이 아니라 프로세스 인자에서 읽는다.
async function chromiumProfile(s: Sandbox): Promise<string> {
  const line = await sh(s.guest, "for p in $(pgrep -u browser -f remote-debugging-pipe); do tr '\\0' '\\n' < /proc/$p/cmdline | grep -m1 '^--user-data-dir='; done | head -1");
  const match = line.trim().match(/^--user-data-dir=(.+)$/);
  if (!match) throw Error('No Chromium process with a profile folder: ' + JSON.stringify(line));
  return match[1];
}

async function startCookieSite(s: Sandbox) {
  await sh(s.guest, `cat > /tmp/cookie-site.js <<'JS'\n${cookieServer}\nJS\nsetsid node /tmp/cookie-site.js >/dev/null 2>&1 &`);
  await s.page.waitForTimeout(1500);
}

test('site logins stay only when the host keeps them', async () => {
  for (const keep of [false, true]) {
    await withProfile('storage-logins', async (profile) => {
      let chrome = await Chrome.start(profile);
      try {
        let s = await openSandbox(chrome, { settings: { keepLogins: keep } });
        const profileDir = await chromiumProfile(s);
        expect(profileDir).toBe(keep ? '/home/browser/.config/sandboxer-profile' : '/run/sandboxer-browser/profile');
        await settle(s.page);
        await startCookieSite(s);
        await visit(s.page, 'http://localhost/');
        await waitForTitle(s, 'first-visit');
        // 같은 세션 안에서 다시 열면 쿠키가 있다. 이 시험이 쿠키를 심고 읽는 길이 맞다는 증거다.
        await visit(s.page, 'http://localhost/');
        await waitForTitle(s, 'cookie-present');
        // Chromium은 쿠키를 30초마다 프로필에 쓴다. 파일에 쓰인 것을 확인한 뒤(끝내는 순서에 기대지 않고) 브라우저를 끝내고 저장한다.
        await sh(s.guest, `for i in $(seq 1 120); do grep -q sbx ${profileDir}/Default/Cookies && exit 0; sleep 1; done; exit 1`, 'root', 150_000);
        await sh(s.guest, stopBrowserScript);
        const stored = await sh(s.guest, `grep -c sbx ${profileDir}/Default/Cookies || true`);
        console.log('keep_logins', keep, 'cookie_rows_with_name_after_stop', stored.trim());
        await saveNow(s.page);
        await chrome.end('SIGTERM');

        chrome = await Chrome.start(profile);
        s = await openSandbox(chrome, { settings: { keepLogins: keep } });
        await settle(s.page);
        console.log('keep_logins', keep, 'after_restart', JSON.stringify(await sh(s.guest, `ls -la ${profileDir}/Default/Cookies; grep -c sbx ${profileDir}/Default/Cookies; cat /run/sandboxer-storage/state.json | head -c 600`).catch((e) => String(e))));
        await startCookieSite(s);
        await visit(s.page, 'http://localhost/');
        // 켬이면 이전 세션의 쿠키를 가져오고, 끔이면 프로필이 메모리라 비어 있다.
        const title = await waitForTitle(s, keep ? 'cookie-present' : 'first-visit');
        console.log('keep_logins', keep, 'title_after_restart', title);
        await noPageErrors(s);
      } finally {
        await chrome.end('SIGKILL');
      }
    });
  }
});

// 이미지 갱신 시험은 서로 다른 두 이미지가 필요하다. 시험이 자기 서버를 SANDBOXER_ORIGIN 다음 포트에 직접 띄운다.
//   SANDBOXER_IMAGE_DIR=<이미지 A 폴더> SANDBOXER_IMAGE_DIR_B=<이미지 B 폴더> npx playwright test --config web/test/playwright.config.ts storage.spec.ts -g "image update"
// 서버 A로 연 데이터를 같은 포트의 서버 B(다른 이미지)로 다시 연다. 출처가 같아야 IndexedDB가 이어진다.
const imageA = process.env.SANDBOXER_IMAGE_DIR;
const imageB = process.env.SANDBOXER_IMAGE_DIR_B;
const repository = fileURLToPath(new URL('../../', import.meta.url));
const updatePort = Number(new URL(origin).port) + 1;
const updateOrigin = `http://127.0.0.1:${updatePort}`;

async function startServer(binary: string, imageDir: string): Promise<ChildProcess> {
  const server = spawn(binary, ['dev', '--image-dir', imageDir, '--web-dir', join(repository, 'web', 'dist'), '--listen', `127.0.0.1:${updatePort}`], { cwd: repository, stdio: 'ignore' });
  for (let attempt = 0; attempt < 100; attempt++) {
    if (await fetch(`${updateOrigin}/image/manifest.json`).then((r) => r.ok, () => false)) return server;
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
  server.kill('SIGKILL');
  throw Error('The test server did not start');
}

async function stopServer(server: ChildProcess) {
  if (server.exitCode === null) {
    const gone = once(server, 'exit');
    server.kill('SIGTERM');
    await gone;
  }
}

const imageId = async (dir: string) => JSON.parse(await readFile(join(dir, 'manifest.json'), 'utf8')).imageSha256 as string;

// dpkg가 보는 꾸러미 상태. 설치돼 있으면 "ii "다.
const packageStatus = "dpkg-query -W -f='${db:Status-Abbrev}' cowsay";

// 게스트가 마지막으로 꾸러미를 설치한 일(표식 파일)을 읽는다.
async function packageReport(s: Sandbox) {
  const marker = JSON.parse(await sh(s.guest, 'cat /var/lib/sandboxer/packages.json')) as { report: { installed: Record<string, string[]>; skipped: Record<string, string[]> } };
  return marker.report;
}

test('an image update keeps /home, drops the system layer and installs the host packages again', async () => {
  test.skip(!imageA || !imageB, 'set SANDBOXER_IMAGE_DIR and SANDBOXER_IMAGE_DIR_B to two different built images');
  test.setTimeout(1_800_000);
  const [idA, idB] = [await imageId(imageA!), await imageId(imageB!)];
  expect(idA).not.toBe(idB);
  const work = await mkdtemp(join(process.env.TEST_OUTPUT_DIR || tmpdir(), 'storage-update-'));
  const binary = join(work, 'sandboxer');
  await promisify(execFile)('go', ['build', '-o', binary, './cmd/sandboxer'], { cwd: repository });
  const dev = { settings: { packages: { debian: ['cowsay'] } } };
  let server = await startServer(binary, imageA!);
  try {
    await withProfile('storage-update', async (profile) => {
      let chrome = await Chrome.start(profile);
      try {
        let s = await openSandbox(chrome, dev, undefined, true, updateOrigin);
        const first = await packageReport(s);
        console.log('first_start_ms', s.readyMs, 'packages', JSON.stringify(first));
        expect(first.installed.debian).toEqual(['cowsay']);
        expect(await sh(s.guest, packageStatus)).toBe('ii ');
        await sh(s.guest, 'echo home-data > /home/agent/keep && chown agent:agent /home/agent/keep && echo system-data > /etc/sandboxer-system-mark');
        await saveNow(s.page);
        await chrome.end('SIGTERM');

        // 같은 이미지로 다시 열면 이미 설치돼 있어 건너뛴다.
        chrome = await Chrome.start(profile);
        s = await openSandbox(chrome, dev, undefined, true, updateOrigin);
        const again = await packageReport(s);
        console.log('same_image_restart_ms', s.readyMs, 'packages', JSON.stringify(again));
        expect(again.installed.debian).toEqual([]);
        expect(again.skipped.debian).toEqual(['cowsay']);
        expect(await sh(s.guest, 'cat /etc/sandboxer-system-mark')).toBe('system-data\n');
        const namesA = (await inspectStorage(s.page)).disks.map((d) => d.name);
        expect(namesA.some((n) => n.endsWith('-system-' + idA.slice(0, 16)))).toBe(true);

        // 서버가 새 이미지를 내면 열려 있는 창이 알려 준다. 다시 불러오라는 안내다.
        await stopServer(server);
        server = await startServer(binary, imageB!);
        await s.page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
        const newer = s.page.locator('[data-notice="newer-image"]');
        await expect(newer).toBeVisible({ timeout: 30_000 });
        await expect(newer).toContainText('Your files are kept');
        await chrome.end('SIGTERM');

        // 새 이미지로 열기: 홈은 그대로, 시스템 층은 새로 시작, 꾸러미는 다시 설치.
        chrome = await Chrome.start(profile);
        s = await openSandbox(chrome, dev, undefined, true, updateOrigin);
        const updated = await packageReport(s);
        console.log('after_update_ms', s.readyMs, 'packages', JSON.stringify(updated));
        expect(await sh(s.guest, 'cat /home/agent/keep')).toBe('home-data\n');
        await expect(sh(s.guest, 'cat /etc/sandboxer-system-mark')).rejects.toThrow(/No such file/);
        expect(updated.installed.debian).toEqual(['cowsay']);
        expect(await sh(s.guest, packageStatus)).toBe('ii ');
        const namesB = (await inspectStorage(s.page)).disks.map((d) => d.name);
        console.log('databases_after_update', JSON.stringify(namesB));
        expect(namesB.some((n) => n.endsWith('-system-' + idB.slice(0, 16)))).toBe(true);
        expect(namesB.some((n) => n.endsWith('-system-' + idA.slice(0, 16)))).toBe(false);
        expect(namesB.filter((n) => n.endsWith('-home'))).toHaveLength(1);
        await noPageErrors(s);
      } finally {
        await chrome.end('SIGKILL');
      }
    });
  } finally {
    await stopServer(server);
    await rm(work, { recursive: true, force: true });
  }
});

// 1 GB를 쓰고 같은 값으로 읽히는지 본다(S0은 게스트 /data 1000000000 B를 쓰고 sync까지 33.869초).
test('a 1 GB write is saved with encryption and reads back the same', async () => {
  test.setTimeout(1_800_000);
  await withProfile('storage-gb', async (profile) => {
    let chrome = await Chrome.start(profile);
    try {
      let s = await openSandbox(chrome);
      await sh(s.guest, 'head -c 1000000 /dev/urandom > /tmp/chunk && chown agent:agent /tmp/chunk');
      const begin = Date.now();
      await sh(s.guest, 'i=0; while [ $i -lt 1000 ]; do cat /tmp/chunk; i=$((i+1)); done > /home/agent/big.bin && chown agent:agent /home/agent/big.bin', 'root', 900_000);
      const written = Date.now();
      await saveNow(s.page);
      const saved = Date.now();
      expect(await sh(s.guest, 'stat -c %s /home/agent/big.bin')).toBe('1000000000\n');
      const hashStart = Date.now();
      const hash = await digest(s, '/home/agent/big.bin');
      console.log('gb_write', JSON.stringify({ bytes: 1_000_000_000, guest_write_ms: written - begin, sync_ms: saved - written, write_and_sync_ms: saved - begin, read_hash_ms: Date.now() - hashStart }));
      await chrome.end('SIGTERM');

      chrome = await Chrome.start(profile);
      s = await openSandbox(chrome);
      const readStart = Date.now();
      expect(await digest(s, '/home/agent/big.bin')).toBe(hash);
      console.log('gb_read_after_reopen', JSON.stringify({ read_hash_ms: Date.now() - readStart, ready_ms: s.readyMs }));
      const stored = await inspectStorage(s.page);
      console.log('gb_stored', JSON.stringify(stored.disks));
      await noPageErrors(s);
    } finally {
      await chrome.end('SIGKILL');
    }
  });
});

test('a full browser storage is announced and the sandbox keeps running', async () => {
  await withProfile('storage-quota', async (profile) => {
    const chrome = await Chrome.start(profile);
    let faults: StorageFaults | undefined;
    try {
      const s = await openSandbox(chrome, {}, undefined, true, origin, async (page) => { faults = await injectStorageFaults(page); });
      await faults!.fail(true);
      await sh(s.guest, 'head -c 1000000 /dev/urandom > /tmp/chunk');
      await sh(s.guest, 'i=0; while [ $i -lt 100 ]; do cat /tmp/chunk; i=$((i+1)); done > /home/agent/big.bin; true', 'root', 600_000);
      await s.page.locator('[data-action="storage"]').click();
      await s.page.locator('[data-action="save-now"]').click();
      await s.page.keyboard.press('Escape');
      const notice = s.page.locator('[data-notice="quota"]');
      await expect(notice).toBeVisible({ timeout: 120_000 });
      await expect(notice).toContainText('Browser storage full');
      console.log('quota_notice', JSON.stringify(await notice.innerText()));
      // 페이지는 응답한다. 게스트도 계속 명령에 답하고 페이지 오류는 없다.
      await expect(s.page.locator('canvas')).toBeVisible();
      expect(await sh(s.guest, 'echo alive')).toBe('alive\n');
      expect(s.logs.some((l) => /quota/i.test(l))).toBe(true);
      expect(s.errors).toEqual([]);
    } finally {
      faults?.close();
      await chrome.end('SIGKILL');
    }
  });
});

// 화면 캡처: 초기화 대화상자, 열 수 없음 안내, 용량 표시를 밝은 테마, 다크 테마, 390 px 폭으로 찍는다.
const captureDir = process.env.CAPTURE_DIR;
const views = [
  { name: 'light', view: { width: 1440, height: 900, colorScheme: 'light' as const } },
  { name: 'dark', view: { width: 1440, height: 900, colorScheme: 'dark' as const } },
  { name: 'narrow', view: { width: 390, height: 844, colorScheme: 'light' as const } },
];

test('captures of the reset dialog, the cannot-open notice and the usage panel', async () => {
  test.skip(!captureDir, 'set CAPTURE_DIR to an external directory');
  await mkdir(captureDir!, { recursive: true });
  for (const { name, view } of views) {
    await withProfile('storage-capture', async (profile) => {
      let chrome = await Chrome.start(profile);
      try {
        let s = await openSandbox(chrome, { subject: 'dana', displayName: 'Dana Example', key: 'capture-one' }, view);
        await settle(s.page);
        await sh(s.guest, 'head -c 30000000 /dev/urandom > /home/agent/report.bin && chown agent:agent /home/agent/report.bin');
        await saveNow(s.page);
        await s.page.locator('[data-action="storage"]').click();
        await expect(s.page.locator('[data-fact="disk"]')).toHaveText(/of .* used/);
        await expect(s.page.locator('[data-fact="browser"]')).toHaveText(/of .* used/);
        await s.page.waitForTimeout(500);
        await s.page.screenshot({ path: join(captureDir!, `storage-usage-${name}.png`) });
        await s.page.locator('[data-action="reset"]').click();
        const dialog = s.page.locator('[data-dialog="reset"]');
        await expect(dialog).toBeVisible();
        await dialog.getByRole('textbox').fill('Dana Example');
        await s.page.waitForTimeout(500);
        await s.page.screenshot({ path: join(captureDir!, `storage-reset-${name}.png`) });
        await noPageErrors(s);
        await chrome.end('SIGTERM');

        chrome = await Chrome.start(profile);
        s = await openSandbox(chrome, { subject: 'dana', displayName: 'Dana Example', key: 'capture-two' }, view, false);
        await expect(s.page.locator('[data-notice="cannot-open"]')).toBeVisible({ timeout: 60_000 });
        await s.page.waitForTimeout(500);
        await s.page.screenshot({ path: join(captureDir!, `storage-cannot-open-${name}.png`) });
        await noPageErrors(s);
      } finally {
        await chrome.end('SIGKILL');
      }
    });
  }
});
