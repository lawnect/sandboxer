// 호스트와 이어진 WebSocket 하나와 끊겼을 때의 다시 잇기(resume).
//
// ## 목적
//   - `hello`→`welcome`으로 세션을 열고, 끊기면 `resumeToken`으로 같은 세션에 다시 붙는다(토큰은 쓸 때마다 바뀐다).
//   - 다시 붙을 수 없으면 `lost`로 알려 세션을 끝내게 한다.
//
// ## 불변식
//   - 호스트가 보낸 메시지는 모두 `parseHostMessage`를 통과한 것만 위로 올린다. 어긋나면 연결을 닫는다(프로토콜 오류).
//   - 한 번에 소켓 하나. 다시 잇는 동안 보내려던 메시지는 버린다(호스트가 이미 끊김으로 보고 요청을 실패시켰다). 다시 붙으면 위쪽이 `open`에서 상태를 다시 알린다.
//   - 호스트가 닫기(`closed`)를 보내거나 연결을 가져가면(4001) 다시 잇지 않는다.
//   - resumeToken은 로그·화면에 쓰지 않는다.
import {
  PROTOCOL_VERSION, parseHostMessage,
  type Capability, type HostMessage, type PageMessage, type RejectReason, type Welcome,
} from '../../../protocol/host.v1.ts';

export const CAPABILITIES_OFFERED: Capability[] = ['exec', 'files', 'browser', 'control'];

// 소켓을 열거나 첫 답을 기다리는 시간.
const OPEN_TIMEOUT_MS = 10_000;
// 끊긴 뒤 다시 붙기를 포기하기까지의 시간. 호스트가 정한 유예(기본 120초)보다 짧다.
const RESUME_WINDOW_MS = 90_000;
const BACKOFF_MS = [0, 500, 1000, 2000, 4000, 8000];

export type OpenFailure = RejectReason | 'unreachable' | 'protocol';

export type LinkHandlers = {
  // welcome·resumed 말고 호스트가 보낸 메시지.
  message(message: Exclude<HostMessage, Welcome>): void;
  // 연결이 끊겨 다시 붙는 중이다.
  reconnecting(): void;
  // 다시 붙었다(resume) / 다른 창의 새 세션을 가져왔다(adopt).
  open(kind: 'resumed' | 'adopted'): void;
  // 더는 이어갈 수 없다.
  lost(reason: 'connection_lost' | 'invalid_resume' | 'protocol' | 'replaced'): void;
  log(level: 'warn' | 'error', message: string, fields?: Record<string, unknown>): void;
};

type Ws = Pick<WebSocket, 'send' | 'close' | 'readyState' | 'addEventListener' | 'removeEventListener'> & { onclose: unknown; onmessage: unknown; onerror: unknown };
export type SocketFactory = (url: string) => Ws;

function openSocket(url: string, make: SocketFactory, timeoutMs = OPEN_TIMEOUT_MS): Promise<Ws> {
  return new Promise((resolve, reject) => {
    let ws: Ws;
    try { ws = make(url); } catch (error) { reject(error); return; }
    const timer = setTimeout(() => { cleanup(); ws.close(); reject(new Error('timed out opening the connection')); }, timeoutMs);
    const cleanup = () => { clearTimeout(timer); ws.removeEventListener('open', onOpen); ws.removeEventListener('error', onFail); ws.removeEventListener('close', onFail); };
    const onOpen = () => { cleanup(); resolve(ws); };
    const onFail = () => { cleanup(); reject(new Error('the connection could not be opened')); };
    ws.addEventListener('open', onOpen);
    ws.addEventListener('error', onFail);
    ws.addEventListener('close', onFail);
  });
}

// 첫 메시지를 보내고 호스트의 첫 답을 기다린다.
function firstAnswer(ws: Ws, first: PageMessage, timeoutMs = OPEN_TIMEOUT_MS): Promise<{ ok: true; message: HostMessage } | { ok: false; reason: OpenFailure }> {
  return new Promise((resolve) => {
    const finish = (value: { ok: true; message: HostMessage } | { ok: false; reason: OpenFailure }) => {
      clearTimeout(timer);
      ws.removeEventListener('message', onMessage);
      ws.removeEventListener('close', onClose);
      resolve(value);
    };
    const timer = setTimeout(() => { ws.close(); finish({ ok: false, reason: 'unreachable' }); }, timeoutMs);
    const onClose = () => finish({ ok: false, reason: 'unreachable' });
    const onMessage = (event: MessageEvent) => {
      const parsed = typeof event.data === 'string' ? parseHostMessage(event.data) : { ok: false as const, error: 'binary message' };
      if (!parsed.ok) { ws.close(1002, 'protocol error'); finish({ ok: false, reason: 'protocol' }); return; }
      if (parsed.message.t === 'reject') { finish({ ok: false, reason: parsed.message.reason }); return; }
      finish({ ok: true, message: parsed.message });
    };
    ws.addEventListener('message', onMessage);
    ws.addEventListener('close', onClose);
    ws.send(JSON.stringify(first));
  });
}

