// IndexedDB 위의 슬롯 디스크. 암호화 래퍼(block-crypto.ts)가 쓰는 가장 아래 저장소다.
//
// ## 목적
// - 68 KiB 슬롯 하나를 IndexedDB 레코드 하나로 저장한다. 슬롯(IV·암호문·태그)이 한 레코드라 쓰다 끊겨도 반만 저장되지 않는다.
// - flush가 끝난 쓰기는 브라우저 탭이 죽어도 남는다. 끝나기 전의 쓰기는 사라질 수 있으며 게스트 디스크가 지키는 약속과 같다.
//
// ## 파이프라인
// EncryptedDisk.read/write → [IdbSlotDisk] 쓰기 대기열(메모리) → 한 트랜잭션으로 레코드 쓰기 → flush가 끝나기를 기다림
// 열기: [IdbSlotDisk.open] 메타(크기) 읽기 → 크기를 늘렸으면 메타 갱신 → (claim이면) 소유 표식을 새로 써서 앞선 연결의 쓰기를 막음
//
// ## 불변식
// - 디스크는 줄어들지 않는다. 열 때 요청한 크기와 저장된 크기 중 큰 쪽을 쓴다.
// - 한 번에 하나의 트랜잭션만 쓴다. 쓰는 동안 들어온 쓰기는 다음 트랜잭션이 맡고, 읽기는 대기열과 쓰는 중인 묶음을 먼저 본다.
// - 트랜잭션이 실패하면(가득 참 포함) 쓰려던 슬롯은 대기열로 돌아가 다음 flush에서 다시 시도한다. 읽기는 계속 그 값을 본다.
// - flush는 대기열을 모두 저장한 뒤에만 끝나고, 그때 flushSeq가 오른다(SDK의 vm.sync()가 이 값을 기다린다).
// - 다른 연결이 이 데이터베이스를 지우려 하면(초기화) 연결을 닫아 길을 비킨다.
// - 쓰는 연결은 하나다. claim으로 연 연결은 소유 표식(meta의 `owner`)을 새로 쓰고, 쓰기 트랜잭션마다 그 표식이 자기 것인지 같은 트랜잭션 안에서
//   본다. 나중에 claim한 연결이 있으면 앞선 연결의 쓰기는 하나도 저장되지 않고 실패한다 — 호스트 흐름이 답하지 않는 창에서 소유를 빼앗아도
//   그 창의 게스트가 아직 살아 있어 같은 디스크를 쓰는 일이 없다. 읽기만 하는 연결(열쇠 확인)은 claim하지 않는다.

import { GRAIN, SLOT_SIZE, StorageDiskError, rawSizeFor, type RawDisk } from './block-crypto.ts';

const SLOTS = 'slots';
const META = 'meta';
const OWNER = 'owner';
// 쓰기 대기열이 이만큼 쌓이면 flush를 기다리지 않고 저장소에 내린다(메모리 한도).
const DRAIN_BYTES = 16 * 1024 * 1024;
const WRITE_BATCH = 64;

export type IdbFault = { code: 'quota' | 'io'; message: string };

function describe(cause: unknown): { name: string; message: string } {
  if (cause instanceof DOMException) return { name: cause.name, message: cause.message };
  if (cause instanceof Error) return { name: cause.name, message: cause.message };
  return { name: 'Error', message: String(cause) };
}

function fail(cause: unknown, what: string): StorageDiskError {
  const { name, message } = describe(cause);
  return new StorageDiskError(name === 'QuotaExceededError' ? 'quota' : 'io', `${what}: ${name}: ${message}`);
}

function request<T>(req: IDBRequest<T>): Promise<T> {
  return new Promise((resolve, reject) => {
    req.onsuccess = () => resolve(req.result);
    req.onerror = () => reject(req.error);
  });
}

