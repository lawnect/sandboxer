// 게스트 에이전트의 고수준 API와 데몬 감독(죽으면 다시 띄움). 페이지와 Node 시험이 같이 쓴다.
import { AgentConnection, AgentError, type EventHandler, type Hello, type RequestOptions, type Transport } from './connection.ts';
import { fromBase64 } from './frame.ts';

export type Spawn = () => Promise<Transport>;

export type ExecArgs = {
  argv?: string[];
  shell?: string;
  cwd?: string;
  env?: Record<string, string>;
  input?: string;
  inputBase64?: string;
  stdin?: 'pipe';
  timeoutSeconds?: number;
  maxOutputBytes?: number;
};

export type ExecResult = {
  pid: number;
  exitCode: number | null;
  signal: string | null;
  timedOut: boolean;
  truncated: boolean;
  killed: boolean;
  durationMs: number;
  stdoutBytes: number;
  stderrBytes: number;
};

export type ExecOutput = ExecResult & { stdout: Uint8Array; stderr: Uint8Array };

export type FileInfo = { name?: string; path?: string; type: 'file' | 'dir' | 'symlink' | 'other'; size: number; mode: number; modified: number; target?: string };

export type Tab = { id: string; url: string; title: string; active: boolean };

export type ReadNode = {
  ref?: string; role: string; name?: string; value?: string; url?: string; level?: number;
  focused?: boolean; checked?: boolean; disabled?: boolean; expanded?: boolean; selected?: boolean; required?: boolean; readonly?: boolean;
};

export type PageRead = { tab: string; url: string; title: string; nodes: ReadNode[]; truncated: boolean };
export type PageState = { tab: string; url: string; title: string; loaded: boolean; download?: boolean };
export type WaitOptions = { tab?: string; waitUntil?: 'load' | 'domcontentloaded' | 'networkidle' | 'none'; timeoutSeconds?: number };

function concat(parts: Uint8Array[]): Uint8Array {
  const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
  let at = 0;
  for (const p of parts) { out.set(p, at); at += p.length; }
  return out;
}

// data 이벤트를 모아 하나로 잇는다.
function collector(extra?: EventHandler) {
  const parts: Uint8Array[] = [];
  const onEvent: EventHandler = (name, data) => {
    if (name === 'data') parts.push(fromBase64(data.data));
    else extra?.(name, data);
  };
  return { onEvent, bytes: () => concat(parts) };
}

export type ClientOptions = {
  // 로그 줄(데몬 stderr와 감독 메시지). 페이지는 콘솔로 보낸다.
  log?: (level: 'debug' | 'warn' | 'error', message: string) => void;
  // 연결할 때마다(처음과 다시 띄운 뒤) 불린다. 페이지는 여기서 session.start를 요청한다.
  onConnect?: (client: AgentClient, hello: Hello) => Promise<void>;
  // 데몬이 죽었을 때 불린다.
  onExit?: (info: { reason: string; stderrTail: string[]; willRestart: boolean }) => void;
  // 윈도 안에서 이만큼 넘게 죽으면 더 띄우지 않는다.
  maxRestarts?: number;
  restartWindowMs?: number;
  // 정해 두면 데몬이 죽은 뒤 이만큼 기다렸다가 요청이 없어도 다시 띄운다(브라우저를 되살리려고). 비우면 다음 요청 때 띄운다.
  restartDelayMs?: number;
  helloTimeoutMs?: number;
};

export class AgentClient {
  private conn: AgentConnection | undefined;
  private pendingConn: AgentConnection | undefined;
  private connecting: Promise<AgentConnection> | undefined;
  private restarts: number[] = [];
  private stopped = false;
  private failure: AgentError | undefined;
  private restartTimer: ReturnType<typeof setTimeout> | undefined;

  private spawn: Spawn;
  private options: ClientOptions;

  constructor(spawn: Spawn, options: ClientOptions = {}) {
    this.spawn = spawn;
    this.options = options;
  }

  private log(level: 'debug' | 'warn' | 'error', message: string) { this.options.log?.(level, message); }

  // 데몬을 띄우고 hello까지 기다린다. 이미 살아 있으면 그대로 둔다.
  async start(): Promise<Hello> {
    return (await this.connection()).hello;
  }

  private connection(): Promise<AgentConnection> {
    if (this.stopped) return Promise.reject(new AgentError('exited', 'The guest agent client was closed'));
    if (this.failure) return Promise.reject(this.failure);
    if (this.conn?.alive) return Promise.resolve(this.conn);
    this.connecting ??= this.connect().finally(() => { this.connecting = undefined; });
    return this.connecting;
  }

