// 호스트 쪽에서 본 샌드박스 세션 하나: 페이지와 이어진 WebSocket, 에이전트 요청, 제어 상태.
//
// ## 불변식
//   - 한 세션에 연결은 하나다. 새 연결(resume)이 오면 앞의 연결을 닫는다.
//   - 연결이 끊기면 진행 중인 요청은 모두 `connection_lost`로 끝난다. 다시 붙은 뒤 호스트가 다시 보낸다.
//   - 요청은 id마다 결과가 한 번만 온다. 늦게 온 결과와 모르는 id의 결과는 버린다.
//   - 세션이 끝나면(`closed`) 모든 요청이 `session_closed`로 끝나고 resume 토큰은 쓸 수 없다.
import { EventEmitter } from 'node:events';
import type { WebSocket } from 'ws';
import {
  CLOSED_REASON_PATTERN, MAX_INPUT_BYTES, parsePageMessage,
  type Capability, type Control, type ExecArgs, type ExecResult, type FileInfo, type HostMessage, type HostOp, type PageMessage,
  type PageRead, type PageState, type Request, type Settings, type Tab, type Visibility, type WaitOptions,
} from '../../protocol/host.v1.ts';
import { SandboxError } from './errors.ts';

export type User = { id: string; displayName: string };

export type RequestOptions = {
  // 중간 결과(stdout, stderr, data 조각 등)를 받는다. data는 이미 base64를 풀었다.
  onProgress?: (name: string, data: Record<string, unknown> | undefined) => void;
  signal?: AbortSignal;
  // 이 시간 안에 결과가 오지 않으면 요청을 취소하고 `timeout`으로 끝낸다. 이용자가 제어 중이라 보류된 시간도 센다.
  waitSeconds?: number;
  // `files.write` 본문
  input?: Uint8Array;
};

export type ExecOutput = ExecResult & { stdout: Buffer; stderr: Buffer };
export type ExecOptions = { onStdout?: (chunk: Buffer) => void; onStderr?: (chunk: Buffer) => void; signal?: AbortSignal; waitSeconds?: number };

// Session이 호스트에게 부탁하는 일. 순환 참조를 피하려고 인터페이스로 둔다.
export interface SessionOwner {
  grantFor(session: Session): { proxyGrant: string };
  forget(session: Session): void;
  supersede(session: Session): void;
  log(level: 'warn' | 'error', message: string, fields?: Record<string, unknown>): void;
  readonly resumeGraceMs: number;
}

type Pending = {
  resolve(value: any): void;
  reject(error: SandboxError): void;
  onProgress?: RequestOptions['onProgress'];
  cleanup(): void;
};

export type SessionEvents = {
  ready: [];
  state: [{ control: Control; visibility: Visibility }];
  control: [Control];
  disconnected: [];
  connected: [];
  closed: [{ reason: string; by: 'host' | 'page' }];
};

export class Session extends EventEmitter<SessionEvents> {
  readonly id: string;
  readonly subject: string;
  readonly user: User;
  readonly settings: Settings;
  readonly capabilities: Capability[];
  // 페이지가 마지막으로 알린 상태. 이용자가 제어하는 동안 호스트는 시간 제한을 걸 수 있다.
  control: Control = 'agent';
  controlSince = Date.now();
  visibility: Visibility = 'visible';
  // 게스트가 부팅되어 에이전트가 요청을 받을 수 있는지.
  isReady = false;
  isClosed = false;
  // false로 두면 프록시 세션 연장을 더 해 주지 않는다. 지금 grant가 끝나면 샌드박스는 네트워크를 잃는다(세션은 그대로다).
  proxyGrants = true;
  readonly createdAt = Date.now();

  private owner: SessionOwner;
  private socket: WebSocket | null = null;
  private pending = new Map<number, Pending>();
  private nextId = 1;
  private lastGrantAt = 0;
  private resumeTokenHash = '';
  private resumeDeadline = 0;
  private disconnectedAt = 0;
  private graceTimer: NodeJS.Timeout | undefined;
  private readyWaiters: { resolve(): void; reject(error: SandboxError): void }[] = [];