function done(tx: IDBTransaction): Promise<void> {
  return new Promise((resolve, reject) => {
    tx.oncomplete = () => resolve();
    tx.onerror = () => reject(tx.error);
    tx.onabort = () => reject(tx.error ?? new DOMException('The transaction was aborted', 'AbortError'));
  });
}

function openDatabase(name: string): Promise<IDBDatabase> {
  return new Promise((resolve, reject) => {
    const open = indexedDB.open(name, 1);
    open.onupgradeneeded = () => {
      open.result.createObjectStore(SLOTS);
      open.result.createObjectStore(META);
    };
    open.onsuccess = () => resolve(open.result);
    open.onerror = () => reject(open.error);
    open.onblocked = () => reject(new DOMException('The database is blocked by another connection', 'InvalidStateError'));
  });
}

export class IdbSlotDisk implements RawDisk {
  readonly name: string;
  size: number;
  readonly persistent = true;
  flushSeq = 0;
  onFault: (fault: IdbFault) => void = () => {};
  readonly #db: IDBDatabase;
  // claim으로 열었을 때 이 연결의 소유 표식. 없으면 읽기 전용으로만 쓰인다(쓰기 검사가 없다).
  readonly #owner: string | undefined;
  #pending = new Map<number, Uint8Array>();
  #pendingBytes = 0;
  #inflight: Map<number, Uint8Array> | undefined;
  #chain: Promise<unknown> = Promise.resolve();
  #flushedSeq = 0;
  #waiters: Array<{ after: number; resolve: () => void }> = [];

  private constructor(name: string, db: IDBDatabase, size: number, owner?: string) {
    this.name = name;
    this.#db = db;
    this.size = size;
    this.#owner = owner;
    // 초기화가 이 데이터베이스를 지우려 하면 연결을 닫아 지우기가 막히지 않게 한다.
    db.onversionchange = () => db.close();
  }

  // logicalSize는 암호화 래퍼가 보여 줄 디스크 크기다. 저장된 크기가 더 크면 그 크기를 쓴다.
  // claim이면 이 연결이 디스크의 쓰기 소유자가 되고 앞선 소유자는 더 쓰지 못한다(VM 워커가 디스크를 열 때만 쓴다).
  // readOnly이면 메타데이터를 쓰지 않고 읽기 검사만 한다.
  static async open(name: string, logicalSize: number, options: { claim?: boolean; readOnly?: boolean } = {}): Promise<IdbSlotDisk> {
    let db: IDBDatabase;
    try {
      db = await openDatabase(name);
    } catch (cause) {
      throw fail(cause, `Cannot open the storage database ${name}`);
    }
    try {
      const tx = db.transaction(META, 'readonly');
      const stored = await request(tx.objectStore(META).get('size'));
      const wanted = rawSizeFor(logicalSize);
      const size = typeof stored === 'number' && stored > wanted ? stored : wanted;
      const owner = options.claim ? crypto.randomUUID() : undefined;
      if (!options.readOnly && (size !== stored || owner)) {
        const write = db.transaction(META, 'readwrite');
        if (size !== stored) write.objectStore(META).put(size, 'size');
        if (owner) write.objectStore(META).put(owner, OWNER);
        await done(write);
      }
      return new IdbSlotDisk(name, db, size, owner);
    } catch (cause) {
      db.close();
      throw fail(cause, `Cannot read the storage database ${name}`);
    }
  }

