import { expect, test, type Page } from '@playwright/test';
import { deriveDiskKey, secretBytes } from '../../../sdk/src/crypto.ts';
import type { Development } from '../../../examples/minimal-host/src/dev.ts';
import { GRAIN, SLOT_SIZE, decodeHostKey, importHostKey, inspectDisk, type RawDisk } from '../../src/storage/block-crypto.ts';
import { pairHash } from '../../src/storage/names.ts';
import { inspectGuest } from '../session.ts';
import { inspectStorage } from '../storage.ts';
import { openBrowser, openSandbox, signIn, startEnvironment, waitReady } from './session.ts';

// 호스트에서 연 세션이 호스트가 준 디스크 열쇠로 암호화된 디스크를 열고, 사용자마다 디스크 데이터베이스 이름이 갈리고,
// 호스트가 정한 설정(사이트 로그인 유지, 꾸러미)이 게스트에 닿는지 본다. 비밀값을 시험이 정해 두어 열쇠를 시험에서도 같은 식으로 도출한다.
const SUBJECT_SECRET = 'storage-spec-subject-secret-0123456789abcdef';
const DISK_KEY_SECRET = 'storage-spec-disk-key-secret-0123456789abcdef';

let dev: Development;
test.beforeAll(async () => {
  dev = await startEnvironment('host-storage', {
    portBase: 18130,
    host: {
      subjectSecret: SUBJECT_SECRET,
      diskKeySecret: DISK_KEY_SECRET,
      sdk: { settings: (user) => (user.id === 'user:alice' ? { keepLogins: true, syncIntervalSeconds: 5, packages: { debian: ['cowsay'] } } : {}) },
    },
  });
});
test.afterAll(async () => { await dev?.stop(); });

// IndexedDB의 슬롯 0(디스크 머리)을 읽어 시험이 직접 열어 본다. 열쇠가 맞으면 'ok', 틀리면 'wrong-key'다.
async function headerRecord(page: Page, database: string): Promise<Uint8Array> {
  const bytes = await page.evaluate(async (name) => {
    const db = await new Promise<IDBDatabase>((resolve, reject) => {
      const open = indexedDB.open(name);
      open.onsuccess = () => resolve(open.result);
      open.onerror = () => reject(open.error);
    });
    try {
      const value = await new Promise<Uint8Array | undefined>((resolve, reject) => {
        const get = db.transaction('slots', 'readonly').objectStore('slots').get(0);
        get.onsuccess = () => resolve(get.result as Uint8Array | undefined);
        get.onerror = () => reject(get.error);
      });
      return value ? Array.from(value) : [];
    } finally {
      db.close();
    }
  }, database);
  return Uint8Array.from(bytes);
}

function rawOf(record: Uint8Array): RawDisk {
  return {
    size: SLOT_SIZE,
    read(off, views) { views[0].set(record.subarray(off, off + views[0].length)); },
    write() { throw Error('read only'); },
  };
}

const keyOf = (subject: string) => importHostKey(decodeHostKey(deriveDiskKey(secretBytes('diskKeySecret', DISK_KEY_SECRET), dev.host.hostId, subject)));

// 실행 중인 게스트 Chromium이 실제로 쓰는 프로필 폴더(데몬이 session.start의 keepLogins로 고른 자리).
const chromiumProfile = "for p in $(pgrep -u browser -f remote-debugging-pipe); do tr '\\0' '\\n' < /proc/$p/cmdline | grep -m1 '^--user-data-dir='; done | head -1";