export type OpenResult = { ok: true; link: HostLink; welcome: Welcome } | { ok: false; reason: OpenFailure };

export class HostLink {
  private url: string;
  private handlers: LinkHandlers;
  private make: SocketFactory;
  private socket: Ws;
  private resumeToken: string;
  private closed = false;
  private generation = 0;
  private reconnectTimer: ReturnType<typeof setTimeout> | undefined;
  private reconnectState: 'open' | 'reconnecting' = 'open';

  private constructor(url: string, ws: Ws, resumeToken: string, handlers: LinkHandlers, make: SocketFactory) {
    this.url = url;
    this.socket = ws;
    this.resumeToken = resumeToken;
    this.handlers = handlers;
    this.make = make;
    this.watch(ws);
  }

  // 새 세션을 연다.
  static async connect(url: string, code: string, handlers: LinkHandlers, make: SocketFactory = (u) => new WebSocket(u) as unknown as Ws): Promise<OpenResult> {
    let ws: Ws;
    try { ws = await openSocket(url, make); } catch (error) {
      handlers.log('warn', 'the host connection could not be opened', { error: String(error) });
      return { ok: false, reason: 'unreachable' };
    }
    const answer = await firstAnswer(ws, { t: 'hello', protocolVersion: PROTOCOL_VERSION, code, capabilities: CAPABILITIES_OFFERED });
    if (!answer.ok) {
      ws.close();
      handlers.log('warn', 'the host did not accept the launch', { reason: answer.reason });
      return answer;
    }
    if (answer.message.t !== 'welcome') { ws.close(1002, 'protocol error'); return { ok: false, reason: 'protocol' }; }
    if (answer.message.protocolVersion !== PROTOCOL_VERSION) { ws.close(1002, 'unsupported version'); return { ok: false, reason: 'unsupported_version' }; }
    return { ok: true, link: new HostLink(url, ws, answer.message.resumeToken, handlers, make), welcome: answer.message };
  }

  send(message: PageMessage): boolean {
    if (this.closed || this.reconnectState !== 'open' || this.socket.readyState !== 1) return false;
    this.socket.send(JSON.stringify(message));
    return true;
  }

  get connected() { return !this.closed && this.reconnectState === 'open' && this.socket.readyState === 1; }

  // 다른 창에서 시작한 새 세션을 이 연결로 가져온다(같은 사용자의 두 번째 실행). 새 세션의 resumeToken으로 이 창의 소켓을 바꾸고, 옛 세션은 끝낸다.
  async adopt(resumeToken: string, timeoutMs = 2500): Promise<boolean> {
    if (this.closed) return false;
    const deadline = Date.now() + timeoutMs;
    const gen = ++this.generation;
    clearTimeout(this.reconnectTimer);
    let ws: Ws;
    try { ws = await openSocket(this.url, this.make, Math.max(250, deadline - Date.now())); } catch (error) {
      this.handlers.log('warn', 'the new session could not be taken over: no connection', { error: String(error) });
      return false;
    }
    if (this.closed || this.generation !== gen) { ws.close(); return false; }
    const remaining = deadline - Date.now();
    if (remaining <= 0) { ws.close(); return false; }
    const answer = await firstAnswer(ws, { t: 'resume', protocolVersion: PROTOCOL_VERSION, resumeToken }, remaining);
    if (!answer.ok || answer.message.t !== 'resumed') {
      ws.close();
      this.handlers.log('warn', 'the new session could not be taken over', { reason: answer.ok ? 'unexpected answer' : answer.reason });
      return false;
    }
    if (this.closed || this.generation !== gen) { ws.close(); return false; }
    const old = this.socket;
    this.socket = ws;
    this.resumeToken = answer.message.resumeToken;
    this.reconnectState = 'open';
    clearTimeout(this.reconnectTimer);
    // 옛 소켓은 우리가 닫는다. 끊김으로 보고 다시 잇지 않게 감시를 먼저 끊는다.
    old.onclose = null;
    old.onmessage = null;
    try { if (old.readyState === 1) old.send(JSON.stringify({ t: 'closed', reason: 'superseded' } satisfies PageMessage)); } catch { /* 이미 닫혔다. */ }
    old.close(1000, 'superseded');
    this.watch(ws);
    this.handlers.open('adopted');
    return true;
  }