  constructor(owner: SessionOwner, init: { id: string; subject: string; user: User; settings: Settings; capabilities: Capability[] }) {
    super();
    this.owner = owner;
    this.id = init.id;
    this.subject = init.subject;
    this.user = init.user;
    this.settings = init.settings;
    this.capabilities = init.capabilities;
  }

  get connected() { return this.socket !== null; }

  // --- 호스트 객체가 쓰는 부분 ---

  /** @internal */
  setResumeToken(hash: string) {
    this.resumeTokenHash = hash;
    this.resumeDeadline = Date.now() + this.owner.resumeGraceMs;
  }

  /** @internal 토큰이 이 세션의 지금 토큰이고 아직 쓸 수 있는지. */
  acceptsResume(hash: string): boolean {
    // 연결이 살아 있는 동안(반개방 끊김 직후 재연결 포함)에는 끊긴 뒤 유예 시한에 막히지 않아야 한다.
    return !this.isClosed && this.resumeTokenHash === hash && (this.connected || Date.now() < this.resumeDeadline);
  }

  /** @internal 새 연결을 붙인다. 앞의 연결이 있으면 닫는다. */
  attach(ws: WebSocket) {
    const previous = this.socket;
    this.socket = ws;
    clearTimeout(this.graceTimer);
    this.disconnectedAt = 0;
    if (previous && previous !== ws) {
      this.failPending('connection_lost', 'The page connected again; requests of the old connection ended');
      previous.close(4001, 'replaced');
    }
    ws.on('message', (data, isBinary) => this.onMessage(ws, data, isBinary));
    ws.on('close', () => this.onSocketClosed(ws));
    ws.on('error', (error) => this.owner.log('warn', 'session connection error', { session: this.id, error: String(error) }));
    this.emit('connected');
  }

  private onSocketClosed(ws: WebSocket) {
    if (this.socket !== ws) return;
    this.socket = null;
    this.disconnectedAt = Date.now();
    this.resumeDeadline = this.disconnectedAt + this.owner.resumeGraceMs;
    this.failPending('connection_lost', 'The connection to the page was lost');
    if (this.isClosed) return;
    this.emit('disconnected');
    // 시간 안에 다시 붙지 않으면 끝낸다.
    this.graceTimer = setTimeout(() => this.finish('connection_lost', 'host'), this.owner.resumeGraceMs);
    this.graceTimer.unref();
  }

  private send(message: HostMessage): boolean {
    if (!this.socket || this.socket.readyState !== 1) return false;
    this.socket.send(JSON.stringify(message));
    return true;
  }

  /** @internal resume 응답 같은 호스트 메시지를 보낸다. */
  sendHost(message: HostMessage) { return this.send(message); }

  private onMessage(ws: WebSocket, data: unknown, isBinary: boolean) {
    if (this.socket !== ws) return;
    if (isBinary) { ws.close(1003, 'binary messages are not used'); return; }
    this.handle(String(data), ws);
  }

  // 연결을 맺은 첫 메시지(hello·resume)는 호스트 객체가 읽는다. 그 뒤의 모든 메시지는 이 경로다.
  private handle(raw: string, ws: WebSocket) {
    const message = parsePageMessage(raw);
    if (!message.ok) {
      this.owner.log('warn', 'invalid message from the page', { session: this.id, error: message.error });
      ws.close(1002, 'protocol error');
      return;
    }
    this.dispatch(message.message, ws);
  }

  private dispatch(message: PageMessage, ws: WebSocket) {
    switch (message.t) {
      case 'ready':
        this.isReady = true;
        for (const waiter of this.readyWaiters.splice(0)) waiter.resolve();
        this.owner.supersede(this);
        this.emit('ready');
        return;
      case 'state': {
        const controlChanged = message.control !== this.control;
        this.control = message.control;
        if (controlChanged) this.controlSince = Date.now();
        this.visibility = message.visibility;
        this.emit('state', { control: this.control, visibility: this.visibility });
        if (controlChanged) this.emit('control', this.control);
        return;
      }
      case 'progress': {
        const entry = this.pending.get(message.id);
        if (entry) {
          try { entry.onProgress?.(message.name, message.data); } catch (error) { this.owner.log('warn', 'progress callback failed', { session: this.id, error: String(error) }); }
        }
        return;
      }
      case 'result': {
        const entry = this.pending.get(message.id);
        if (!entry) return;
        this.pending.delete(message.id);
        entry.cleanup();
        if (message.ok) entry.resolve(message.result);
        else entry.reject(new SandboxError(message.error.code, message.error.message));
        return;
      }
      case 'proxyGrantRequest':
        this.answerGrantRequest();
        return;
      case 'closed':
        this.finish(message.reason, 'page');
        return;
      case 'hello':
      case 'resume':
        this.owner.log('warn', 'the page repeated hello or resume', { session: this.id });
        ws.close(1002, 'protocol error');
        return;
    }
  }