test('a host session opens the disks with the host key, two users get two sets of disk names, and the host settings reach the guest', async () => {
  const browser = await openBrowser();
  try {
    // 한 브라우저(한 출처의 IndexedDB)에서 두 사용자가 차례로 연다: 데이터베이스 이름이 정말 갈리는지 한 목록에서 본다.
    // 호스트 화면의 로그인 쿠키는 브라우저 하나에 하나뿐이다. 앞 사용자의 창이 시작 왕복을 마친(Ready) 뒤 쿠키를 비우고 다음 사용자가 로그인한다
    // (열려 있는 샌드박스 창은 시작 뒤 호스트 쿠키를 쓰지 않는다).
    const hostA = await browser.open();
    await signIn(hostA, dev.host.url, 'alice');
    const sandboxA = await openSandbox(hostA);
    await waitReady(sandboxA);
    // 호스트 화면은 1초마다 상태를 묻는다. 쿠키를 비운 뒤 다음 로그인 전에 그 요청이 걸리면 401이 콘솔 오류로 남으므로 먼저 닫는다
    // (샌드박스 창은 호스트 화면 없이 계속 돈다).
    await hostA.close();
    await browser.context.clearCookies();
    const hostB = await browser.open();
    await signIn(hostB, dev.host.url, 'bob');
    const sandboxB = await openSandbox(hostB);
    await waitReady(sandboxB);

    const [alice, bob] = [dev.host.host.sessionForUser('user:alice')!, dev.host.host.sessionForUser('user:bob')!];
    expect(alice.subject).not.toBe(bob.subject);

    // 칸 이름(M4)과 디스크 이름(M5)은 같은 (호스트, subject) 해시 하나다.
    const slots = [await sandboxA.locator('main').getAttribute('data-slot'), await sandboxB.locator('main').getAttribute('data-slot')];
    expect(slots).toEqual([await pairHash(dev.host.hostId, alice.subject), await pairHash(dev.host.hostId, bob.subject)]);
    expect(slots[0]).not.toBe(slots[1]);

    const stored = (await inspectStorage(sandboxA)).disks.map((d) => d.name).sort();
    const named = (slot: string) => stored.filter((n) => n.startsWith(`sbx-${slot}-`));
    expect(named(slots[0]!)).toEqual([`sbx-${slots[0]}-home`, expect.stringMatching(new RegExp(`^sbx-${slots[0]}-system-[0-9a-f]{16}$`))]);
    expect(named(slots[1]!)).toEqual([`sbx-${slots[1]}-home`, expect.stringMatching(new RegExp(`^sbx-${slots[1]}-system-[0-9a-f]{16}$`))]);
    expect(stored, 'only the two users\' disks').toHaveLength(4);
    // 이름에는 호스트 id도 subject도 사용자 이름도 없다.
    for (const forbidden of [dev.host.hostId, alice.subject, bob.subject, 'alice', 'bob']) expect(stored.join(' ')).not.toContain(forbidden);

    // 디스크는 호스트가 준 열쇠로 열린다: 시험이 같은 식으로 도출한 열쇠는 맞고, 다른 사용자의 열쇠는 틀리다.
    const [keyAlice, keyBob] = [await keyOf(alice.subject), await keyOf(bob.subject)];
    const homeA = await headerRecord(sandboxA, `sbx-${slots[0]}-home`);
    const systemA = await headerRecord(sandboxA, named(slots[0]!)[1]!);
    expect(homeA.length, 'the header was written').toBeGreaterThanOrEqual(GRAIN);
    expect(await inspectDisk(rawOf(homeA), { base: keyAlice, role: 'home' })).toBe('ok');
    expect(await inspectDisk(rawOf(systemA), { base: keyAlice, role: 'system' })).toBe('ok');
    expect(await inspectDisk(rawOf(homeA), { base: keyBob, role: 'home' })).toBe('wrong-key');
    expect(await inspectDisk(rawOf(homeA), { base: null, role: 'home' }), 'not a plain disk').toBe('format');
    const homeB = await headerRecord(sandboxA, `sbx-${slots[1]}-home`);
    expect(await inspectDisk(rawOf(homeB), { base: keyBob, role: 'home' })).toBe('ok');
    expect(await inspectDisk(rawOf(homeB), { base: keyAlice, role: 'home' })).toBe('wrong-key');

    // 게스트의 /home은 그 데이터 디스크다(호스트의 에이전트가 같은 게스트에서 읽는다).
    for (const session of [alice, bob]) {
      expect((await session.exec({ shell: `awk '$2=="/home" {print $1, $3}' /proc/mounts` })).stdout.toString().trim()).toBe('/dev/wdc ext4');
    }

    // 호스트가 정한 설정: alice는 꾸러미와 사이트 로그인 유지를 받고, bob은 아무것도 받지 않는다.
    const [guestA, guestB] = [await inspectGuest(sandboxA), await inspectGuest(sandboxB)];
    expect(await guestA.exec('dpkg-query', ['-W', '-f=${db:Status-Abbrev}', 'cowsay'], '', 'root')).toBe('ii ');
    await expect(guestB.exec('dpkg-query', ['-W', '-f=${db:Status-Abbrev}', 'cowsay'], '', 'root')).rejects.toThrow();
    expect((await guestA.exec('sh', ['-c', chromiumProfile], '', 'root')).trim()).toBe('--user-data-dir=/home/browser/.config/sandboxer-profile');
    expect((await guestB.exec('sh', ['-c', chromiumProfile], '', 'root')).trim()).toBe('--user-data-dir=/run/sandboxer-browser/profile');

    expect(browser.problems).toEqual([]);
  } finally {
    await browser.close();
  }
});
