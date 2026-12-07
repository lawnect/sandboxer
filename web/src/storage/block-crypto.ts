// 데이터 디스크의 블록 암호화 래퍼. 아래 디스크(IndexedDB)에 쓰기 전에 64 KiB 블록마다 AES-256-GCM으로 봉인한다.
//
// ## 목적
// - 브라우저 저장소에 평문이 닿지 않게 한다. 열쇠는 호스트가 주고 페이지는 저장하지 않는다.
// - 열쇠가 틀렸거나 블록이 바뀐 것을 그 블록을 읽는 때 알아챈다. 크래시 대신 그 읽기만 실패시킨다.
//
// ## 파이프라인
// 게스트 블록 요청 → [EncryptedDisk] 읽기·쓰기 → (캐시) → 블록 봉인·열기 → 아래 디스크(CowDisk)
// 만들기·열기는 [openEncryptedDisk]: 머리(슬롯 0) 읽기 → 열쇠 확인 → 디스크 생성 여부 돌려줌
//
// ## 디스크 배치
// - 논리 디스크는 64 KiB 블록의 나열이다. 블록 i는 물리 슬롯 i+1에 저장된다. 슬롯 0은 머리다.
// - 슬롯은 68 KiB(64 KiB + 4 KiB)다. 아래 디스크의 4 KiB 칸 경계에 맞춰야 한 슬롯을 쓰는 일이 이웃 슬롯을 건드리지 않는다.
// - 슬롯의 앞에서부터 `IV(12) | 암호문(64 KiB) | 태그(16)`을 놓고 나머지는 0이다. IV와 태그를 암호문 옆에 두므로
//   한 번의 쓰기로 셋이 함께 저장된다(아래 디스크가 한 번의 flush로 원자적으로 저장한다).
// - 슬롯 전체가 0이면 한 번도 쓰이지 않은(또는 버려진) 블록이며 0으로 읽힌다. 오버헤드는 6.25%다.
// - 머리(4 KiB): `SBXDISK1 | 판 | 암호 번호 | 블록 크기 | 예약 | 디스크 id(32) | 메타 길이 | 봉인된 메타`.
//   메타는 같은 열쇠로 봉인되어 있어 열쇠가 맞는지 데이터를 읽기 전에 알 수 있다.
//
// ## 불변식
// - 새 디스크는 처음 내용을 모두 저장한 뒤 머리를 맨 마지막에 쓴다. 머리가 없는 디스크는 늘 새 디스크로 다시 만든다.
// - 쓸 때마다 새 96비트 무작위 IV를 쓴다. 같은 블록을 두 번 써도 IV와 암호문이 다르다.
// - 추가 인증 데이터는 `디스크 id | 블록 번호`다. 블록을 다른 자리나 다른 디스크로 옮기면 열리지 않는다.
// - 블록 열쇠는 호스트 열쇠에서 HKDF로 디스크마다(디스크 id와 역할을 섞어) 유도한 AES 열쇠이며 꺼낼 수 없다(extractable=false).
// - 읽기 실패는 그 블록 읽기만 실패시키고 이웃 블록은 정상이다. 캐시는 성공한 블록만 담는다.
// - 모든 요청은 한 줄로 직렬화한다. 캐시에 쌓인 쓰기는 flush나 쫓겨날 때 아래 디스크로 내려가고, flush가 끝나야 지속된다.
// - 한계: 블록 단위 변조와 자리 바꿈은 막지만, 같은 블록의 옛 버전으로 되돌리기(롤백)와 블록을 0으로 지우기는 막지 못한다.

export const BLOCK_SIZE = 65536;
export const GRAIN = 4096;
export const SLOT_SIZE = BLOCK_SIZE + GRAIN;
const IV_BYTES = 12;
const TAG_BYTES = 16;
const DISK_ID_BYTES = 32;
const MAGIC = 'SBXDISK1';
const FORMAT_VERSION = 1;
const FIXED_HEADER = 60;
// 아래 디스크의 flags 값(SDK의 F_FLUSH, F_DISCARD, F_WRITE_ZEROES와 같다).
const F_FLUSH = 2;
const F_DISCARD = 4;
const F_WRITE_ZEROES = 8;

