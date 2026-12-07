// 페이지 쪽 저장소 관리자: 디스크를 준비하고(열쇠 확인·잠금·옛 시스템 디스크 정리), 게스트에 /home을 붙이고, 주기적으로 저장하고, 상태를 화면에 알린다.
//
// ## 목적
// - 사용자 데이터가 든 디스크를 안전하게 여는 모든 절차를 한 곳에 둔다. 부팅 코드(guest.ts)는 몇 줄만 부른다.
// - 화면(StoragePanel·StorageNotices)이 읽는 상태와 사용자 동작(지금 저장, 샌드박스 초기화)을 제공한다.
//
// ## 파이프라인
// prepare(imageId, context) → 실행 맥락(호스트가 준 열쇠·설정·(호스트, subject) 또는 개발 값) → 같은 쌍의 다른 창 확인(Web Lock)
//   → 저장소 영구 보관 요청 → 옛 시스템 디스크 삭제 → 열쇠 확인(머리만 읽음) → 디스크 명세 반환(createKernel이 VM 워커에서 연다)
// mount(guest) → 게스트가 /home을 붙이고 검사 → installPackages(호스트 꾸러미가 있으면, 에이전트에게 제어를 넘기기 전) → 저장 주기 시작
// release() → 게스트가 멈춘 뒤(또는 시작하지 못하고 끝난 뒤) 같은 쌍의 잠금을 놓는다
// 주기·숨김·닫기 → vm.sync() → 사용량 갱신 → 가득 참 판정
// reset() → VM 정지 → 이 쌍의 모든 디스크 삭제 → 다시 불러오기
//
// ## 불변식
// - 같은 (호스트, subject)의 디스크는 한 창만 쓴다. 개발 모드에서 잠금을 못 얻으면 부팅하지 않는다. 호스트 모드는 호스트 흐름이 이 창을
//   소유자로 정한 뒤이므로 잠금을 빼앗고(steal), 답하지 않던 옛 창의 게스트는 디스크의 소유 표식(idb-disk.ts)으로 쓰기가 막힌다.
//   잠금은 게스트가 멈춘 뒤에야 놓는다(release).
// - 열쇠가 틀리거나 형식을 알 수 없는 디스크는 열지 않고 "데이터를 열 수 없음"으로 알린다. 아무것도 쓰지 않는다.
// - 열쇠는 호스트가 준 글자를 풀어 꺼낼 수 없는 CryptoKey를 만든 즉시 푼 바이트를 지운다. 페이지는 열쇠를 저장하지 않는다
//   (실행 맥락의 글자는 메모리에만 있다. 자바스크립트 글자는 지울 수 없어 맥락이 사라질 때까지 남는다).
// - 저장 실패·변조·가득 참은 화면 알림과 콘솔 경고로 남는다. 어느 것도 페이지를 멈추지 않는다.
// - 시스템 디스크는 이미지 id에 묶인다. 이미지가 바뀌면 옛 시스템 디스크는 지우고 홈 디스크는 그대로 둔다.

import type { CreateKernelOptions, WorkerKernel } from 'unkernel/web';
import type { LaunchContext } from '../host/launch.ts';
import { StorageDiskError, decodeHostKey, importHostKey, inspectDisk } from './block-crypto.ts';
import { IdbSlotDisk, deleteDatabase, listDatabases } from './idb-disk.ts';
import { diskNames, type DiskNames } from './names.ts';
import { storageSettings, type StorageSettings } from './settings.ts';
import type { DiskCommandMessage, DiskEventMessage, DiskRole, SandboxerDiskSpec } from './worker-disk.ts';

export type NoticeKind =
  | 'cannot-open' | 'busy' | 'full' | 'low' | 'quota' | 'storage-error'
  | 'newer-image' | 'unsupported' | 'packages-failed';

export type Notice = { kind: NoticeKind; detail?: string };

// 게스트에서 root로 실행기를 부르는 손잡이(guest.ts가 만든다).
export type GuestExec = (args: string[], options?: { input?: string; timeoutSeconds?: number }) => Promise<{ stdout: string; stderr: string; exitCode: number | null }>;

export type DiskUsage = { totalBytes: number; usedBytes: number; availableBytes: number };