  // 이 데이터베이스의 슬롯 번호 → 레코드. 쓰기 대기열과 쓰는 중인 묶음을 먼저 본다.
  async #slot(index: number): Promise<Uint8Array | undefined> {
    const waiting = this.#pending.get(index) ?? this.#inflight?.get(index);
    if (waiting) return waiting;
    try {
      const tx = this.#db.transaction(SLOTS, 'readonly');
      const value = await request(tx.objectStore(SLOTS).get(index));
      return value instanceof Uint8Array ? value : undefined;
    } catch (cause) {
      throw fail(cause, `Cannot read slot ${index}`);
    }
  }

  async read(off: number, views: Uint8Array[]): Promise<void> {
    const total = views.reduce((n, v) => n + v.length, 0);
    this.#check(off, total);
    const out = new Uint8Array(total);
    let at = 0;
    while (at < total) {
      const index = Math.floor((off + at) / SLOT_SIZE);
      const inside = (off + at) % SLOT_SIZE;
      const n = Math.min(SLOT_SIZE - inside, total - at);
      const record = await this.#slot(index);
      if (record && inside < record.length) out.set(record.subarray(inside, Math.min(record.length, inside + n)), at);
      at += n;
    }
    let pos = 0;
    for (const view of views) {
      view.set(out.subarray(pos, pos + view.length));
      pos += view.length;
    }
  }

  // 쓰기는 메모리 대기열에 쌓고 곧 끝난다. 저장은 flush나 대기열이 한도를 넘을 때 일어난다.
  async write(off: number, views: Uint8Array[]): Promise<void> {
    const total = views.reduce((n, v) => n + v.length, 0);
    this.#check(off, total);
    if (off % GRAIN !== 0 || total % GRAIN !== 0) throw new StorageDiskError('range', `Unaligned write (offset ${off}, length ${total})`);
    const data = new Uint8Array(total);
    let pos = 0;
    for (const view of views) {
      data.set(view, pos);
      pos += view.length;
    }
    let at = 0;
    while (at < total) {
      const index = Math.floor((off + at) / SLOT_SIZE);
      const inside = (off + at) % SLOT_SIZE;
      const n = Math.min(SLOT_SIZE - inside, total - at);
      let record: Uint8Array;
      if (inside === 0 && n >= SLOT_SIZE) record = data.slice(at, at + n);
      else {
        // 슬롯의 일부만 쓰면 옛 내용 위에 덮는다. 슬롯 0(머리)처럼 짧은 레코드도 같은 길로 쓴다.
        const old = await this.#slot(index);
        const length = Math.max(old?.length ?? 0, inside + n);
        record = new Uint8Array(length);
        if (old) record.set(old.subarray(0, Math.min(old.length, length)));
        record.set(data.subarray(at, at + n), inside);
      }
      this.#queue(index, record);
      at += n;
    }
    if (this.#pendingBytes >= DRAIN_BYTES) void this.#drain().catch((cause) => this.#report(cause));
  }

  #queue(index: number, record: Uint8Array) {
    this.#pendingBytes += record.length - (this.#pending.get(index)?.length ?? 0);
    this.#pending.set(index, record);
  }

  discard(off: number, len: number): Promise<void> {
    // 암호화 래퍼가 슬롯 단위로만 부른다. 슬롯 전체를 비우는 요청이면 레코드를 지우고, 아니면 0으로 덮는다.
    if (off % SLOT_SIZE === 0 && len === SLOT_SIZE) {
      const index = off / SLOT_SIZE;
      this.#queue(index, new Uint8Array(0));
      return Promise.resolve();
    }
    return this.write(off, [new Uint8Array(len)]);
  }

  // 모든 슬롯을 지운다(크기 메타는 남긴다). 새 디스크를 만들 때 이전 시도가 남긴 것을 치운다.
  async clear(): Promise<void> {
    this.#pending = new Map();
    this.#pendingBytes = 0;
    const run = this.#chain.then(async () => {
      try {
        const tx = this.#db.transaction([SLOTS, META], 'readwrite');
        if (this.#owner && (await request(tx.objectStore(META).get(OWNER))) !== this.#owner) {
          tx.abort();
          throw new StorageDiskError('io', 'Another window took over this disk, so this window cannot write to it');
        }
        tx.objectStore(SLOTS).clear();
        await done(tx);
      } catch (cause) {
        throw fail(cause, 'Cannot clear the storage database');
      }
    });
    this.#chain = run.catch(() => {});
    return run;
  }

  async flush(): Promise<void> {
    const seq = ++this.flushSeq;
    try {
      await this.#drain();
    } catch (cause) {
      // 게스트의 sync가 저장소 오류로 실패하는 경우도 화면 알림이 떠야 한다. 쓰는 도중의 비우기만 알리면
      // sync로만 드러나는 실패(저장소 가득 참)가 콘솔 로그에만 남는다.
      this.#report(cause);
      throw cause;
    }
    this.#flushedSeq = seq;
    this.#waiters = this.#waiters.filter((w) => (w.after < seq ? (w.resolve(), false) : true));
  }

  whenFlushed(after: number): Promise<void> {
    if (this.#flushedSeq > after) return Promise.resolve();
    return new Promise((resolve) => this.#waiters.push({ after, resolve }));
  }

  // 대기열을 한 트랜잭션(너무 크면 몇 개)으로 저장한다. 앞 저장이 끝난 뒤에 돈다.
  #drain(): Promise<void> {
    const run = this.#chain.then(() => this.#commit(), () => this.#commit());
    this.#chain = run.catch(() => {});
    return run;
  }

  async #commit() {
    while (this.#pending.size) {
      const batch = this.#pending;
      this.#pending = new Map();
      this.#pendingBytes = 0;
      this.#inflight = batch;
      try {
        const entries = [...batch.entries()];
        for (let from = 0; from < entries.length; from += WRITE_BATCH) {
          const tx = this.#db.transaction([SLOTS, META], 'readwrite');
          // 소유자가 바뀌었는지는 쓰는 트랜잭션 안에서 본다. 확인과 쓰기 사이에 다른 연결이 끼어들 수 없다.
          if (this.#owner && (await request(tx.objectStore(META).get(OWNER))) !== this.#owner) {
            tx.abort();
            throw new StorageDiskError('io', 'Another window took over this disk, so this window cannot write to it');
          }
          const store = tx.objectStore(SLOTS);
          for (const [index, record] of entries.slice(from, from + WRITE_BATCH)) {
            if (record.length === 0) store.delete(index);
            else store.put(record, index);
          }
          await done(tx);
        }
      } catch (cause) {
        // 저장하지 못한 슬롯은 대기열에 되돌린다(더 새 쓰기가 이미 있으면 그쪽이 우선).
        for (const [index, record] of batch) if (!this.#pending.has(index)) this.#queue(index, record);
        throw fail(cause, 'Cannot save to the storage database');
      } finally {
        this.#inflight = undefined;
      }
    }
  }

  #report(cause: unknown) {
    const error = cause instanceof StorageDiskError ? cause : fail(cause, 'Storage error');
    this.onFault({ code: error.code === 'quota' ? 'quota' : 'io', message: error.message });
  }

  #check(off: number, len: number) {
    if (!Number.isSafeInteger(off) || !Number.isSafeInteger(len) || off < 0 || len < 0 || off + len > this.size)
      throw new StorageDiskError('range', `Access beyond the end of the storage (offset ${off}, length ${len})`);
  }

  close() {
    this.#db.close();
  }
}

// 이 쌍의 디스크 데이터베이스를 지운다. 열려 있는 연결은 versionchange로 스스로 닫는다.
export function deleteDatabase(name: string, timeoutMs = 10_000): Promise<void> {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error(`Deleting ${name} timed out: another tab keeps it open`)), timeoutMs);
    const req = indexedDB.deleteDatabase(name);
    req.onsuccess = () => { clearTimeout(timer); resolve(); };
    req.onerror = () => { clearTimeout(timer); reject(req.error); };
  });
}

export async function listDatabases(prefix: string): Promise<string[]> {
  if (typeof indexedDB.databases !== 'function') return [];
  return (await indexedDB.databases()).map((d) => d.name ?? '').filter((n) => n.startsWith(prefix));
}