// quota는 브라우저 저장소가 가득 찬 경우, io는 그 밖의 저장소 오류다.
// WebCrypto는 SharedArrayBuffer가 아닌 버퍼만 받는다. 암호화에 넘기는 바이트는 이 형으로 둔다.
type Bytes = Uint8Array<ArrayBuffer>;

export type DiskErrorCode = 'wrong-key' | 'format' | 'corrupt' | 'range' | 'quota' | 'io';

// 사람 말로 바꾸는 쪽(페이지)이 코드로 갈라 쓰게 코드를 붙인 실패다.
export class StorageDiskError extends Error {
  code: DiskErrorCode;
  block?: number;
  constructor(code: DiskErrorCode, message: string, block?: number) {
    super(message);
    this.name = 'StorageDiskError';
    this.code = code;
    this.block = block;
  }
}

// 아래 디스크가 갖춰야 하는 모양. SDK의 BlockDevice 중 필요한 부분만 적었다.
export interface RawDisk {
  size: number;
  read(off: number, views: Uint8Array[]): void | Promise<void>;
  write(off: number, views: Uint8Array[]): unknown;
  flush?(): unknown;
  discard?(off: number, len: number): unknown;
  // 새 디스크를 만들기 직전에 옛 슬롯을 모두 지운다(만들다 멈춘 흔적이 남지 않게).
  clear?(): unknown;
  readonly persistent?: boolean;
  readonly flushSeq?: number;
  whenFlushed?(after: number): Promise<void>;
}

export type DiskEvent = { type: 'corrupt'; block: number; reason: string };

export type OpenOptions = {
  // 호스트 열쇠로 만든 HKDF 열쇠. null이면 봉인하지 않는다(호스트가 암호화를 끈 경우).
  base: CryptoKey | null;
  // 같은 호스트 열쇠로 여는 디스크를 가르는 이름. 열쇠 유도에 섞인다.
  role: string;
  // 캐시에 둘 블록 수. 기본 64(4 MiB).
  cacheBlocks?: number;
  onEvent?: (event: DiskEvent) => void;
  random?: (bytes: Bytes) => void;
  now?: () => Date;
  // 새 디스크일 때 머리를 쓰기 전에 돈다. 처음 내용(서식이 든 틀 등)을 여기서 채운다. 실패하면 머리가 없어 다음에 새 디스크로 다시 만든다.
  seed?: (disk: EncryptedDisk) => Promise<void>;
};

const encoder = new TextEncoder();
const decoder = new TextDecoder();

// 호스트 프로토콜의 열쇠(base64url 43자)를 32바이트로 푼다. 부른 쪽이 CryptoKey를 만든 뒤 이 바이트를 지운다.
export function decodeHostKey(text: string): Uint8Array {
  if (!/^[A-Za-z0-9_-]{43}$/.test(text)) throw new StorageDiskError('format', 'The disk key must be 43 base64url characters');
  const binary = atob(text.replaceAll('-', '+').replaceAll('_', '/') + '=');
  return Uint8Array.from(binary, (c) => c.charCodeAt(0));
}

// 호스트가 준 32바이트 열쇠를 꺼낼 수 없는 HKDF 열쇠로 바꾼다. 부른 쪽은 원본 바이트를 곧바로 지운다.
export function importHostKey(raw: Uint8Array): Promise<CryptoKey> {
  if (raw.byteLength !== 32) throw new StorageDiskError('format', 'The disk key must be 32 bytes');
  return crypto.subtle.importKey('raw', raw.slice(), 'HKDF', false, ['deriveKey']);
}

function deriveBlockKey(base: CryptoKey, diskId: Uint8Array, role: string): Promise<CryptoKey> {
  return crypto.subtle.deriveKey(
    { name: 'HKDF', hash: 'SHA-256', salt: diskId.slice(), info: encoder.encode('sandboxer disk v1 ' + role) },
    base,
    { name: 'AES-GCM', length: 256 },
    false,
    ['encrypt', 'decrypt'],
  );
}