const MiB = 1024 * 1024;
// 시스템 디스크 크기는 SDK 틀(4 GiB)과 같다. 쓴 블록만 저장하므로 크기가 저장 공간을 쓰지 않는다.
const SYSTEM_DISK_BYTES = 4096 * MiB;
// 가득 참 판정: 남은 양이 이 값 밑이면 가득, 전체의 이 비율 밑이면 부족.
export const FULL_BYTES = 4 * MiB;
export const LOW_RATIO = 0.1;
// 개발 모드에서 같은 쌍의 잠금을 기다리는 시간. 아무도 옛 창에 끝내라고 하지 않았으므로 새로고침이 겹치는 정도만 기다린다.
const DEV_LOCK_WAIT_MS = 4_000;

// 게스트 /home 상태에서 알림 종류를 정한다(순수 함수라 따로 시험한다).
export function diskLevel(usage: DiskUsage): 'ok' | 'low' | 'full' {
  if (usage.availableBytes < FULL_BYTES) return 'full';
  if (usage.availableBytes < usage.totalBytes * LOW_RATIO) return 'low';
  return 'ok';
}

// 게스트가 stderr로 낸 "sandboxer-storage: <코드>: <문장>"에서 코드를 꺼낸다.
export function storageErrorCode(stderr: string): string | undefined {
  return /sandboxer-storage: ([a-z-]+):/.exec(stderr)?.[1];
}

export class StorageBlocked extends Error {
  constructor(readonly kind: NoticeKind) {
    super('Storage is not available: ' + kind);
    this.name = 'StorageBlocked';
  }
}

export class SandboxStorage {
  notices = $state<Notice[]>([]);
  // 호스트가 알린 값(화면에 보인다).
  displayName = $state('');
  development = $state(false);
  encrypted = $state(true);
  persistence = $state<'unknown' | 'granted' | 'refused' | 'unsupported'>('unknown');
  browserUsage = $state<{ usage: number; quota: number }>();
  diskUsage = $state<DiskUsage>();
  settings = $state<StorageSettings>();
  lastSync = $state<number>();
  syncing = $state(false);
  resetting = $state(false);
  resetFailed = $state(false);
  // 디스크 역할별로 새로 만들었는지, 여는 데 걸린 시간(ms).
  opened = $state<Partial<Record<DiskRole, { created: boolean; openMs: number }>>>({});
  installing = $state(false);

  #names: DiskNames | undefined;
  #imageId = '';
  #channel: BroadcastChannel | undefined;
  #guest: { vm: WorkerKernel; exec: GuestExec } | undefined;
  #timer: ReturnType<typeof setInterval> | undefined;
  #imageTimer: ReturnType<typeof setInterval> | undefined;
  #stop: (() => void) | undefined;
  #nextId = 1;
  #pendingCommands = new Map<number, (message: DiskEventMessage) => void>();
  #openFailure: { role: DiskRole; code: string } | undefined;
  #listeners = new AbortController();
  #unlock: (() => void) | undefined;

  // 호스트나 개발용 설정에서 받은 홈 디스크 장치. 시스템 디스크 다음이라 /dev/wdc다.
  readonly homeDevice = '/dev/wdc';

  get active(): boolean { return this.#names !== undefined && !this.resetting; }

  // 호스트 설정의 "사이트 로그인 유지". 브라우저를 띄우는 session.start에 실어 보낸다.
  get keepLogins(): boolean { return this.settings?.keepLogins === true; }

  get hasPackages(): boolean {
    const packages = this.settings?.packages;
    return !!packages && packages.debian.length + packages.pip.length + packages.npm.length > 0;
  }

  // SDK의 디스크 명세 형에는 이 디스크 종류가 없다. VM 워커의 등록부에 빌드가 더한 종류(sdk-assets.ts)라 형을 맞춰 넘긴다.
  kernelDisks(specs: SandboxerDiskSpec[]): NonNullable<CreateKernelOptions['disks']> {
    return specs as unknown as NonNullable<CreateKernelOptions['disks']>;
  }

  #notify(notice: Notice) {
    if (this.notices.some((n) => n.kind === notice.kind)) return;
    this.notices = [...this.notices, notice];
  }

  dismiss(kind: NoticeKind) {
    this.notices = this.notices.filter((n) => n.kind !== kind);
  }

