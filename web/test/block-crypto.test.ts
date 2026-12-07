import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  BLOCK_SIZE, GRAIN, SLOT_SIZE, StorageDiskError, importHostKey, inspectDisk, logicalSize, openEncryptedDisk, rawSizeFor,
  type DiskEvent, type RawDisk,
} from '../src/storage/block-crypto.ts';

// 메모리 위에서 4 KiB 칸 단위로 움직이는 가짜 아래 디스크. flush 전에는 "저장된" 사본에 반영하지 않는다.
class MemoryDisk implements RawDisk {
  size: number;
  data: Uint8Array;
  saved: Uint8Array;
  flushSeq = 0;
  persistent = true;
  discards: Array<[number, number]> = [];
  constructor(size: number) {
    this.size = size;
    this.data = new Uint8Array(size);
    this.saved = new Uint8Array(size);
  }
  read(off: number, views: Uint8Array[]) {
    for (const v of views) { v.set(this.data.subarray(off, off + v.length)); off += v.length; }
  }
  write(off: number, views: Uint8Array[]) {
    for (const v of views) { this.data.set(v, off); off += v.length; }
  }
  flush() { this.saved.set(this.data); this.flushSeq++; }
  discard(off: number, len: number) { this.discards.push([off, len]); this.data.fill(0, off, off + len); }
  // 탭이 죽은 뒤 다시 열리는 저장소: 마지막 flush까지의 내용만 남는다.
  survivor() {
    const next = new MemoryDisk(this.size);
    next.data.set(this.saved);
    next.saved.set(this.saved);
    return next;
  }
}

const blocks = 8;
const diskSize = rawSizeFor(blocks * BLOCK_SIZE);
const key = (fill: number) => importHostKey(new Uint8Array(32).fill(fill));

// 시험이 재현되도록 고정 시드의 난수로 채운다.
function prng(seed: number) {
  let s = seed >>> 0;
  return () => { s = (Math.imul(s, 1664525) + 1013904223) >>> 0; return s; };
}
function bytes(n: number, seed: number) {
  const next = prng(seed);
  const out = new Uint8Array(n);
  for (let i = 0; i < n; i++) out[i] = next() >>> 24;
  return out;
}
async function open(raw: MemoryDisk, k: CryptoKey | null, extra: { role?: string; cacheBlocks?: number; onEvent?: (e: DiskEvent) => void } = {}) {
  return openEncryptedDisk(raw, { base: k, role: extra.role ?? 'home', cacheBlocks: extra.cacheBlocks, onEvent: extra.onEvent });
}
const rawSlot = (raw: MemoryDisk, block: number) => raw.data.slice((block + 1) * SLOT_SIZE, (block + 2) * SLOT_SIZE);
const contains = (hay: Uint8Array, needle: Uint8Array) => Buffer.from(hay).includes(Buffer.from(needle));

test('size math: one header slot, 68 KiB slots, 4 KiB aligned', () => {
  assert.equal(SLOT_SIZE % GRAIN, 0);
  assert.equal(SLOT_SIZE, 69632);
  assert.equal(rawSizeFor(blocks * BLOCK_SIZE), (blocks + 1) * SLOT_SIZE);
  assert.equal(logicalSize(rawSizeFor(blocks * BLOCK_SIZE)), blocks * BLOCK_SIZE);
  assert.equal(logicalSize(SLOT_SIZE - 1), 0);
});

test('a new disk reads as zeros and reports that it was created', async () => {
  const raw = new MemoryDisk(diskSize);
  const { disk, created } = await open(raw, await key(1));
  assert.equal(created, true);
  assert.equal(disk.size, blocks * BLOCK_SIZE);
  const out = new Uint8Array(BLOCK_SIZE * 2 + 10).fill(7);
  await disk.read(BLOCK_SIZE - 5, [out]);
  assert.ok(out.every((b) => b === 0));
});

