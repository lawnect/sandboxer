import assert from 'node:assert/strict';
import { test } from 'node:test';
import { diskNames, pairHash } from '../src/storage/names.ts';
import { DISK_SIZE_MIB, SYNC_INTERVAL_SECONDS, type Settings } from '../../protocol/host.v1.ts';
import { decodeHostKey } from '../src/storage/block-crypto.ts';
import { defaultSettings, storageSettings } from '../src/storage/settings.ts';

const image = 'e5558a5188286bdbf924fc935e306b796368ff05796ab0e0b20b58c0bab985c5';

test('the names are stable hashes of the pair and hide the host and subject', async () => {
  const a = await diskNames('example-host', 'user-1', image);
  assert.deepEqual(a, await diskNames('example-host', 'user-1', image));
  assert.match(a.home, /^sbx-[0-9a-f]{32}-home$/);
  assert.equal(a.system, a.systemPrefix + image.slice(0, 16));
  assert.ok(![a.home, a.system, a.lock].some((n) => n.includes('example') || n.includes('user-1')));
});

test('different pairs never share a name, even when the parts shift between host and subject', async () => {
  const names = new Set<string>();
  for (const [host, subject] of [['ab', 'c'], ['a', 'bc'], ['', 'abc'], ['abc', ''], ['dev', 'dev'], ['dev', 'dev2'], ['dev2', 'dev']]) names.add(await pairHash(host, subject));
  assert.equal(names.size, 7);
});

test('the system disk name follows the image and the home disk does not', async () => {
  const one = await diskNames('h', 's', image);
  const two = await diskNames('h', 's', 'a'.repeat(64));
  assert.notEqual(one.system, two.system);
  assert.equal(one.systemPrefix, two.systemPrefix);
  assert.equal(one.home, two.home);
  await assert.rejects(diskNames('h', 's', 'not a hash'));
});

test('a missing setting takes its default and the lists are copied', () => {
  assert.deepEqual(storageSettings({}), defaultSettings);
  assert.equal(defaultSettings.syncIntervalSeconds, SYNC_INTERVAL_SECONDS.default);
  assert.equal(defaultSettings.diskSizeMiB, DISK_SIZE_MIB.default);
  const given: Settings = { keepLogins: true, syncIntervalSeconds: 5, diskSizeMiB: 2048, packages: { debian: ['curl'], pip: ['pandas'] } };
  const s = storageSettings(given);
  assert.deepEqual(s, { keepLogins: true, syncIntervalSeconds: 5, diskSizeMiB: 2048, packages: { debian: ['curl'], pip: ['pandas'], npm: [] } });
  // 호스트가 준 목록을 저장소가 바꿔도 맥락의 값은 그대로다.
  s.packages.debian.push('wget');
  assert.deepEqual(given.packages?.debian, ['curl']);
  assert.deepEqual(storageSettings({ keepLogins: false }).keepLogins, false);
});

test('the host key is 43 base64url characters that open to 32 bytes', () => {
  assert.deepEqual([...decodeHostKey('A'.repeat(43))], new Array(32).fill(0));
  const bytes = Uint8Array.from({ length: 32 }, (_, i) => 255 - i * 7);
  assert.deepEqual([...decodeHostKey(Buffer.from(bytes).toString('base64url'))], [...bytes]);
  for (const bad of ['', 'A'.repeat(42), 'A'.repeat(44), 'A'.repeat(42) + '+', 'A'.repeat(42) + '=']) assert.throws(() => decodeHostKey(bad), /43 base64url/, JSON.stringify(bad));
});