  // 게스트 정지 함수를 알려 준다. 초기화가 VM을 먼저 멈춘다.
  onStop(stop: () => void) { this.#stop = stop; }

  // 부팅 전: 디스크를 열 준비를 하고 createKernel에 넘길 디스크 명세를 돌려준다.
  // 저장소를 쓸 수 없는 브라우저면 빈 목록(저장 없이 부팅), 열면 안 되는 상황이면 StorageBlocked를 던진다.
  async prepare(imageId: string, context: LaunchContext): Promise<SandboxerDiskSpec[]> {
    this.#imageId = imageId;
    if (typeof indexedDB === 'undefined' || !crypto?.subtle || !navigator.locks) {
      this.#notify({ kind: 'unsupported' });
      return [];
    }
    this.displayName = context.displayName;
    this.development = context.mode === 'dev';
    this.encrypted = context.diskKey !== null;
    const settings = storageSettings(context.settings);
    this.settings = settings;
    const names = await diskNames(context.hostId, context.subject, imageId);
    this.#names = names;
    if (!(await this.#lock(names.lock, context.mode === 'host'))) {
      this.#notify({ kind: 'busy' });
      throw new StorageBlocked('busy');
    }
    await this.#requestPersistence();
    await this.#dropOldSystemDisks(names);
    let key: CryptoKey | null = null;
    if (context.diskKey !== null) {
      const bytes = decodeHostKey(context.diskKey);
      try {
        key = await importHostKey(bytes);
      } finally {
        bytes.fill(0);
      }
    }
    // 디스크를 열기 전에 열쇠가 맞는지 확인한다. VM을 띄우고 이미지를 받기 전에 알리는 편이 이용자에게 낫다.
    for (const [role, database] of [['system', names.system], ['home', names.home]] as const) {
      const verdict = await this.#probe(database, key, role === 'system' ? SYSTEM_DISK_BYTES : settings.diskSizeMiB * MiB, role);
      if (verdict !== 'ok') {
        console.warn('Saved data cannot be opened', JSON.stringify({ role, database, verdict }));
        this.#notify({ kind: 'cannot-open' });
        throw new StorageBlocked('cannot-open');
      }
    }
    const channel = crypto.randomUUID();
    this.#listen(channel);
    return [
      { kind: 'sandboxer', role: 'system', database: names.system, sizeBytes: SYSTEM_DISK_BYTES, key, channel, template: 'bundled' },
      { kind: 'sandboxer', role: 'home', database: names.home, sizeBytes: settings.diskSizeMiB * MiB, key, channel },
    ];
  }

  // 같은 창 하나만 디스크를 열게 한다. 게스트가 멈추면 release()가, 창을 닫거나 죽으면 브라우저가 잠금을 푼다.
  // steal이면 쥐고 있는 옛 창에서 잠금을 빼앗는다(소유를 이미 이 창에 정한 호스트 흐름만 쓴다). 아니면 잠깐 기다렸다 포기한다.
  #lock(name: string, steal: boolean): Promise<boolean> {
    return new Promise((resolve) => {
      let held = false;
      navigator.locks
        .request(name, steal ? { steal: true } : { signal: AbortSignal.timeout(DEV_LOCK_WAIT_MS) }, () => {
          held = true;
          resolve(true);
          return new Promise<void>((unlock) => { this.#unlock = unlock; });
        })
        .catch((cause) => {
          // 잠금을 얻은 뒤에 다른 창이 빼앗은 경우도 여기로 온다. 그때는 이 창이 이미 끝나는 중이라 알릴 것이 없다.
          if (held) console.info('Another window took over this sandbox', cause);
          else console.warn('Another window keeps this sandbox open', cause);
          resolve(false);
        });
    });
  }

  // 같은 쌍의 잠금을 놓는다. 게스트가 멈춘 뒤에 부른다(여러 번 불러도 같다).
  release() {
    this.#cleanup();
    this.#unlock?.();
    this.#unlock = undefined;
  }

  async #requestPersistence() {
    const storage = navigator.storage;
    if (!storage?.persist) {
      this.persistence = 'unsupported';
      return;
    }
    try {
      const granted = (await storage.persisted()) || (await storage.persist());
      this.persistence = granted ? 'granted' : 'refused';
    } catch (cause) {
      console.warn('Persistent storage request failed', cause);
      this.persistence = 'refused';
    }
  }

  // 이미지가 바뀌어 남은 이 쌍의 옛 시스템 디스크를 지운다. 홈 디스크는 건드리지 않는다.
  async #dropOldSystemDisks(names: DiskNames) {
    for (const name of await listDatabases(names.systemPrefix)) {
      if (name === names.system) continue;
      try {
        await deleteDatabase(name);
        console.info('Removed the system layer of an older image', name);
      } catch (cause) {
        console.warn('Cannot remove the system layer of an older image', name, cause);
      }
    }
  }

  async #probe(database: string, key: CryptoKey | null, sizeBytes: number, role: DiskRole): Promise<'ok' | 'wrong-key' | 'format' | 'io'> {
    let raw: IdbSlotDisk | undefined;
    try {
      raw = await IdbSlotDisk.open(database, sizeBytes, { readOnly: true });
      const state = await inspectDisk(raw, { base: key, role });
      return state === 'new' ? 'ok' : state;
    } catch (cause) {
      console.warn('Cannot inspect the saved data', database, cause instanceof StorageDiskError ? cause.message : cause);
      return 'io';
    } finally {
      raw?.close();
    }
  }

