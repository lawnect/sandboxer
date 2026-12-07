import { chromium, expect, type Browser, type Page } from '@playwright/test';
import { spawn, type ChildProcess } from 'node:child_process';
import { createHash } from 'node:crypto';
import { once } from 'node:events';
import { mkdir, mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { clickGuest, inspectGuest, origin, pagePaint, settledFrame, typeURL } from './session';

// 저장 시험용 도구. 브라우저를 직접 띄워 두면(같은 프로필로 여러 번 열고 닫고 강제로 죽일 수 있어서) 한 시험 안에서
// 같은 IndexedDB를 이어 쓰는 시나리오(다시 열기, 탭 죽이기, 이미지 바꾸기)를 만들 수 있다.

// 개발 모드가 읽는 localStorage 항목(web/src/host/launch.ts의 DEV_OVERRIDE_KEY)과 같은 이름이다.
export const developmentKey = 'sandboxer.development.launch';
// 시험이 정하는 값. `key`는 열쇠로 쓸 문구(비우면 개발 기본 열쇠)이고 'none'이면 암호화를 끈다.
export type DevOverride = {
  host?: string;
  subject?: string;
  displayName?: string;
  key?: string;
  settings?: Record<string, unknown>;
};

// 시험의 값을 개발 맥락의 덮어쓰기 JSON(welcome과 같은 모양)으로 바꾼다. 열쇠 문구는 SHA-256을 열쇠 글자(base64url)로 쓴다.
export function developmentOverride(dev: DevOverride): string {
  const override: Record<string, unknown> = {};
  if (dev.host) override.hostId = dev.host;
  if (dev.subject) override.subject = dev.subject;
  if (dev.displayName) override.displayName = dev.displayName;
  if (dev.key === 'none') override.diskKey = null;
  else if (dev.key) override.diskKey = createHash('sha256').update(dev.key).digest('base64url');
  if (dev.settings) override.settings = dev.settings;
  return JSON.stringify(override);
}

export type View = { width: number; height: number; colorScheme: 'light' | 'dark' };
const wide: View = { width: 1440, height: 900, colorScheme: 'light' };

// 사용할 수 있는 시험 포트 18140~18159 안에서 브라우저의 원격 제어 포트를 고른다.
const debugPort = Number(process.env.STORAGE_DEBUG_PORT || 18150);

export class Chrome {
  readonly profile: string;
  #child: ChildProcess;
  #browser: Browser;

  private constructor(profile: string, child: ChildProcess, browser: Browser) {
    this.profile = profile;
    this.#child = child;
    this.#browser = browser;
  }

  static async start(profile: string, port = debugPort): Promise<Chrome> {
    const executablePath = process.env.CHROMIUM_EXECUTABLE;
    if (!executablePath) throw Error('Set CHROMIUM_EXECUTABLE');
    const child = spawn(
      executablePath,
      [
        '--headless=new', '--no-first-run', '--no-default-browser-check', '--force-device-scale-factor=1',
        '--disable-background-timer-throttling', '--disable-renderer-backgrounding', '--disable-backgrounding-occluded-windows',
        `--remote-debugging-port=${port}`, `--user-data-dir=${profile}`, '--window-size=1440,900', 'about:blank',
      ],
      { stdio: 'ignore' },
    );
    const exited = once(child, 'exit').then(() => 'exit' as const);
    for (let attempt = 0; ; attempt++) {
      if (attempt > 100) throw Error('The browser did not open its control port');
      const ready = await Promise.race([
        fetch(`http://127.0.0.1:${port}/json/version`).then((r) => r.ok, () => false),
        exited,
      ]);
      if (ready === 'exit') throw Error('The browser exited while starting');
      if (ready) break;
      await new Promise((resolve) => setTimeout(resolve, 100));
    }
    return new Chrome(profile, child, await chromium.connectOverCDP(`http://127.0.0.1:${port}`));
  }

  async newPage(view: View = wide): Promise<Page> {
    const context = this.#browser.contexts()[0];
    const page = await context.newPage();
    await page.setViewportSize({ width: view.width, height: view.height });
    await page.emulateMedia({ colorScheme: view.colorScheme });
    return page;
  }

  // 브라우저 프로세스를 끝낸다. SIGKILL은 저장소에 쓰던 중이어도 그대로 죽는다(탭을 강제로 죽이는 경우).
  async end(signal: 'SIGTERM' | 'SIGKILL'): Promise<void> {
    if (this.#child.exitCode === null && this.#child.signalCode === null) {
      const gone = once(this.#child, 'exit');
      this.#child.kill(signal);
      await gone;
    }
    await this.#browser.close().catch(() => undefined);
  }

  get pid(): number | undefined { return this.#child.pid; }
}

// 시험마다 새 프로필 폴더를 만들고 끝나면 지운다.
export async function withProfile<T>(label: string, run: (profile: string) => Promise<T>): Promise<T> {
  const root = process.env.TEST_OUTPUT_DIR || tmpdir();
  await mkdir(root, { recursive: true });
  const profile = await mkdtemp(join(root, `${label}-`));
  try {
    return await run(profile);
  } finally {
    await rm(profile, { recursive: true, force: true });
  }
}

export type Sandbox = {
  page: Page;
  // 페이지가 낸 오류. 시험이 끝날 때 비어 있어야 한다.
  errors: string[];
  // 페이지 콘솔의 모든 줄(디스크 열기 시간 등을 여기서 읽는다).
  logs: string[];
  guest: Awaited<ReturnType<typeof inspectGuest>>;
  // 주소를 연 때부터 Ready까지 걸린 시간(ms).
  readyMs: number;
};

// 개발용 값(사용자, 열쇠, 설정)을 정해 놓고 샌드박스를 연다. Ready가 되면 게스트 점검 손잡이까지 돌려준다.
export async function openSandbox(chrome: Chrome, dev: DevOverride = {}, view: View = wide, ready = true, site = origin, beforeLoad?: (page: Page) => Promise<void>): Promise<Sandbox> {
  const page = await chrome.newPage(view);
  await beforeLoad?.(page);
  // 앱이 시작할 때 읽는 개발용 값(사용자, 열쇠, 설정)을 이 페이지에만 놓는다.
  await page.addInitScript(([key, value]) => localStorage.setItem(key, value), [developmentKey, developmentOverride(dev)]);
  const errors: string[] = [];
  const logs: string[] = [];
  page.on('pageerror', (e) => errors.push(e.message));
  page.on('response', (r) => { if (r.status() >= 400) logs.push(`HTTP ${r.status()} ${r.url()}`); });
  page.on('console', (m) => {
    logs.push(m.text());
    if (m.type() === 'error') errors.push(`${m.text()} (${m.location().url})`);
  });
  const started = Date.now();
  const response = await page.goto(site);
  expect(response?.status()).toBe(200);
  expect(await page.evaluate(() => crossOriginIsolated)).toBe(true);
  if (!ready) return { page, errors, logs, guest: undefined as never, readyMs: 0 };
  await expect(page.getByRole('status').first()).toHaveText('Ready', { timeout: 200_000 });
  return { page, errors, logs, guest: await inspectGuest(page), readyMs: Date.now() - started };
}

// 게스트에서 root(또는 지정한 사용자)로 셸 명령을 돌린다. 0이 아닌 종료는 예외다.
export const sh = (guest: Sandbox['guest'], script: string, user = 'root', timeoutMs = 120_000) => guest.exec('sh', ['-c', script], '', user, timeoutMs);

// 저장 패널을 열어 "지금 저장"을 누르고 저장이 끝날 때까지 기다린다.
export async function saveNow(page: Page): Promise<void> {
  const panel = page.locator('[data-panel="storage"]');
  if (!(await panel.isVisible())) await page.locator('[data-action="storage"]').click();
  const stamp = page.locator('[data-fact="saved"]');
  const before = await stamp.getAttribute('data-time');
  await page.locator('[data-action="save-now"]').click();
  await expect(stamp).not.toHaveAttribute('data-time', before ?? '', { timeout: 60_000 });
  await expect(page.locator('[data-action="save-now"]')).toBeEnabled();
  await page.keyboard.press('Escape');
  await expect(panel).toBeHidden();
}

// 로그에서 "[sandboxer] <역할> disk <created|opened> in N ms"를 읽는다.
export function diskOpenTimes(logs: string[]): Record<string, { action: string; ms: number; encrypted: boolean }> {
  const found: Record<string, { action: string; ms: number; encrypted: boolean }> = {};
  for (const line of logs) {
    const match = /\[sandboxer\] (\w+) disk (created|opened) in (\d+) ms \((encrypted|not encrypted)\)/.exec(line);
    if (match) found[match[1]] = { action: match[2], ms: Number(match[3]), encrypted: match[4] === 'encrypted' };
  }
  return found;
}

export type StoredDisk = { name: string; records: number; bytes: number };

// 페이지의 IndexedDB에서 이 앱의 디스크 데이터베이스를 읽는다. `scan`이 있으면 모든 레코드 바이트에서 그 글자를 찾는다.
export async function inspectStorage(page: Page, scan?: string): Promise<{ disks: StoredDisk[]; matches: Record<string, number> }> {
  return page.evaluate(async (needle) => {
    const disks: StoredDisk[] = [];
    const matches: Record<string, number> = {};
    const target = needle ? new TextEncoder().encode(needle) : undefined;
    const contains = (hay: Uint8Array) => {
      if (!target) return false;
      outer: for (let i = 0; i + target.length <= hay.length; i++) {
        for (let j = 0; j < target.length; j++) if (hay[i + j] !== target[j]) continue outer;
        return true;
      }
      return false;
    };
    for (const info of await indexedDB.databases()) {
      if (!info.name?.startsWith('sbx-')) continue;
      const db = await new Promise<IDBDatabase>((resolve, reject) => {
        const open = indexedDB.open(info.name!);
        open.onsuccess = () => resolve(open.result);
        open.onerror = () => reject(open.error);
      });
      let records = 0;
      let bytes = 0;
      let hits = 0;
      await new Promise<void>((resolve, reject) => {
        const cursor = db.transaction('slots', 'readonly').objectStore('slots').openCursor();
        cursor.onsuccess = () => {
          const at = cursor.result;
          if (!at) return resolve();
          const value = at.value as Uint8Array;
          records++;
          bytes += value.length;
          if (contains(value)) hits++;
          at.continue();
        };
        cursor.onerror = () => reject(cursor.error);
      });
      db.close();
      disks.push({ name: info.name, records, bytes });
      matches[info.name] = hits;
    }
    return { disks, matches };
  }, scan);
}

// 게스트 Chromium의 시작 페이지와 도구 모음이 그려질 때까지 기다린다(주소창이 키를 받는 때).
export async function settle(page: Page): Promise<void> {
  await pagePaint(page, [237, 243, 245]);
  await settledFrame(page, true);
}

// 게스트 주소창에 주소를 쳐서 연다. 주소는 소문자, 점, 콜론, 빗금만 쓴다.
export async function visit(page: Page, url: string): Promise<void> {
  await clickGuest(page, 240, 62);
  await page.keyboard.press('Control+a');
  await typeURL(page, url);
}

// 게스트 창 제목에 이 글자가 나올 때까지 기다린다.
export async function waitForTitle(s: Sandbox, text: string, timeoutMs = 30_000): Promise<string> {
  const deadline = Date.now() + timeoutMs;
  for (;;) {
    const title = await s.guest.title();
    if (title.includes(text)) return title;
    if (Date.now() > deadline) throw Error(`The guest window title never showed "${text}" (last: "${title}")`);
    await s.page.waitForTimeout(500);
  }
}

// 브라우저 저장소가 가득 찬 상황을 만든다. 헤드리스 Chromium은 CDP의 쿼터 덮어쓰기(Storage.overrideQuotaForOrigin)를
// 받아 주지만 따르지 않아(estimate의 quota도, 쓰기도 그대로) 쓸 수 없다. 대신 페이지의 워커가 시작될 때 붙어서
// IndexedDB의 put을 켜고 끌 수 있는 QuotaExceededError로 바꿔 둔다. 워커에는 페이지 쪽 init 스크립트가 닿지 않아 CDP로 붙는다.
export type StorageFaults = { fail(on: boolean): Promise<void>; close(): void };

export async function injectStorageFaults(page: Page, port = debugPort): Promise<StorageFaults> {
  const version = (await (await fetch(`http://127.0.0.1:${port}/json/version`)).json()) as { webSocketDebuggerUrl: string };
  const socket = new WebSocket(version.webSocketDebuggerUrl);
  await new Promise<void>((resolve, reject) => { socket.onopen = () => resolve(); socket.onerror = () => reject(Error('Cannot reach the browser control port')); });
  let counter = 0;
  const waiting = new Map<number, (result: unknown) => void>();
  const workers = new Set<string>();
  const send = (method: string, params: object = {}, sessionId?: string) =>
    new Promise<unknown>((resolve) => {
      const id = ++counter;
      waiting.set(id, resolve);
      socket.send(JSON.stringify({ id, method, params, sessionId }));
    });
  const patch = `(() => {
    if (self.__sbxPatched) return;
    self.__sbxPatched = true;
    self.__failQuota = false;
    const put = IDBObjectStore.prototype.put;
    IDBObjectStore.prototype.put = function (...args) {
      if (self.__failQuota) throw new DOMException('The quota has been exceeded.', 'QuotaExceededError');
      return put.apply(this, args);
    };
  })()`;
  socket.onmessage = (event) => {
    const message = JSON.parse(String(event.data)) as { id?: number; result?: unknown; method?: string; sessionId?: string; params?: { sessionId: string; targetInfo: { type: string } } };
    if (message.id !== undefined) waiting.get(message.id)?.(message.result);
    else if (message.method === 'Target.attachedToTarget' && message.params) {
      const { sessionId, targetInfo } = message.params;
      void (async () => {
        if (targetInfo.type === 'worker') {
          await send('Runtime.evaluate', { expression: patch }, sessionId);
          workers.add(sessionId);
        }
        await send('Runtime.runIfWaitingForDebugger', {}, sessionId);
      })();
    }
  };
  // 이 페이지의 대상에 붙어 그 페이지가 만드는 전용 워커에 자동으로 붙는다(워커가 첫 줄을 돌리기 전에 멈춘다).
  const own = await page.context().newCDPSession(page);
  const { targetInfo } = await own.send('Target.getTargetInfo');
  await own.detach();
  const { sessionId } = (await send('Target.attachToTarget', { targetId: targetInfo.targetId, flatten: true })) as { sessionId: string };
  await send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: true, flatten: true }, sessionId);
  return {
    async fail(on) {
      if (!workers.size) throw Error('No worker was patched');
      await Promise.all([...workers].map((id) => send('Runtime.evaluate', { expression: `self.__failQuota = ${on}` }, id)));
    },
    close: () => socket.close(),
  };
}