  private answerGrantRequest() {
    if (!this.proxyGrants || this.isClosed) return;
    const now = Date.now();
    // 한 세션이 서명을 쏟아 내게 하지 않는다.
    if (now - this.lastGrantAt < 1000) return;
    this.lastGrantAt = now;
    this.send({ t: 'proxyGrant', ...this.owner.grantFor(this) });
  }

  private failPending(code: 'connection_lost' | 'session_closed', message: string) {
    const entries = [...this.pending.values()];
    this.pending.clear();
    for (const entry of entries) {
      entry.cleanup();
      entry.reject(new SandboxError(code, message));
    }
  }

  // --- 호스트 앱이 쓰는 부분 ---

  /** 게스트가 요청을 받을 수 있을 때까지 기다린다. */
  whenReady(options: { timeoutSeconds?: number; signal?: AbortSignal } = {}): Promise<void> {
    if (this.isReady) return Promise.resolve();
    if (this.isClosed) return Promise.reject(new SandboxError('session_closed', 'The session has ended'));
    if (options.signal?.aborted) return Promise.reject(new SandboxError('cancelled', 'Waiting for the sandbox was cancelled'));
    return new Promise((resolve, reject) => {
      const waiter = { resolve: () => { cleanup(); resolve(); }, reject: (error: SandboxError) => { cleanup(); reject(error); } };
      const timer = options.timeoutSeconds ? setTimeout(() => waiter.reject(new SandboxError('timeout', 'The sandbox was not ready in time')), options.timeoutSeconds * 1000) : undefined;
      const abort = () => waiter.reject(new SandboxError('cancelled', 'Waiting for the sandbox was cancelled'));
      const cleanup = () => {
        clearTimeout(timer);
        options.signal?.removeEventListener('abort', abort);
        const idx = this.readyWaiters.indexOf(waiter);
        if (idx >= 0) this.readyWaiters.splice(idx, 1);
      };
      options.signal?.addEventListener('abort', abort, { once: true });
      this.readyWaiters.push(waiter);
    });
  }

  /** 이용자가 AI에게 제어를 돌려줄 때까지(또는 이미 AI가 제어하면 곧바로) 기다린다. 요청은 이 기다림 없이도 보낼 수 있고, 페이지가 알아서 붙잡아 둔다. */
  waitForAgentControl(options: { timeoutSeconds?: number } = {}): Promise<void> {
    if (this.control === 'agent') return Promise.resolve();
    if (this.isClosed) return Promise.reject(new SandboxError('session_closed', 'The session has ended'));
    return new Promise((resolve, reject) => {
      const timer = options.timeoutSeconds ? setTimeout(() => { this.off('control', onControl); this.off('closed', onClosed); reject(new SandboxError('timeout', 'The user kept control')); }, options.timeoutSeconds * 1000) : undefined;
      const done = () => { clearTimeout(timer); this.off('control', onControl); this.off('closed', onClosed); };
      const onControl = (control: Control) => { if (control === 'agent') { done(); resolve(); } };
      const onClosed = () => { done(); reject(new SandboxError('session_closed', 'The session has ended')); };
      this.on('control', onControl);
      this.on('closed', onClosed);
    });
  }

