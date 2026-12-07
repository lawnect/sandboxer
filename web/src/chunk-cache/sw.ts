// 이미지 조각 캐시 서비스 워커.
// 게스트 이미지는 SDK가 Range 요청으로 조금씩 읽는다. 이 워커가 그 요청을 가로채
// 조각(chunks.json의 크기 단위)마다 OPFS에 보관하고, 다시 시작할 때는 네트워크 대신 보관본으로 답한다.
// 보관본은 읽을 때마다 chunks.json의 sha256과 대조한다. 틀리면 버리고 서버에서 다시 받는다.
import { chunkLength, chunkSpan, parseRange, runsOf, sliceOf, toHex, type ByteSpan } from './ranges.ts';

// 서비스 워커 전역에서 쓰는 모양만 적는다. DOM과 webworker 타입 선언은 한 프로그램에 함께 쓸 수 없다.
interface ExtendableEvent extends Event {
  waitUntil(promise: Promise<unknown>): void;
}
interface FetchEvent extends ExtendableEvent {
  readonly request: Request;
  respondWith(response: Response | Promise<Response>): void;
}
interface MessageEvent2 extends ExtendableEvent {
  readonly data: unknown;
  readonly ports: readonly MessagePort[];
}
type ServiceWorkerScope = {
  addEventListener(type: 'install' | 'activate', listener: (event: ExtendableEvent) => void): void;
  addEventListener(type: 'fetch', listener: (event: FetchEvent) => void): void;
  addEventListener(type: 'message', listener: (event: MessageEvent2) => void): void;
  skipWaiting(): Promise<void>;
  clients: { claim(): Promise<void> };
  location: Location;
  navigator: { storage: StorageManager };
};
declare const self: ServiceWorkerScope;

type ChunkList = { image: string; bytes: number; imageSha256: string; chunkSize: number; sha256: string[] };

const IMAGE_PATH = /^\/image\/[\w.-]+\.erofs$/;
const LIST_PATH = '/image/chunks.json';
const ROOT = 'sandboxer-chunks';
// 한 번의 네트워크 요청에 담는 조각 수의 상한. SDK의 요청 상한(4 MiB)과 같다.
const RUN_LIMIT = 16;

// 이번 서비스 워커 수명 동안의 집계. 페이지가 `stats` 메시지로 읽는다.
const stats = { image: '', hits: 0, misses: 0, mismatches: 0, networkBytes: 0, storedChunks: 0, storeFailures: 0 };

let listing: Promise<ChunkList> | undefined;
let rootDir: Promise<FileSystemDirectoryHandle> | undefined;
let purged = '';
// 같은 조각을 동시에 두 번 받지 않도록 받는 중인 조각을 기억한다(이미지 sha256:조각 번호).
const inflight = new Map<string, Promise<Uint8Array>>();
// 같은 조각을 OPFS에 동시에 두 번 쓰지 않도록 기록한다.
const storing = new Set<string>();
let storageBlockedUntil = 0;

function chunkKey(sha: string, index: number): string {
  return `${sha}:${index}`;
}

function loadList(): Promise<ChunkList> {
  listing ??= (async () => {
    const response = await fetch(LIST_PATH, { cache: 'no-cache' });
    if (!response.ok) throw Error('chunks.json: HTTP ' + response.status);
    const list = (await response.json()) as ChunkList;
    if (
      typeof list?.image !== 'string' ||
      !Number.isSafeInteger(list.bytes) || list.bytes <= 0 ||
      !Number.isSafeInteger(list.chunkSize) || list.chunkSize <= 0 ||
      !/^[0-9a-f]{64}$/.test(list.imageSha256) ||
      !Array.isArray(list.sha256)
    ) throw Error('chunks.json: invalid');
    const count = Math.ceil(list.bytes / list.chunkSize);
    if (list.sha256.length !== count || !list.sha256.every((h) => typeof h === 'string' && /^[0-9a-f]{64}$/.test(h))) {
      throw Error('chunks.json: invalid');
    }
    return list;
  })();
  // 실패는 기억하지 않는다. 다음 요청이 다시 시도한다.
  listing.catch(() => (listing = undefined));
  return listing;
}