interface Cipher {
  readonly id: 0 | 1;
  // 평문 길이가 n일 때 슬롯 앞에 놓이는 길이.
  sealedLength(n: number): number;
  seal(plain: Bytes, aad: Bytes): Promise<Bytes>;
  open(sealed: Bytes, aad: Bytes): Promise<Bytes>;
}

function gcm(key: CryptoKey, random: (b: Bytes) => void): Cipher {
  return {
    id: 1,
    sealedLength: (n) => IV_BYTES + n + TAG_BYTES,
    async seal(plain, aad) {
      const iv = new Uint8Array(IV_BYTES);
      random(iv);
      const sealed = await crypto.subtle.encrypt({ name: 'AES-GCM', iv, additionalData: aad, tagLength: 128 }, key, plain);
      const out = new Uint8Array(IV_BYTES + sealed.byteLength);
      out.set(iv);
      out.set(new Uint8Array(sealed), IV_BYTES);
      return out;
    },
    async open(sealed, aad) {
      const iv = sealed.subarray(0, IV_BYTES);
      return new Uint8Array(await crypto.subtle.decrypt({ name: 'AES-GCM', iv, additionalData: aad, tagLength: 128 }, key, sealed.subarray(IV_BYTES)));
    },
  };
}

const plainCipher: Cipher = {
  id: 0,
  sealedLength: (n) => n,
  seal: async (plain) => plain.slice(),
  open: async (sealed) => sealed.slice(),
};

function isZero(bytes: Uint8Array): boolean {
  for (let i = 0; i < bytes.length; i++) if (bytes[i] !== 0) return false;
  return true;
}

function blockAAD(diskId: Uint8Array, index: number): Bytes {
  const aad = new Uint8Array(4 + DISK_ID_BYTES + 8);
  aad.set(encoder.encode('SBXB'));
  aad.set(diskId, 4);
  new DataView(aad.buffer).setBigUint64(4 + DISK_ID_BYTES, BigInt(index));
  return aad;
}

type Parsed = { cipher: number; blockSize: number; diskId: Bytes; fixed: Bytes; meta: Bytes };

function parseHeader(header: Uint8Array): Parsed {
  if (decoder.decode(header.subarray(0, 8)) !== MAGIC) throw new StorageDiskError('format', 'This is not a Sandboxer data disk');
  const view = new DataView(header.buffer, header.byteOffset, header.byteLength);
  if (view.getUint32(8) !== FORMAT_VERSION) throw new StorageDiskError('format', 'The data disk was written by another version');
  const blockSize = view.getUint32(16);
  if (blockSize !== BLOCK_SIZE) throw new StorageDiskError('format', 'The data disk uses another block size');
  const metaLength = view.getUint32(56);
  if (FIXED_HEADER + metaLength > header.length) throw new StorageDiskError('format', 'The data disk header is damaged');
  return {
    cipher: view.getUint32(12),
    blockSize,
    diskId: header.slice(24, 24 + DISK_ID_BYTES),
    fixed: header.slice(0, 56),
    meta: header.slice(FIXED_HEADER, FIXED_HEADER + metaLength),
  };
}

type Entry = { data: Bytes; dirty: boolean };

export type DiskStats = { reads: number; writes: number; flushes: number; sealed: number; opened: number; cacheHits: number; cacheMisses: number };

// 논리 디스크의 크기는 아래 디스크가 담을 수 있는 슬롯 수에서 머리 한 칸을 뺀 것이다.
export function logicalSize(rawSize: number): number {
  return Math.max(0, Math.floor(rawSize / SLOT_SIZE) - 1) * BLOCK_SIZE;
}

// 논리 크기를 담는 데 필요한 아래 디스크 크기.
export function rawSizeFor(logical: number): number {
  return (Math.ceil(logical / BLOCK_SIZE) + 1) * SLOT_SIZE;
}

export class EncryptedDisk {
  readonly size: number;
  readonly flags = F_FLUSH | F_DISCARD | F_WRITE_ZEROES;
  readonly stats: DiskStats = { reads: 0, writes: 0, flushes: 0, sealed: 0, opened: 0, cacheHits: 0, cacheMisses: 0 };
  readonly diskId: Uint8Array;
  readonly encrypted: boolean;
  readonly #raw: RawDisk;
  readonly #cipher: Cipher;
  readonly #capacity: number;
  readonly #onEvent: (event: DiskEvent) => void;
  readonly #cache = new Map<number, Entry>();
  #queue: Promise<unknown> = Promise.resolve();