  /** 에이전트 동작 하나를 보내고 결과를 기다린다. 대부분은 `exec`, `files`, `browser`를 쓴다. */
  request<R = Record<string, unknown>>(op: HostOp, args: Record<string, unknown> = {}, options: RequestOptions = {}): Promise<R> {
    if (this.isClosed) return Promise.reject(new SandboxError('session_closed', 'The session has ended'));
    if (!this.connected) return Promise.reject(new SandboxError('connection_lost', 'The page is not connected'));
    if (!this.isReady) return Promise.reject(new SandboxError('not_ready', 'The sandbox is still starting; await session.whenReady() first'));
    if (options.signal?.aborted) return Promise.reject(new SandboxError('cancelled', 'The request was cancelled'));
    if (options.input && options.input.length > MAX_INPUT_BYTES) return Promise.reject(new SandboxError('too_large', 'A request body is at most ' + MAX_INPUT_BYTES + ' bytes; split larger files into several writes'));
    const id = this.nextId++;
    return new Promise<R>((resolve, reject) => {
      let timer: NodeJS.Timeout | undefined;
      const abort = () => { this.send({ t: 'cancel', id }); };
      const cleanup = () => { clearTimeout(timer); options.signal?.removeEventListener('abort', abort); };
      this.pending.set(id, { resolve, reject, onProgress: options.onProgress, cleanup });
      options.signal?.addEventListener('abort', abort, { once: true });
      if (options.waitSeconds) {
        timer = setTimeout(() => {
          if (!this.pending.delete(id)) return;
          cleanup();
          this.send({ t: 'cancel', id });
          reject(new SandboxError('timeout', 'No result within ' + options.waitSeconds + ' seconds; the request was cancelled'));
        }, options.waitSeconds * 1000);
      }
      const message: Request = { t: 'request', id, op, args };
      if (options.input) message.input = Buffer.from(options.input).toString('base64');
      if (!this.send(message)) {
        this.pending.delete(id);
        cleanup();
        reject(new SandboxError('connection_lost', 'The page is not connected'));
      }
    });
  }

  // 데이터 조각을 모아 하나로 잇는다.
  private collect(extra?: RequestOptions['onProgress']) {
    const parts: Buffer[] = [];
    const onProgress: NonNullable<RequestOptions['onProgress']> = (name, data) => {
      if (name === 'data' && typeof data?.data === 'string') parts.push(Buffer.from(data.data, 'base64'));
      else extra?.(name, data);
    };
    return { onProgress, bytes: () => Buffer.concat(parts) };
  }

  status = () => this.request<{ display: boolean; browser: boolean; browserPid?: number }>('session.status');

  /** 명령을 돌리고 출력을 모아 돌려준다. 이용자가 제어 중이면 이용자가 돌려줄 때까지 시작되지 않는다. */
  exec = async (args: ExecArgs, options: ExecOptions = {}): Promise<ExecOutput> => {
    const out: Buffer[] = [];
    const err: Buffer[] = [];
    const result = await this.request<ExecResult>('exec.start', args as Record<string, unknown>, {
      signal: options.signal,
      waitSeconds: options.waitSeconds,
      onProgress: (name, data) => {
        if ((name === 'stdout' || name === 'stderr') && typeof data?.data === 'string') {
          const chunk = Buffer.from(data.data, 'base64');
          (name === 'stdout' ? out : err).push(chunk);
          (name === 'stdout' ? options.onStdout : options.onStderr)?.(chunk);
        }
      },
    });
    return { ...result, stdout: Buffer.concat(out), stderr: Buffer.concat(err) };
  };