function root(): Promise<FileSystemDirectoryHandle> {
  rootDir ??= self.navigator.storage.getDirectory().then((dir) => dir.getDirectoryHandle(ROOT, { create: true }));
  rootDir.catch(() => (rootDir = undefined));
  return rootDir;
}

// 이미지가 바뀌면(sha256이 다르면) 옛 이미지의 조각 폴더를 지운다.
async function purgeOther(sha: string) {
  if (purged === sha) return;
  purged = sha;
  try {
    const dir = await root();
    const stale: string[] = [];
    for await (const name of dir.keys()) if (name !== sha) stale.push(name);
    for (const name of stale) await dir.removeEntry(name, { recursive: true });
  } catch (error) {
    purged = '';
    console.warn('chunk cache: could not remove old chunks', error);
  }
}

async function imageDir(sha: string, create: boolean): Promise<FileSystemDirectoryHandle> {
  return (await root()).getDirectoryHandle(sha, { create });
}

async function digest(bytes: Uint8Array): Promise<string> {
  return toHex(await crypto.subtle.digest('SHA-256', bytes as BufferSource));
}

// 보관본을 읽어 검증한다. 없거나 틀리면 undefined다. 틀린 보관본은 지운다.
async function readStored(list: ChunkList, index: number): Promise<Uint8Array | undefined> {
  const name = String(index);
  let dir: FileSystemDirectoryHandle;
  try {
    dir = await imageDir(list.imageSha256, false);
  } catch {
    return undefined;
  }
  let bytes: Uint8Array;
  try {
    const file = await (await dir.getFileHandle(name)).getFile();
    bytes = new Uint8Array(await file.arrayBuffer());
  } catch {
    return undefined;
  }
  if (bytes.length === chunkLength(index, list.chunkSize, list.bytes) && (await digest(bytes)) === list.sha256[index]) return bytes;
  stats.mismatches++;
  console.warn('chunk cache: stored chunk ' + index + ' does not match chunks.json; fetching it again');
  await dir.removeEntry(name).catch(() => {});
  return undefined;
}

async function store(list: ChunkList, index: number, bytes: Uint8Array) {
  if (Date.now() < storageBlockedUntil) return;
  const key = chunkKey(list.imageSha256, index);
  if (storing.has(key)) return;
  storing.add(key);
  try {
    const dir = await imageDir(list.imageSha256, true);
    const writable = await (await dir.getFileHandle(String(index), { create: true })).createWritable();
    await writable.write(bytes as BufferSource);
    // 닫을 때 한 번에 반영되므로 쓰다 만 조각은 보이지 않는다.
    await writable.close();
    stats.storedChunks++;
  } catch (error) {
    stats.storeFailures++;
    // 저장 공간이 모자라면 잠시 쉬고 계속 서버에서 받아 응답한다.
    if (error instanceof DOMException && error.name === 'QuotaExceededError') storageBlockedUntil = Date.now() + 60_000;
    console.warn('chunk cache: could not store chunk ' + index, error);
  } finally {
    storing.delete(key);
  }
}

type Deferred = { promise: Promise<Uint8Array>; resolve(bytes: Uint8Array): void; reject(error: unknown): void };
function deferred(): Deferred {
  let resolve!: (bytes: Uint8Array) => void;
  let reject!: (error: unknown) => void;
  const promise = new Promise<Uint8Array>((res, rej) => ((resolve = res), (reject = rej)));
  promise.catch(() => {});
  return { promise, resolve, reject };
}

async function fetchRun(url: string, list: ChunkList, first: number, last: number): Promise<ReadableStreamDefaultReader<Uint8Array>> {
  const start = first * list.chunkSize;
  const end = Math.min(list.bytes, (last + 1) * list.chunkSize) - 1;
  const response = await fetch(url, { headers: { Range: `bytes=${start}-${end}` }, cache: 'no-store' });
  if (response.status !== 206 || !response.body) {
    response.body?.cancel().catch(() => {});
    throw Error(`image range ${start}-${end}: HTTP ${response.status}`);
  }
  return response.body.getReader();
}