  // VM 워커가 채널로 보내는 사건을 받는다.
  #listen(name: string) {
    const channel = new BroadcastChannel(name);
    this.#channel = channel;
    channel.onmessage = (event: MessageEvent<DiskEventMessage>) => {
      const message = event.data;
      if (message.type === 'opened') this.opened = { ...this.opened, [message.role]: { created: message.created, openMs: message.openMs } };
      else if (message.type === 'corrupt') {
        console.warn('A block of the saved data cannot be opened', JSON.stringify({ role: message.role, block: message.block, reason: message.reason }));
        this.#notify({ kind: 'cannot-open' });
      } else if (message.type === 'fault') {
        console.warn('The browser storage failed', JSON.stringify(message));
        this.#notify({ kind: message.code === 'quota' ? 'quota' : 'storage-error' });
      } else if (message.type === 'open-failed') {
        this.#openFailure = { role: message.role, code: message.code };
        console.warn('A disk could not be opened', JSON.stringify(message));
      } else if ('id' in message) this.#pendingCommands.get(message.id)?.(message);
    };
  }

  // 디스크를 열다 부팅이 실패했을 때 그 이유가 열쇠·형식이면 알림으로 바꾼다. 처리했으면 true.
  explainBootFailure(): boolean {
    const failure = this.#openFailure;
    if (!failure) return false;
    this.#notify({ kind: failure.code === 'quota' || failure.code === 'io' ? 'storage-error' : 'cannot-open' });
    return true;
  }

  // 워커의 디스크에 명령을 보내고 답을 기다린다(시험과 진단용).
  command(type: DiskCommandMessage['type'], role: DiskRole, timeoutMs = 10_000): Promise<DiskEventMessage> {
    const channel = this.#channel;
    if (!channel) return Promise.reject(new Error('Storage is not open'));
    const id = this.#nextId++;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => { this.#pendingCommands.delete(id); reject(new Error('The disk did not answer')); }, timeoutMs);
      this.#pendingCommands.set(id, (message) => { clearTimeout(timer); this.#pendingCommands.delete(id); resolve(message); });
      channel.postMessage({ type, id, role } satisfies DiskCommandMessage);
    });
  }

  // 부팅 중, 화면을 시작하기 전: 게스트가 홈 디스크를 붙이고 검사한다.
  async mount(guest: { vm: WorkerKernel; exec: GuestExec }): Promise<void> {
    this.#guest = guest;
    const settings = this.settings!;
    const args = ['storage', 'open', '--device', this.homeDevice];
    if (settings.keepLogins) args.push('--keep-logins');
    const started = performance.now();
    const result = await guest.exec(args, { timeoutSeconds: 600 });
    const ms = Math.round(performance.now() - started);
    if (result.exitCode !== 0) {
      // 실제 이유는 로그로 남기고 화면에는 사람이 읽는 문장만 보인다.
      console.warn('The guest could not open the home disk', JSON.stringify({ code: storageErrorCode(result.stderr), stderr: result.stderr.slice(-400) }));
      this.#notify({ kind: 'cannot-open' });
      throw new StorageBlocked('cannot-open');
    }
    try {
      const state = JSON.parse(result.stdout) as { created?: boolean; fsck?: { exitCode: number; summary: string }; notes?: string[] };
      console.info('Home disk opened', JSON.stringify({ created: state.created, fsck: state.fsck, notes: state.notes, ms }));
    } catch {
      console.info('Home disk opened', JSON.stringify({ ms }));
    }
  }

  // 호스트가 미리 설치하라고 한 꾸러미를 설치한다. 실패해도 샌드박스는 쓸 수 있어 알리기만 한다.
  async installPackages(guest: { exec: GuestExec }): Promise<void> {
    const packages = this.settings?.packages;
    if (!packages || (!packages.debian.length && !packages.pip.length && !packages.npm.length)) return;
    this.installing = true;
    try {
      const result = await guest.exec(['packages', 'install'], { input: JSON.stringify(packages), timeoutSeconds: 45 * 60 });
      if (result.exitCode !== 0) {
        console.warn('Preinstalled packages failed', JSON.stringify({ stderr: result.stderr.slice(-600) }));
        this.#notify({ kind: 'packages-failed' });
      }
    } catch (cause) {
      console.warn('Preinstalled packages failed', cause);
      this.#notify({ kind: 'packages-failed' });
    } finally {
      this.installing = false;
    }
  }

  // 게스트가 준비된 뒤: 주기적 저장, 숨김·닫기 때 저장, 새 이미지 확인을 시작한다.
  start(signal: AbortSignal) {
    const settings = this.settings;
    if (!settings || !this.#guest) return;
    const seconds = settings.syncIntervalSeconds;
    this.#timer = setInterval(() => void this.syncNow('interval'), seconds * 1000);
    const { signal: listenerSignal } = this.#listeners;
    document.addEventListener('visibilitychange', () => {
      if (document.visibilityState === 'hidden') void this.syncNow('hidden');
      else void this.#checkImage();
    }, { signal: listenerSignal });
    // 닫기 직전: 브라우저가 끝까지 기다려 주지 않으므로 가능한 만큼만 저장된다.
    window.addEventListener('beforeunload', () => void this.syncNow('close'), { signal: listenerSignal });
    this.#imageTimer = setInterval(() => void this.#checkImage(), 5 * 60_000);
    signal.addEventListener('abort', () => this.#cleanup(), { once: true });
    void this.refresh();
  }

  #cleanup() {
    clearInterval(this.#timer);
    clearInterval(this.#imageTimer);
    this.#listeners.abort();
    this.#channel?.close();
    this.#channel = undefined;
  }

  // 지금 저장한다. 다른 저장이 도는 중이면 건너뛴다.
  async syncNow(reason: 'interval' | 'hidden' | 'close' | 'manual'): Promise<boolean> {
    const guest = this.#guest;
    if (!guest || this.syncing || this.resetting) return false;
    this.syncing = true;
    try {
      const ok = await guest.vm.sync({ timeout: 10_000 });
      if (ok) this.lastSync = Date.now();
      else console.warn('The guest did not finish saving in time', reason);
      if (reason === 'interval' || reason === 'manual') void this.refresh();
      return ok;
    } catch (cause) {
      console.warn('Saving failed', reason, cause);
      return false;
    } finally {
      this.syncing = false;
    }
  }

  // 사용량을 다시 읽는다: 게스트 /home과 브라우저 저장소. 가득 참도 여기서 판정한다.
  async refresh() {
    try {
      const estimate = await navigator.storage?.estimate?.();
      if (estimate?.usage !== undefined && estimate.quota !== undefined) this.browserUsage = { usage: estimate.usage, quota: estimate.quota };
    } catch (cause) {
      console.warn('Cannot read the browser storage usage', cause);
    }
    const guest = this.#guest;
    if (!guest || this.resetting) return;
    try {
      const result = await guest.exec(['storage', 'status'], { timeoutSeconds: 30 });
      if (result.exitCode === 0) {
        const usage = JSON.parse(result.stdout) as DiskUsage & { mounted?: boolean };
        if (usage.mounted === false) return;
        this.diskUsage = usage;
        const level = diskLevel(usage);
        this.dismiss('full');
        this.dismiss('low');
        if (level !== 'ok') this.#notify({ kind: level });
      }
    } catch (cause) {
      console.warn('Cannot read the sandbox disk usage', cause);
    }
  }

  async #checkImage() {
    if (!this.#imageId || this.resetting) return;
    try {
      const response = await fetch('/image/manifest.json', { cache: 'no-store' });
      if (!response.ok) return;
      const { imageSha256 } = await response.json();
      if (typeof imageSha256 === 'string' && imageSha256 !== this.#imageId) this.#notify({ kind: 'newer-image' });
    } catch (cause) {
      console.warn('Cannot check for a newer image', cause);
    }
  }

  // 이 (호스트, subject)의 디스크를 모두 지운다. 이름 입력으로 확인한 뒤에 부른다.
  async reset(): Promise<void> {
    const names = this.#names;
    if (!names || this.resetting) return;
    this.resetting = true;
    this.resetFailed = false;
    try {
      this.#cleanup();
      this.#stop?.();
      this.#channel?.close();
      const all = await listDatabases(`sbx-${names.pair}-`);
      for (const name of new Set([...all, names.home, names.system])) await deleteDatabase(name);
      location.reload();
    } catch (cause) {
      console.warn('Resetting the sandbox failed', cause);
      this.resetFailed = true;
      this.resetting = false;
    }
  }
}