  files = {
    read: async (path: string, range: { offset?: number; length?: number } = {}, options: { signal?: AbortSignal; waitSeconds?: number } = {}) => {
      const c = this.collect();
      const result = await this.request<{ size: number; bytes: number; eof: boolean }>('files.read', { path, ...range }, { ...options, onProgress: c.onProgress });
      return { ...result, data: c.bytes() };
    },
    // 4 MiB를 넘는 본문은 나누어 이어 쓴다. 중간에 실패하면 앞부분은 파일에 남는다.
    write: async (path: string, data: Uint8Array | string, write: { mode?: number; disposition?: 'overwrite' | 'create' | 'append'; parents?: boolean } = {}, options: { signal?: AbortSignal; waitSeconds?: number } = {}) => {
      const bytes = typeof data === 'string' ? Buffer.from(data, 'utf8') : data;
      let totalBytes = 0;
      let size = 0;
      let at = 0;
      do {
        const part = bytes.subarray(at, at + MAX_INPUT_BYTES);
        const disposition = at === 0 ? write.disposition : 'append';
        const chunk = await this.request<{ bytes: number; size: number }>('files.write', { path, ...write, disposition }, { ...options, input: part });
        totalBytes += chunk.bytes;
        size = chunk.size;
        at += part.length;
      } while (at < bytes.length);
      return { bytes: totalBytes, size };
    },
    list: (path: string, limit?: number) => this.request<{ path: string; entries: FileInfo[]; truncated: boolean }>('files.list', { path, limit }),
    stat: (path: string, follow = false) => this.request<FileInfo>('files.stat', { path, follow }),
    mkdir: (path: string, options: { mode?: number; parents?: boolean } = {}) => this.request('files.mkdir', { path, ...options }),
    remove: (path: string, recursive = false) => this.request('files.remove', { path, recursive }),
    rename: (from: string, to: string, overwrite = false) => this.request('files.rename', { from, to, overwrite }),
  };

  browser = {
    tabs: () => this.request<{ tabs: Tab[] }>('browser.tabs.list').then((r) => r.tabs),
    newTab: (url?: string) => this.request<{ tab: { id: string } }>('browser.tabs.new', url ? { url } : {}).then((r) => r.tab.id),
    closeTab: (tab: string) => this.request('browser.tabs.close', { tab }),
    activateTab: (tab: string) => this.request('browser.tabs.activate', { tab }),
    navigate: (url: string, options: WaitOptions = {}) => this.request<PageState>('browser.navigate', { url, ...options }),
    back: (options: WaitOptions = {}) => this.request<PageState>('browser.back', options),
    forward: (options: WaitOptions = {}) => this.request<PageState>('browser.forward', options),
    reload: (options: WaitOptions = {}) => this.request<PageState>('browser.reload', options),
    screenshot: async (options: { tab?: string; clip?: { x: number; y: number; width: number; height: number } } = {}) => {
      const c = this.collect();
      const result = await this.request<{ format: 'png'; bytes: number; width: number; height: number }>('browser.screenshot', options, { onProgress: c.onProgress });
      return { ...result, data: c.bytes() };
    },
    read: (options: { tab?: string; maxNodes?: number } = {}) => this.request<PageRead>('browser.read', options),
    click: (target: { ref: string } | { x: number; y: number }, options: { tab?: string; button?: 'left' | 'right' | 'middle'; clickCount?: number } = {}) =>
      this.request<{ x: number; y: number }>('browser.click', { ...target, ...options }),
    type: (text: string, options: { tab?: string; ref?: string } = {}) => this.request('browser.type', { text, ...options }),
    fill: (ref: string, text: string, options: { tab?: string } = {}) => this.request('browser.fill', { ref, text, ...options }),
    key: (key: string, options: { tab?: string } = {}) => this.request('browser.key', { key, ...options }),
    scroll: (options: { tab?: string; ref?: string; x?: number; y?: number; deltaX?: number; deltaY?: number }) => this.request('browser.scroll', options),
  };

  /** 세션을 끝낸다. 페이지는 게스트를 멈추고 끝났음을 보여 준다. */
  close(reason = 'host_ended'): void {
    if (this.isClosed) return;
    const safeReason = CLOSED_REASON_PATTERN.test(reason) ? reason : 'host_ended';
    this.send({ t: 'closed', reason: safeReason });
    this.finish(safeReason, 'host');
  }

  /** 연결만 끊고 세션은 둔다(페이지가 resume으로 다시 붙을 수 있다). 시험이나 강제 재연결에 쓴다. */
  dropConnection(): void {
    this.socket?.terminate();
  }

  /** @internal */
  finish(reason: string, by: 'host' | 'page') {
    if (this.isClosed) return;
    this.isClosed = true;
    clearTimeout(this.graceTimer);
    this.failPending('session_closed', 'The session ended (' + reason + ')');
    for (const waiter of this.readyWaiters.splice(0)) waiter.reject(new SandboxError('session_closed', 'The session has ended'));
    const ws = this.socket;
    this.socket = null;
    ws?.close(1000, 'closed');
    this.owner.forget(this);
    this.emit('closed', { reason, by });
  }
}