// 서버에서 이어진 조각 묶음을 한 요청으로 받아 조각마다 검증하고 보관한다.
// 검증이 틀린 조각은 한 번 더 따로 받아 본다. 그래도 틀리면 그 조각을 쓰는 응답을 실패시킨다.
async function download(url: string, list: ChunkList, first: number, last: number, slots: Map<number, Deferred>, saving: Promise<unknown>[]) {
  const accept = (index: number, bytes: Uint8Array) => {
    stats.networkBytes += bytes.length;
    stats.misses++;
    slots.get(index)!.resolve(bytes);
    saving.push(store(list, index, bytes));
  };
  const settle = async (index: number, bytes: Uint8Array) => {
    if ((await digest(bytes)) === list.sha256[index]) return accept(index, bytes);
    stats.mismatches++;
    console.warn('chunk cache: downloaded chunk ' + index + ' does not match chunks.json; retrying once');
    const again = await readAll(await fetchRun(url, list, index, index));
    if (again.length === chunkLength(index, list.chunkSize, list.bytes) && (await digest(again)) === list.sha256[index]) return accept(index, again);
    throw Error('chunk ' + index + ' from the server does not match chunks.json');
  };
  let index = first;
  let reader: ReadableStreamDefaultReader<Uint8Array> | undefined;
  try {
    reader = await fetchRun(url, list, first, last);
    let pending: Uint8Array[] = [];
    let held = 0;
    for (;;) {
      const { done, value } = await reader.read();
      if (value) {
        pending.push(value);
        held += value.length;
      }
      // 모인 바이트가 조각 하나 길이를 넘으면 조각 단위로 잘라 검증한다.
      while (index <= last && held >= chunkLength(index, list.chunkSize, list.bytes)) {
        const length = chunkLength(index, list.chunkSize, list.bytes);
        const joined = join(pending, held);
        await settle(index, joined.slice(0, length));
        pending = joined.length > length ? [joined.subarray(length)] : [];
        held = joined.length - length;
        index++;
      }
      if (done) break;
    }
    if (index <= last) throw Error('image range ended before chunk ' + index);
  } catch (error) {
    for (let i = index; i <= last; i++) slots.get(i)!.reject(error);
  } finally {
    await reader?.cancel().catch(() => {});
  }
}

function join(parts: Uint8Array[], length: number): Uint8Array {
  if (parts.length === 1) return parts[0];
  const out = new Uint8Array(length);
  let at = 0;
  for (const part of parts) {
    out.set(part, at);
    at += part.length;
  }
  return out;
}

async function readAll(reader: ReadableStreamDefaultReader<Uint8Array>): Promise<Uint8Array> {
  const parts: Uint8Array[] = [];
  let length = 0;
  try {
    for (;;) {
      const { done, value } = await reader.read();
      if (value) {
        parts.push(value);
        length += value.length;
      }
      if (done) return join(parts, length);
    }
  } catch (error) {
    await reader.cancel().catch(() => {});
    throw error;
  }
}

// 요청 구간의 조각마다 약속을 만들고 보관본·서버 순으로 채운다.
function collect(url: string, list: ChunkList, first: number, last: number, saving: Promise<unknown>[]): Promise<Uint8Array>[] {
  const slots = new Map<number, Deferred>();
  for (let i = first; i <= last; i++) slots.set(i, deferred());
  const missing: number[] = [];
  let remaining = last - first + 1;
  const checked = () => {
    if (--remaining > 0) return;
    // 보관본 확인이 모두 끝나면 모자란 조각을 이어 붙여 묶음으로 받는다.
    const fresh: number[] = [];
    for (const index of missing) {
      const running = inflight.get(chunkKey(list.imageSha256, index));
      if (running) running.then(slots.get(index)!.resolve, slots.get(index)!.reject);
      else fresh.push(index);
    }
    for (const run of runsOf(fresh, RUN_LIMIT)) {
      const mine = new Map<number, Deferred>();
      for (let i = run.first; i <= run.last; i++) {
        const own = deferred();
        const key = chunkKey(list.imageSha256, i);
        mine.set(i, own);
        inflight.set(key, own.promise);
        own.promise.then(slots.get(i)!.resolve, slots.get(i)!.reject).finally(() => {
          if (inflight.get(key) === own.promise) inflight.delete(key);
        });
      }
      saving.push(download(url, list, run.first, run.last, mine, saving));
    }
  };
  for (let i = first; i <= last; i++) {
    readStored(list, i).then(
      (bytes) => {
        if (bytes) {
          stats.hits++;
          slots.get(i)!.resolve(bytes);
        } else missing.push(i);
        checked();
      },
      () => {
        missing.push(i);
        checked();
      },
    );
  }
  return [...slots.values()].map((slot) => slot.promise);
}