test('data written across blocks, at odd offsets and in several views reads back the same', async () => {
  const raw = new MemoryDisk(diskSize);
  const { disk } = await open(raw, await key(1), { cacheBlocks: 3 });
  const reference = new Uint8Array(disk.size);
  const next = prng(42);
  for (let round = 0; round < 60; round++) {
    const off = next() % (disk.size - 1);
    const len = Math.min(1 + (next() % (BLOCK_SIZE * 2 + 5000)), disk.size - off);
    const data = bytes(len, round + 100);
    const cut = next() % (len + 1);
    await disk.write(off, [data.subarray(0, cut), data.subarray(cut)]);
    reference.set(data, off);
    if (round % 7 === 0) await disk.flush();
  }
  const whole = new Uint8Array(disk.size);
  await disk.read(0, [whole]);
  assert.deepEqual(whole, reference);
  // 다시 열어도(마지막 flush 뒤) 같다.
  await disk.flush();
  const again = await open(raw.survivor(), await key(1));
  const reread = new Uint8Array(again.disk.size);
  await again.disk.read(0, [reread]);
  assert.deepEqual(reread, reference);
});

test('plaintext never reaches the lower disk', async () => {
  const raw = new MemoryDisk(diskSize);
  const { disk } = await open(raw, await key(1));
  const marker = new TextEncoder().encode('PLAINTEXT-MARKER-0123456789-abcdefghij');
  const payload = new Uint8Array(BLOCK_SIZE * 3);
  for (let i = 0; i < payload.length; i += marker.length) payload.set(marker.subarray(0, Math.min(marker.length, payload.length - i)), i);
  await disk.write(0, [payload]);
  await disk.flush();
  assert.equal(contains(raw.data, marker.subarray(0, 16)), false);
  assert.equal(contains(raw.saved, marker.subarray(0, 16)), false);
});

test('the same block written twice gets a fresh IV and different ciphertext', async () => {
  const raw = new MemoryDisk(diskSize);
  const { disk } = await open(raw, await key(1));
  const data = bytes(BLOCK_SIZE, 5);
  const seen: Uint8Array[] = [];
  for (let i = 0; i < 5; i++) {
    await disk.write(0, [data]);
    await disk.flush();
    seen.push(rawSlot(raw, 0));
  }
  const ivs = new Set(seen.map((slot) => Buffer.from(slot.subarray(0, 12)).toString('hex')));
  assert.equal(ivs.size, 5);
  const bodies = new Set(seen.map((slot) => Buffer.from(slot.subarray(12, 64)).toString('hex')));
  assert.equal(bodies.size, 5);
  assert.equal(disk.stats.sealed, 5);
});

test('a wrong key is refused when the disk is opened and nothing is written', async () => {
  const raw = new MemoryDisk(diskSize);
  const { disk } = await open(raw, await key(1));
  await disk.write(0, [bytes(100, 1)]);
  await disk.flush();
  const before = raw.data.slice();
  await assert.rejects(open(raw, await key(2)), (e: StorageDiskError) => e.code === 'wrong-key');
  assert.deepEqual(raw.data, before);
  // 같은 열쇠라도 역할이 다르면 다른 열쇠가 유도되어 열리지 않는다.
  await assert.rejects(open(raw, await key(1), { role: 'system' }), (e: StorageDiskError) => e.code === 'wrong-key');
  await open(raw, await key(1));
});

test('a changed block fails only that read', async () => {
  const raw = new MemoryDisk(diskSize);
  const events: DiskEvent[] = [];
  const first = await open(raw, await key(1));
  for (let i = 0; i < 4; i++) await first.disk.write(i * BLOCK_SIZE, [bytes(BLOCK_SIZE, i + 1)]);
  await first.disk.flush();
  raw.data[(2 + 1) * SLOT_SIZE + 5000] ^= 0x01; // 블록 2의 암호문 한 비트
  const { disk } = await open(raw, await key(1), { onEvent: (e) => events.push(e) });
  const out = new Uint8Array(BLOCK_SIZE);
  for (const good of [0, 1, 3]) {
    await disk.read(good * BLOCK_SIZE, [out]);
    assert.deepEqual(out, bytes(BLOCK_SIZE, good + 1), 'block ' + good);
  }
  await assert.rejects(disk.read(2 * BLOCK_SIZE, [out]), (e: StorageDiskError) => e.code === 'corrupt' && e.block === 2);
  assert.deepEqual(events.map((e) => [e.type, e.block]), [['corrupt', 2]]);
  // 한 번 실패해도 디스크는 계속 쓸 수 있고, 이웃 블록은 그대로다.
  await disk.read(3 * BLOCK_SIZE, [out]);
  assert.deepEqual(out, bytes(BLOCK_SIZE, 4));
  // 블록 전체를 새로 쓰면 그 블록은 다시 쓸 수 있다.
  await disk.write(2 * BLOCK_SIZE, [bytes(BLOCK_SIZE, 99)]);
  await disk.read(2 * BLOCK_SIZE, [out]);
  assert.deepEqual(out, bytes(BLOCK_SIZE, 99));
  // 일부만 고쳐 쓰려면 옛 내용을 열어야 하므로 변조된 블록에서는 실패한다.
  raw.data[(0 + 1) * SLOT_SIZE + 9] ^= 0x80;
  const again = await open(raw, await key(1));
  await assert.rejects(again.disk.write(10, [new Uint8Array(4)]), (e: StorageDiskError) => e.code === 'corrupt');
});