  // 이 창이 소켓을 놓는다(보내지 않고 닫기). 다른 창이 세션을 가져간 뒤에 쓴다.
  detach() {
    this.closed = true;
    this.generation++;
    clearTimeout(this.reconnectTimer);
    this.socket.onclose = null;
    this.socket.onmessage = null;
    this.socket.close();
  }

  // 세션을 끝낸다. 호스트에게 이유를 알리고 닫는다.
  close(reason: string) {
    if (this.closed) return;
    this.send({ t: 'closed', reason });
    this.detach();
  }

  private watch(ws: Ws) {
    ws.onmessage = (event: MessageEvent) => {
      if (ws !== this.socket) return;
      const parsed = typeof event.data === 'string' ? parseHostMessage(event.data) : { ok: false as const, error: 'binary message' };
      if (!parsed.ok) {
        this.handlers.log('error', 'a host message was refused', { error: parsed.error });
        this.fail('protocol', 1002);
        return;
      }
      const message = parsed.message;
      if (message.t === 'welcome' || message.t === 'reject') { this.fail('protocol', 1002); return; }
      if (message.t === 'resumed') { this.resumeToken = message.resumeToken; return; }
      if (message.t === 'closed') this.closed = true;
      this.handlers.message(message);
    };
    ws.onclose = (event: CloseEvent) => {
      if (ws !== this.socket || this.closed) return;
      if (event.code === 4001) { this.closed = true; this.handlers.lost('replaced'); return; }
      this.handlers.log('warn', 'the host connection dropped', { code: event.code });
      this.reconnect();
    };
    ws.onerror = null;
  }

  private fail(reason: 'protocol', code: number) {
    if (this.closed) return;
    this.closed = true;
    this.generation++;
    clearTimeout(this.reconnectTimer);
    this.socket.onclose = null;
    this.socket.close(code, reason);
    this.handlers.lost(reason);
  }

  private reconnect() {
    if (this.reconnectState === 'reconnecting') return;
    this.reconnectState = 'reconnecting';
    const gen = this.generation;
    this.handlers.reconnecting();
    const startedAt = Date.now();
    let attempt = 0;
    const tryOnce = async () => {
      if (this.closed || this.generation !== gen) return;
      const result = await this.resume(gen);
      if (this.closed || this.generation !== gen) return;
      if (result === 'ok') return;
      if (result === 'rejected' || Date.now() - startedAt > RESUME_WINDOW_MS) {
        this.closed = true;
        this.handlers.lost(result === 'rejected' ? 'invalid_resume' : 'connection_lost');
        return;
      }
      attempt++;
      this.reconnectTimer = setTimeout(tryOnce, BACKOFF_MS[Math.min(attempt, BACKOFF_MS.length - 1)]);
    };
    this.reconnectTimer = setTimeout(tryOnce, BACKOFF_MS[0]);
  }

  private async resume(gen: number): Promise<'ok' | 'rejected' | 'retry'> {
    let ws: Ws;
    try { ws = await openSocket(this.url, this.make); } catch { return 'retry'; }
    if (this.closed || this.generation !== gen) { ws.close(); return 'ok'; }
    const answer = await firstAnswer(ws, { t: 'resume', protocolVersion: PROTOCOL_VERSION, resumeToken: this.resumeToken });
    if (this.closed || this.generation !== gen) { ws.close(); return 'ok'; }
    if (!answer.ok) {
      ws.close();
      if (answer.reason === 'invalid_resume' || answer.reason === 'unsupported_version') {
        this.handlers.log('warn', 'the host refused to resume the session', { reason: answer.reason });
        return 'rejected';
      }
      return 'retry';
    }
    if (answer.message.t !== 'resumed') { ws.close(1002, 'protocol error'); return 'retry'; }
    if (this.closed || this.generation !== gen) { ws.close(); return 'ok'; }
    this.socket = ws;
    this.resumeToken = answer.message.resumeToken;
    this.reconnectState = 'open';
    this.watch(ws);
    this.handlers.open('resumed');
    return 'ok';
  }
}