  constructor(raw: RawDisk, cipher: Cipher, diskId: Uint8Array, options: Pick<OpenOptions, 'cacheBlocks' | 'onEvent'>) {
    this.#raw = raw;
    this.#cipher = cipher;
    this.diskId = diskId;
    this.encrypted = cipher.id === 1;
    this.size = logicalSize(raw.size);
    this.#capacity = Math.max(2, options.cacheBlocks ?? 64);
    this.#onEvent = options.onEvent ?? (() => {});
  }

  get persistent() { return this.#raw.persistent; }
  get flushSeq() { return this.#raw.flushSeq; }
  whenFlushed(after: number): Promise<void> { return this.#raw.whenFlushed ? this.#raw.whenFlushed(after) : Promise.resolve(); }

  // 요청마다 앞 요청이 끝난 뒤에 돈다. 앞 요청이 실패해도 다음 요청은 돈다.
  #serial<T>(task: () => Promise<T>): Promise<T> {
    const run = this.#queue.then(task, task);
    this.#queue = run.catch(() => {});
    return run;
  }

  read(off: number, views: Uint8Array[]): Promise<void> {
    return this.#serial(async () => {
      this.stats.reads++;
      this.#check(off, views.reduce((n, v) => n + v.length, 0));
      for (const view of views) {
        let done = 0;
        while (done < view.length) {
          const index = Math.floor(off / BLOCK_SIZE);
          const at = off % BLOCK_SIZE;
          const n = Math.min(BLOCK_SIZE - at, view.length - done);
          const entry = await this.#load(index);
          view.set(entry.data.subarray(at, at + n), done);
          off += n;
          done += n;
        }
      }
    });
  }