test('the block number is authenticated: swapping two slots opens neither', async () => {
  const raw = new MemoryDisk(diskSize);
  const first = await open(raw, await key(1));
  await first.disk.write(0, [bytes(BLOCK_SIZE, 1)]);
  await first.disk.write(BLOCK_SIZE, [bytes(BLOCK_SIZE, 2)]);
  await first.disk.flush();
  const a = rawSlot(raw, 0);
  const b = rawSlot(raw, 1);
  raw.data.set(b, SLOT_SIZE);
  raw.data.set(a, 2 * SLOT_SIZE);
  const { disk } = await open(raw, await key(1));
  const out = new Uint8Array(BLOCK_SIZE);
  await assert.rejects(disk.read(0, [out]), (e: StorageDiskError) => e.code === 'corrupt');
  await assert.rejects(disk.read(BLOCK_SIZE, [out]), (e: StorageDiskError) => e.code === 'corrupt');
});

test('the disk id is authenticated: a block copied from another disk with the same key does not open', async () => {
  const k = await key(1);
  const one = new MemoryDisk(diskSize);
  const two = new MemoryDisk(diskSize);
  const a = await open(one, k);
  await open(two, k);
  await a.disk.write(0, [bytes(BLOCK_SIZE, 3)]);
  await a.disk.flush();
  two.data.set(rawSlot(one, 0), SLOT_SIZE);
  const { disk } = await open(two, k);
  assert.notDeepEqual(a.disk.diskId, disk.diskId);
  await assert.rejects(disk.read(0, [new Uint8Array(16)]), (e: StorageDiskError) => e.code === 'corrupt');
});

test('a damaged header is refused as a wrong key or a format error, never opened', async () => {
  const raw = new MemoryDisk(diskSize);
  await open(raw, await key(1));
  const mutated = new MemoryDisk(diskSize);
  mutated.data.set(raw.data);
  mutated.data[70] ^= 1; // 봉인된 메타
  await assert.rejects(open(mutated, await key(1)), (e: StorageDiskError) => e.code === 'wrong-key');
  const diskIdChanged = new MemoryDisk(diskSize);
  diskIdChanged.data.set(raw.data);
  diskIdChanged.data[30] ^= 1; // 디스크 id는 열쇠 유도와 추가 인증 데이터에 모두 쓰인다
  await assert.rejects(open(diskIdChanged, await key(1)), (e: StorageDiskError) => e.code === 'wrong-key');
  const badMagic = new MemoryDisk(diskSize);
  badMagic.data.set(raw.data);
  badMagic.data[0] = 0x41;
  await assert.rejects(open(badMagic, await key(1)), (e: StorageDiskError) => e.code === 'format');
});