  private async connect(): Promise<AgentConnection> {
    const now = Date.now();
    const window = this.options.restartWindowMs ?? 60_000;
    this.restarts = this.restarts.filter((t) => now - t < window);
    if (this.restarts.length > (this.options.maxRestarts ?? 5)) {
      this.failure = new AgentError('exited', 'The guest agent keeps stopping; giving up after ' + this.restarts.length + ' starts in ' + window / 1000 + ' s');
      this.log('error', this.failure.message);
      throw this.failure;
    }
    this.restarts.push(now);
    const transport = await this.spawn();
    if (this.stopped) {
      transport.kill();
      throw new AgentError('exited', 'The guest agent client was closed');
    }
    const conn = await AgentConnection.open(transport, {
      onLog: (line) => this.log(/ ERROR /.test(line) ? 'error' : / WARN /.test(line) ? 'warn' : 'debug', 'agent: ' + line),
      helloTimeoutMs: this.options.helloTimeoutMs,
    });
    if (this.stopped) {
      conn.close();
      throw new AgentError('exited', 'The guest agent client was closed');
    }
    this.pendingConn = conn;
    this.log('debug', 'agent connected: ' + JSON.stringify({ agent: conn.hello.agent, version: conn.hello.version }));
    try {
      if (this.options.onConnect) {
        // onConnect가 끝날 때까지 외부 요청이 아직 준비되지 않은 연결을 쓰지 못하게 별도 손잡이를 넘긴다.
        const initClient = new AgentClient(() => Promise.reject(new AgentError('exited', 'The guest agent client is initializing')), {});
        initClient.conn = conn;
        await this.options.onConnect(initClient, conn.hello);
      }
      if (this.stopped) throw new AgentError('exited', 'The guest agent client was closed');
    } catch (error) {
      if (!this.stopped) this.log('error', 'agent connect hook failed: ' + String(error));
      conn.close();
      throw error;
    } finally {
      if (this.pendingConn === conn) this.pendingConn = undefined;
    }
    this.conn = conn;
    conn.closed.then(({ reason, stderrTail }) => {
      if (this.conn === conn) this.conn = undefined;
      if (this.stopped) return;
      const willRestart = !this.failure;
      this.log('error', 'The guest agent stopped: ' + reason + (stderrTail.length ? ' | last log: ' + stderrTail.slice(-5).join(' / ') : ''));
      this.options.onExit?.({ reason, stderrTail, willRestart });
      const delay = this.options.restartDelayMs;
      if (willRestart && delay !== undefined) {
        clearTimeout(this.restartTimer);
        this.restartTimer = setTimeout(() => {
          if (!this.stopped) this.start().catch((error) => this.log('error', 'The guest agent could not be restarted: ' + String(error)));
        }, delay);
      }
    });
    return conn;
  }

  // 요청 하나. 데몬이 죽어 있으면 먼저 다시 띄운다. 요청이 진행되는 동안 죽으면 `exited` 오류로 끝난다(다시 보내지 않는다).
  async request<R = any>(op: string, args: object = {}, options: RequestOptions = {}): Promise<R> {
    return (await this.connection()).request<R>(op, args, options);
  }

  async requestWithId<R = any>(op: string, args: object = {}, options: RequestOptions = {}) {
    return (await this.connection()).requestWithId<R>(op, args, options);
  }

  // 클라이언트를 끝낸다. 데몬은 모든 자식과 Chromium을 정리하고 끝난다.
  close() {
    this.stopped = true;
    clearTimeout(this.restartTimer);
    this.pendingConn?.close();
    this.pendingConn = undefined;
    this.conn?.close();
    this.conn = undefined;
  }

  // --- 세션 ---
  session = {
    // keepLogins가 참이면 Chromium 프로필을 데이터 디스크(/home)에 둔다. 경로는 데몬이 정하며 브라우저를 새로 띄울 때만 적용된다.
    start: (url?: string, { keepLogins, ...options }: RequestOptions & { keepLogins?: boolean } = {}) =>
      this.request<{ display: string; browser: string; browserPid: number }>('session.start', { ...(url ? { url } : {}), ...(keepLogins === undefined ? {} : { keepLogins }) }, options),
    status: () => this.request<{ display: boolean; browser: boolean; browserPid?: number }>('session.status'),
  };