  write(off: number, views: Uint8Array[]): Promise<void> {
    return this.#serial(async () => {
      this.stats.writes++;
      this.#check(off, views.reduce((n, v) => n + v.length, 0));
      for (const view of views) {
        let done = 0;
        while (done < view.length) {
          const index = Math.floor(off / BLOCK_SIZE);
          const at = off % BLOCK_SIZE;
          const n = Math.min(BLOCK_SIZE - at, view.length - done);
          // 블록을 통째로 덮어쓰면 옛 내용을 읽을 필요가 없다. 읽지 못하는(변조된) 블록도 새로 쓸 수 있다.
          const entry = n === BLOCK_SIZE ? await this.#fresh(index) : await this.#load(index);
          entry.data.set(view.subarray(done, done + n), at);
          entry.dirty = true;
          off += n;
          done += n;
        }
      }
    });
  }

  // 쓰이지 않은 것으로 되돌린다. 블록을 통째로 덮는 범위는 슬롯을 비우고(저장소 공간도 돌려받는다) 나머지는 0으로 채운다.
  discard(off: number, len: number): Promise<void> { return this.#zero(off, len); }
  writeZeroes(off: number, len: number): Promise<void> { return this.#zero(off, len); }

  #zero(off: number, len: number): Promise<void> {
    return this.#serial(async () => {
      this.#check(off, len);
      const end = off + len;
      while (off < end) {
        const index = Math.floor(off / BLOCK_SIZE);
        const at = off % BLOCK_SIZE;
        const n = Math.min(BLOCK_SIZE - at, end - off);
        if (n === BLOCK_SIZE) {
          this.#cache.delete(index);
          await this.#clearSlot(index);
        } else {
          const entry = await this.#load(index);
          entry.data.fill(0, at, at + n);
          entry.dirty = true;
        }
        off += n;
      }
    });
  }

  // 슬롯을 0으로 되돌린다. 아래 디스크가 discard를 알면 레코드를 지워 저장소 공간을 돌려받는다.
  async #clearSlot(index: number) {
    const offset = (index + 1) * SLOT_SIZE;
    if (this.#raw.discard) await this.#raw.discard(offset, SLOT_SIZE);
    else await this.#raw.write(offset, [new Uint8Array(SLOT_SIZE)]);
  }

  // 캐시의 쓰기를 모두 내려보내고 아래 디스크를 flush한다. 이 약속이 끝나야 그때까지의 쓰기가 지속된다.
  flush(): Promise<void> {
    return this.#serial(async () => {
      this.stats.flushes++;
      await this.#persist([...this.#cache.entries()].filter(([, e]) => e.dirty).map(([i]) => i));
      await this.#raw.flush?.();
    });
  }

  #check(off: number, len: number) {
    if (!Number.isSafeInteger(off) || !Number.isSafeInteger(len) || off < 0 || len < 0 || off + len > this.size)
      throw new StorageDiskError('range', `Access beyond the end of the disk (offset ${off}, length ${len})`);
  }

  async #fresh(index: number): Promise<Entry> {
    const cached = this.#cache.get(index);
    if (cached) {
      this.#cache.delete(index);
      this.#cache.set(index, cached);
      return cached;
    }
    const entry = { data: new Uint8Array(BLOCK_SIZE), dirty: false };
    await this.#insert(index, entry);
    return entry;
  }

  async #load(index: number): Promise<Entry> {
    const cached = this.#cache.get(index);
    if (cached) {
      this.stats.cacheHits++;
      // 가장 최근에 쓴 칸으로 옮긴다.
      this.#cache.delete(index);
      this.#cache.set(index, cached);
      return cached;
    }
    this.stats.cacheMisses++;
    const slot = new Uint8Array(SLOT_SIZE);
    await this.#raw.read((index + 1) * SLOT_SIZE, [slot]);
    const sealed = slot.subarray(0, this.#cipher.sealedLength(BLOCK_SIZE));
    let data: Bytes;
    if (isZero(sealed)) data = new Uint8Array(BLOCK_SIZE);
    else {
      try {
        data = await this.#cipher.open(sealed, blockAAD(this.diskId, index));
      } catch (cause) {
        const reason = cause instanceof Error ? cause.message : String(cause);
        this.#onEvent({ type: 'corrupt', block: index, reason });
        throw new StorageDiskError('corrupt', `Block ${index} cannot be opened: it was changed or the key is wrong`, index);
      }
      this.stats.opened++;
    }
    const entry = { data, dirty: false };
    await this.#insert(index, entry);
    return entry;
  }

  async #insert(index: number, entry: Entry) {
    // 오래된 dirty 블록을 먼저 비운 뒤에 새 항목을 넣는다. 쓰기 실패 시 빈 0 블록이 캐시에 남아 기존 데이터를 가리지 않게 한다.
    while (this.#cache.size >= this.#capacity && !this.#cache.has(index)) {
      const [oldest, victim] = this.#cache.entries().next().value as [number, Entry];
      if (victim.dirty) await this.#persist([oldest]);
      this.#cache.delete(oldest);
    }
    this.#cache.set(index, entry);
  }

  // 쓰기가 쌓인 블록들을 봉인해 슬롯에 쓴다. 봉인은 여러 블록을 한꺼번에, 쓰기는 차례로 한다.
  async #persist(indices: number[]) {
    for (let from = 0; from < indices.length; from += 8) {
      const batch = indices.slice(from, from + 8);
      const slots = await Promise.all(batch.map(async (index) => {
        const entry = this.#cache.get(index)!;
        // 모두 0인 블록은 봉인하지 않는다. 슬롯을 비워(0으로 읽히는 블록과 같은 표현) 저장 공간도 쓰지 않는다.
        if (isZero(entry.data)) return undefined;
        const slot = new Uint8Array(SLOT_SIZE);
        slot.set(await this.#cipher.seal(entry.data, blockAAD(this.diskId, index)));
        this.stats.sealed++;
        return slot;
      }));
      for (let i = 0; i < batch.length; i++) {
        const slot = slots[i];
        if (slot) await this.#raw.write((batch[i] + 1) * SLOT_SIZE, [slot]);
        else await this.#clearSlot(batch[i]);
        this.#cache.get(batch[i])!.dirty = false;
      }
    }
  }
}