test('zero blocks stay empty slots and discard releases the lower storage', async () => {
  const raw = new MemoryDisk(diskSize);
  const { disk } = await open(raw, await key(1));
  await disk.write(0, [bytes(BLOCK_SIZE * 2, 8)]);
  await disk.flush();
  assert.ok(!rawSlot(raw, 0).every((b) => b === 0));
  await disk.discard(0, BLOCK_SIZE);
  assert.deepEqual(raw.discards, [[SLOT_SIZE, SLOT_SIZE]]);
  const out = new Uint8Array(BLOCK_SIZE * 2);
  await disk.read(0, [out]);
  assert.ok(out.subarray(0, BLOCK_SIZE).every((b) => b === 0));
  assert.deepEqual(out.subarray(BLOCK_SIZE), bytes(BLOCK_SIZE * 2, 8).subarray(BLOCK_SIZE));
  // 일부만 지우면 그 칸만 0이 된다.
  await disk.writeZeroes(BLOCK_SIZE + 100, 50);
  await disk.read(BLOCK_SIZE, [out.subarray(0, 200)]);
  assert.ok(out.subarray(100, 150).every((b) => b === 0));
  // 0으로 덮어쓴 블록은 봉인하지 않고 빈 슬롯으로 내려가며, 아래 저장소의 그 레코드도 돌려받는다.
  const sealed = disk.stats.sealed;
  await disk.write(BLOCK_SIZE, [new Uint8Array(BLOCK_SIZE)]);
  await disk.flush();
  assert.ok(rawSlot(raw, 1).every((b) => b === 0));
  assert.deepEqual(raw.discards.at(-1), [2 * SLOT_SIZE, SLOT_SIZE]);
  assert.equal(disk.stats.sealed, sealed);
});

test('writes reach the lower disk only on flush or eviction; a crash keeps the last flush', async () => {
  const raw = new MemoryDisk(diskSize);
  const { disk } = await open(raw, await key(1), { cacheBlocks: 2 });
  await disk.write(0, [bytes(BLOCK_SIZE, 1)]);
  await disk.flush();
  const survivedFlush = raw.survivor();
  await disk.write(BLOCK_SIZE, [bytes(BLOCK_SIZE, 2)]);
  // 아직 flush 전: 저장된 사본에는 없다.
  const crashed = await open(raw.survivor(), await key(1));
  const out = new Uint8Array(BLOCK_SIZE);
  await crashed.disk.read(BLOCK_SIZE, [out]);
  assert.ok(out.every((b) => b === 0));
  await crashed.disk.read(0, [out]);
  assert.deepEqual(out, bytes(BLOCK_SIZE, 1));
  assert.deepEqual(survivedFlush.saved, raw.survivor().saved);
  // 캐시보다 많은 블록을 쓰면 쫓겨난 블록이 아래 디스크에 먼저 내려가고, 읽으면 같은 값이다.
  for (let i = 2; i < 6; i++) await disk.write(i * BLOCK_SIZE, [bytes(BLOCK_SIZE, i + 1)]);
  assert.ok(disk.stats.sealed >= 3);
  for (let i = 1; i < 6; i++) {
    await disk.read(i * BLOCK_SIZE, [out]);
    assert.deepEqual(out, bytes(BLOCK_SIZE, i + 1), 'block ' + i);
  }
});

test('flush counters and persistence are those of the lower disk', async () => {
  const raw = new MemoryDisk(diskSize);
  const { disk } = await open(raw, await key(1));
  assert.equal(disk.persistent, true);
  const before = disk.flushSeq!;
  await disk.flush();
  assert.equal(disk.flushSeq, before! + 1);
  await disk.whenFlushed(before!);
});

test('concurrent requests are serialized in the order they were issued', async () => {
  const raw = new MemoryDisk(diskSize);
  const { disk } = await open(raw, await key(1), { cacheBlocks: 2 });
  const jobs: Promise<unknown>[] = [];
  for (let i = 0; i < 20; i++) jobs.push(disk.write(10, [new Uint8Array([i])]));
  jobs.push(disk.flush());
  await Promise.all(jobs);
  const out = new Uint8Array(1);
  await disk.read(10, [out]);
  assert.equal(out[0], 19);
});

test('accesses beyond the end and bad offsets are refused', async () => {
  const raw = new MemoryDisk(diskSize);
  const { disk } = await open(raw, await key(1));
  await assert.rejects(disk.read(disk.size - 1, [new Uint8Array(2)]), (e: StorageDiskError) => e.code === 'range');
  await assert.rejects(disk.write(-1, [new Uint8Array(1)]), (e: StorageDiskError) => e.code === 'range');
  await assert.rejects(disk.write(Number.NaN, [new Uint8Array(1)]), (e: StorageDiskError) => e.code === 'range');
  await disk.read(disk.size - 2, [new Uint8Array(2)]);
});