function answer(list: ChunkList, span: ByteSpan, parts: Promise<Uint8Array>[], first: number): Response {
  let next = 0;
  const body = new ReadableStream<Uint8Array>({
    async pull(controller) {
      if (next >= parts.length) return controller.close();
      const index = first + next;
      const bytes = await parts[next++];
      const { from, to } = sliceOf(index, span, list.chunkSize, bytes.length);
      controller.enqueue(bytes.subarray(from, to));
      if (next >= parts.length) controller.close();
    },
  });
  return new Response(body, {
    status: 206,
    headers: {
      'Content-Type': 'application/octet-stream',
      'Content-Length': String(span.end - span.start + 1),
      'Content-Range': `bytes ${span.start}-${span.end}/${list.bytes}`,
      'Accept-Ranges': 'bytes',
      // 서버가 이 이미지에 붙이는 ETag와 같은 값이어서 SDK의 이미지 동일성 검사가 보관본과 서버를 구분하지 않는다.
      ETag: `"${list.imageSha256}"`,
      'Cache-Control': 'no-store',
      // COEP: require-corp 아래에서 워커 응답이 막히지 않게 같은 출처임을 밝힌다.
      'Cross-Origin-Resource-Policy': 'same-origin',
      'X-Content-Type-Options': 'nosniff',
    },
  });
}

async function serve(event: FetchEvent): Promise<Response> {
  const request = event.request;
  const header = request.headers.get('range');
  let list: ChunkList;
  try {
    list = await loadList();
    if (list.image !== new URL(request.url).pathname.split('/').pop()) {
      // 서버의 이미지가 바뀌었을 수 있다. 목록을 다시 읽어 확인한다.
      listing = undefined;
      list = await loadList();
    }
  } catch (error) {
    console.warn('chunk cache: bypassed (' + (error instanceof Error ? error.message : error) + ')');
    return fetch(request);
  }
  const span = header ? parseRange(header, list.bytes) : undefined;
  if (!span || list.image !== new URL(request.url).pathname.split('/').pop()) return fetch(request);
  stats.image = list.imageSha256;
  const purging = purgeOther(list.imageSha256);
  const { first, last } = chunkSpan(span, list.chunkSize);
  const saving: Promise<unknown>[] = [];
  const parts = collect(request.url, list, first, last, saving);
  // 보관이 끝나기 전에 워커가 멈추지 않게 한다.
  event.waitUntil(Promise.allSettled([purging, Promise.allSettled(parts).then(() => Promise.allSettled(saving))]));
  return answer(list, span, parts, first);
}

self.addEventListener('install', (event) => event.waitUntil(self.skipWaiting()));
self.addEventListener('activate', (event) => event.waitUntil(self.clients.claim()));
self.addEventListener('fetch', (event) => {
  const url = new URL(event.request.url);
  if (event.request.method !== 'GET' || url.origin !== self.location.origin) return;
  // 새 부팅이 manifest.json을 읽을 때 같은 파일 이름으로 바뀐 이미지도 놓치지 않게 조각 목록을 비운다.
  if (url.pathname === '/image/manifest.json') {
    listing = undefined;
    return;
  }
  if (!IMAGE_PATH.test(url.pathname) || !event.request.headers.has('range')) return;
  event.respondWith(serve(event));
});
self.addEventListener('message', (event) => {
  const data = event.data as { type?: string } | null;
  if (data?.type === 'stats') event.ports[0]?.postMessage({ ...stats });
});