// 디스크를 연다. 머리가 비어 있으면 새 디스크로 만들고, 있으면 열쇠를 확인한다.
// 열쇠가 틀리면 'wrong-key', 알아볼 수 없으면 'format'으로 실패하며 아래 디스크에는 아무것도 쓰지 않는다.
export async function openEncryptedDisk(raw: RawDisk, options: OpenOptions): Promise<{ disk: EncryptedDisk; created: boolean }> {
  if (raw.size < SLOT_SIZE * 2) throw new StorageDiskError('format', 'The disk is too small');
  const random = options.random ?? ((b: Bytes) => { crypto.getRandomValues(b); });
  const header = new Uint8Array(GRAIN);
  await raw.read(0, [header]);
  if (isZero(header)) {
    await raw.clear?.();
    const diskId = new Uint8Array(DISK_ID_BYTES);
    random(diskId);
    const cipher = options.base ? gcm(await deriveBlockKey(options.base, diskId, options.role), random) : plainCipher;
    const meta = encoder.encode(JSON.stringify({ role: options.role, created: (options.now ?? (() => new Date()))().toISOString() }));
    const fixed = new Uint8Array(56);
    const view = new DataView(fixed.buffer);
    fixed.set(encoder.encode(MAGIC));
    view.setUint32(8, FORMAT_VERSION);
    view.setUint32(12, cipher.id);
    view.setUint32(16, BLOCK_SIZE);
    fixed.set(diskId, 24);
    const sealed = await cipher.seal(meta, fixed);
    if (FIXED_HEADER + sealed.length > GRAIN) throw new StorageDiskError('format', 'The disk header does not fit');
    const out = new Uint8Array(GRAIN);
    out.set(fixed);
    new DataView(out.buffer).setUint32(56, sealed.length);
    out.set(sealed, FIXED_HEADER);
    const disk = new EncryptedDisk(raw, cipher, diskId, options);
    if (options.seed) {
      await options.seed(disk);
      await disk.flush();
    }
    // 머리를 맨 마지막에 쓴다. 머리가 있으면 처음 내용이 모두 저장된 디스크라는 표지가 된다.
    await raw.write(0, [out]);
    await raw.flush?.();
    return { disk, created: true };
  }
  const { cipher, diskId } = await checkHeader(header, options, random);
  return { disk: new EncryptedDisk(raw, cipher, diskId, options), created: false };
}

// 머리를 읽어 열쇠가 맞는지 확인한다. 틀리면 wrong-key, 알아볼 수 없으면 format으로 던진다.
async function checkHeader(header: Uint8Array, options: Pick<OpenOptions, 'base' | 'role'>, random: (b: Bytes) => void) {
  const parsed = parseHeader(header);
  const wantsCipher = options.base ? 1 : 0;
  if (parsed.cipher !== wantsCipher) throw new StorageDiskError('format', parsed.cipher === 1 ? 'The data disk is encrypted' : 'The data disk is not encrypted');
  let cipher: Cipher = plainCipher;
  if (options.base) {
    cipher = gcm(await deriveBlockKey(options.base, parsed.diskId, options.role), random);
    try {
      await cipher.open(parsed.meta, parsed.fixed);
    } catch {
      throw new StorageDiskError('wrong-key', 'The data disk cannot be opened with this key');
    }
  }
  return { cipher, diskId: parsed.diskId };
}

// 디스크를 열지 않고(아무것도 쓰지 않고) 이 열쇠로 열 수 있는지만 본다. 머리가 비어 있으면 'new'(열면 새로 만든다).
export async function inspectDisk(raw: RawDisk, options: Pick<OpenOptions, 'base' | 'role'>): Promise<'new' | 'ok' | 'wrong-key' | 'format'> {
  const header = new Uint8Array(GRAIN);
  await raw.read(0, [header]);
  if (isZero(header)) return 'new';
  try {
    await checkHeader(header, options, (b) => crypto.getRandomValues(b));
    return 'ok';
  } catch (cause) {
    if (cause instanceof StorageDiskError && (cause.code === 'wrong-key' || cause.code === 'format')) return cause.code;
    throw cause;
  }
}