test('a failed request does not block the next one', async () => {
  const raw = new MemoryDisk(diskSize);
  const { disk } = await open(raw, await key(1));
  const bad = disk.read(disk.size, [new Uint8Array(1)]);
  const good = disk.write(0, [new Uint8Array([9])]);
  await assert.rejects(bad);
  await good;
  const out = new Uint8Array(1);
  await disk.read(0, [out]);
  assert.equal(out[0], 9);
});

test('without encryption the layout is the same but nothing is sealed; the modes are not mixed', async () => {
  const raw = new MemoryDisk(diskSize);
  const { disk, created } = await open(raw, null);
  assert.equal(created, true);
  assert.equal(disk.encrypted, false);
  await disk.write(0, [new TextEncoder().encode('visible')]);
  await disk.flush();
  assert.ok(contains(raw.data, new TextEncoder().encode('visible')));
  const again = await open(raw.survivor(), null);
  const out = new Uint8Array(7);
  await again.disk.read(0, [out]);
  assert.equal(new TextDecoder().decode(out), 'visible');
  await assert.rejects(open(raw, await key(1)), (e: StorageDiskError) => e.code === 'format');
  const sealed = new MemoryDisk(diskSize);
  await open(sealed, await key(1));
  await assert.rejects(open(sealed, null), (e: StorageDiskError) => e.code === 'format');
});

test('the host key must be 32 bytes', async () => {
  assert.throws(() => importHostKey(new Uint8Array(16)), (e: StorageDiskError) => e.code === 'format');
});

test('the derived key is not extractable and the host key cannot be exported', async () => {
  const base = await key(3);
  assert.equal(base.extractable, false);
  await assert.rejects(crypto.subtle.exportKey('raw', base));
});

test('a disk that is too small is refused', async () => {
  await assert.rejects(open(new MemoryDisk(SLOT_SIZE), await key(1)), (e: StorageDiskError) => e.code === 'format');
});

test('a new disk is seeded before its header is written; a failed seed leaves no header', async () => {
  const raw = new MemoryDisk(diskSize);
  let cleared = 0;
  (raw as RawDisk & { clear?: () => void }).clear = () => { cleared++; raw.data.fill(0); };
  const k = await key(1);
  const initial = bytes(BLOCK_SIZE + 100, 77);
  await assert.rejects(
    openEncryptedDisk(raw, {
      base: k, role: 'system',
      seed: async (disk) => {
        await disk.write(0, [initial]);
        await disk.flush();
        throw new Error('stopped while seeding');
      },
    }),
    /stopped while seeding/,
  );
  // 머리가 없으니 다음 열기는 처음부터 다시 만든다. 앞 시도의 슬롯은 지워진다.
  assert.ok(rawSlot(raw, 0).some((b) => b !== 0), 'the aborted attempt left a slot behind');
  const { disk, created } = await openEncryptedDisk(raw, {
    base: k, role: 'system',
    seed: async (d) => { await d.write(5, [new Uint8Array([1, 2, 3])]); },
  });
  assert.equal(created, true);
  assert.equal(cleared, 2);
  const out = new Uint8Array(8);
  await disk.read(0, [out]);
  assert.deepEqual([...out], [0, 0, 0, 0, 0, 1, 2, 3]);
  const again = await openEncryptedDisk(raw.survivor(), { base: k, role: 'system' });
  assert.equal(again.created, false);
});

test('inspecting a disk tells new, ok, wrong key and format without writing anything', async () => {
  const raw = new MemoryDisk(diskSize);
  const before = raw.data.slice();
  assert.equal(await inspectDisk(raw, { base: await key(1), role: 'home' }), 'new');
  assert.deepEqual(raw.data, before);
  await open(raw, await key(1));
  const written = raw.data.slice();
  assert.equal(await inspectDisk(raw, { base: await key(1), role: 'home' }), 'ok');
  assert.equal(await inspectDisk(raw, { base: await key(2), role: 'home' }), 'wrong-key');
  assert.equal(await inspectDisk(raw, { base: null, role: 'home' }), 'format');
  raw.data[0] = 0x41;
  assert.equal(await inspectDisk(raw, { base: await key(1), role: 'home' }), 'format');
  raw.data[0] = 0x53;
  assert.deepEqual(raw.data, written);
});