  // --- 명령 ---
  // 명령을 시작한다. 출력은 onOutput으로 흐르고, done은 끝나면 이행한다.
  exec(args: ExecArgs, handlers: { onStdout?: (b: Uint8Array) => void; onStderr?: (b: Uint8Array) => void; onStarted?: (pid: number) => void; input?: RequestOptions['input']; signal?: AbortSignal } = {}) {
    const handle = this.requestWithId<ExecResult>('exec.start', args, {
      signal: handlers.signal,
      input: handlers.input,
      onEvent: (name, data) => {
        if (name === 'stdout') handlers.onStdout?.(fromBase64(data.data));
        else if (name === 'stderr') handlers.onStderr?.(fromBase64(data.data));
        else if (name === 'started') handlers.onStarted?.(data.pid);
      },
    });
    const id = handle.then((h) => h.id);
    id.catch(() => {});
    return {
      id,
      done: handle.then((h) => h.done),
      kill: async (signal?: 'KILL' | 'TERM' | 'INT' | 'HUP') => {
        const h = await handle;
        return (await this.request<{ signaled: boolean }>('exec.kill', { target: h.id, signal })).signaled;
      },
    };
  }

  // 명령을 돌리고 출력을 모아 돌려준다.
  async run(args: ExecArgs, signal?: AbortSignal): Promise<ExecOutput> {
    const out: Uint8Array[] = [];
    const err: Uint8Array[] = [];
    const job = this.exec(args, { onStdout: (b) => out.push(b), onStderr: (b) => err.push(b), signal });
    const result = await job.done;
    return { ...result, stdout: concat(out), stderr: concat(err) };
  }

  // --- 파일(agent 계정) ---
  files = {
    read: async (path: string, range: { offset?: number; length?: number } = {}) => {
      const c = collector();
      const result = await this.request<{ size: number; bytes: number; eof: boolean }>('files.read', { path, ...range }, { onEvent: c.onEvent });
      return { ...result, data: c.bytes() };
    },
    write: (path: string, data: Uint8Array | string | ReadableStream<Uint8Array>, options: { mode?: number; disposition?: 'overwrite' | 'create' | 'append'; parents?: boolean } = {}) =>
      this.request<{ bytes: number; size: number }>('files.write', { path, ...options }, { input: data }),
    list: (path: string, limit?: number) => this.request<{ path: string; entries: FileInfo[]; truncated: boolean }>('files.list', { path, limit }),
    stat: (path: string, follow = false) => this.request<FileInfo>('files.stat', { path, follow }),
    mkdir: (path: string, options: { mode?: number; parents?: boolean } = {}) => this.request('files.mkdir', { path, ...options }),
    remove: (path: string, recursive = false) => this.request('files.remove', { path, recursive }),
    rename: (from: string, to: string, overwrite = false) => this.request('files.rename', { from, to, overwrite }),
  };

  // --- 내려받기 폴더와 클립보드(browser 계정) ---
  downloads = {
    list: async () => (await this.request<{ files: { name: string; size: number; modified: number; partial?: boolean }[] }>('downloads.list')).files,
    put: async (name: string, data: ReadableStream<Uint8Array> | Uint8Array, size: number, signal?: AbortSignal) =>
      (await this.request<{ name: string }>('downloads.put', { name, size }, { input: data, signal })).name,
    get: async (name: string, onChunk: (b: Uint8Array) => void, signal?: AbortSignal) =>
      (await this.request<{ bytes: number }>('downloads.get', { name }, { signal, onEvent: (n, d) => { if (n === 'data') onChunk(fromBase64(d.data)); } })).bytes,
  };

  clipboard = {
    read: async () => {
      const c = collector();
      await this.request('clipboard.read', {}, { onEvent: c.onEvent });
      return new TextDecoder().decode(c.bytes());
    },
  };

  input = {
    // 글자를 게스트 클립보드에 올린다. 게스트가 클립보드 소유자가 되면 ready 이벤트가 한 번 오고, 호스트가 그때 Ctrl+V를 누른다.
    // 앱이 글자를 가져가면 끝나고, 기한 안에 가져가지 않으면 요청 대상 목록이 담긴 오류로 끝난다. 다시 누르게 하는 재시도는 없다.
    paste: (text: string, onReady: () => void, signal?: AbortSignal) =>
      this.request('input.paste', {}, { input: text, signal, onEvent: (n) => { if (n === 'ready') onReady(); } }),
  };

  // --- 브라우저 ---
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
      const c = collector();
      const result = await this.request<{ format: 'png'; bytes: number; width: number; height: number }>('browser.screenshot', options, { onEvent: c.onEvent });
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
}
