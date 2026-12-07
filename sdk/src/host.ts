// 호스트 쪽 참고 구현: 로그인 왕복(일회용 code), WebSocket 서버, 세션, 프록시 grant 서명.
//
// ## 목적
//   - 샌드박스 페이지가 호스트에 붙는 길(https://… #host=…&code=…&state=…)을 호스트 앱이 몇 줄로 열게 한다.
//   - 호스트 앱은 이용자를 자기 로그인 세션으로 알아보고(`authorize`), 붙은 세션으로 명령·파일·브라우저 동작을 보낸다.
//
// ## 파이프라인
//
//	GET <authorizeUrl>?state&redirect → 앱이 로그인 확인 → [SandboxHost.authorize] → 페이지 주소로 302
//	페이지 → WebSocket(Origin 확인) → hello{code} → [SandboxHost] code 소비 → welcome{subject, proxyGrant, resumeToken, diskKey}
//	이후 → [Session] 요청·결과·상태 / 끊기면 resume{resumeToken}
//
// ## 불변식
//   - code는 한 번만 쓰이고 `codeTtlSeconds`(기본 60초) 안에서만 쓰인다. 사용자 id와 이메일은 subject·diskKey·JWT 어디에도 들어가지 않는다.
//   - `redirect`는 설정한 샌드박스 출처와 정확히 같을 때만 따른다(열린 리디렉션이 아니다). WebSocket은 그 출처의 Origin만 받는다.
//   - resume 토큰은 쓸 때마다 바뀌고 한 번만 쓸 수 있다. 세션이 끝나면 쓸 수 없다.
//   - 같은 subject의 새 세션이 `ready`가 되면 앞의 세션은 `superseded`로 끝난다(한 사용자에 샌드박스 하나).
import { EventEmitter } from 'node:events';
import type { IncomingMessage, Server } from 'node:http';
import type { Duplex } from 'node:stream';
import { WebSocketServer, type WebSocket } from 'ws';
import {
  CAPABILITIES, MAX_MESSAGE_BYTES, PROTOCOL_VERSION, parseHostMessage, parsePageMessage,
  type Capability, type HostMessage, type RejectReason, type Settings,
} from '../../protocol/host.v1.ts';
import { AuthorizeError } from './errors.ts';
import { Signer, deriveDiskKey, deriveSandboxId, deriveSubject, fingerprint, random, secretBytes, type Secret, type SigningKey } from './crypto.ts';
import { Session, type SessionOwner, type User } from './session.ts';

export type HostOptions = {
  // 관리 콘솔에 등록한 호스트 id.
  hostId: string;
  // 샌드박스 페이지의 출처(예: https://sandbox.example.com). 로그인 왕복의 돌아갈 곳과 WebSocket의 Origin을 이 목록으로 거른다.
  sandboxOrigins: string[];
  // 사용자 id에서 subject를 만드는 비밀값(32바이트 이상). 바꾸면 모든 사용자의 subject와 디스크 이름이 바뀐다.
  subjectSecret: Secret;
  // (호스트, subject)마다 디스크 열쇠를 만드는 비밀값(32바이트 이상). 잃어버리면 암호화된 디스크를 열 수 없다.
  diskKeySecret: Secret;
  // proxyGrant에 서명하는 키. 공개키는 관리 콘솔에 같은 kid로 등록한다.
  signing: SigningKey;
  // 샌드박스 서버의 `--proxy-id`(JWT의 aud). 기본값은 첫 샌드박스 출처의 호스트 이름이다.
  proxyAudience?: string;
  codeTtlSeconds?: number;
  proxyGrantTtlSeconds?: number;
  resumeGraceSeconds?: number;
  pingIntervalSeconds?: number;
  // 사용자마다 설치할 꾸러미 같은 설정. 호스트 관리자가 정하고 AI는 바꿀 수 없다.
  settings?: (user: User) => Settings | Promise<Settings>;
  log?: (level: 'warn' | 'error', message: string, fields?: Record<string, unknown>) => void;
};

export type HostEvents = { session: [Session] };

// code에 묶여 저장되는 값.
type PendingCode = { user: User; expiresAt: number };

const STATE_PATTERN = /^[A-Za-z0-9_-]{16,128}$/;
const PAGE_PATHS = new Set(['/', '/ko', '/ko/']);

export class SandboxHost extends EventEmitter<HostEvents> implements SessionOwner {
  readonly options: HostOptions;
  readonly resumeGraceMs: number;
  private origins: Set<string>;
  private subjectKey: Buffer;
  private diskKeyKey: Buffer;
  private signer: Signer;
  private audience: string;
  private codeTtlMs: number;
  private grantTtlSeconds: number;
  private codes = new Map<string, PendingCode>();
  private byId = new Map<string, Session>();
  private byResume = new Map<string, Session>();
  private wss = new WebSocketServer({ noServer: true, maxPayload: MAX_MESSAGE_BYTES });
  private timers: NodeJS.Timeout[] = [];
  private alive = new WeakMap<WebSocket, boolean>();
  private closed = false;

  constructor(options: HostOptions) {
    super();
    if (!/^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(options.hostId)) throw new RangeError('hostId must be lowercase letters, digits and hyphens');
    if (options.sandboxOrigins.length === 0) throw new RangeError('sandboxOrigins needs at least one origin');
    this.options = options;
    this.origins = new Set(options.sandboxOrigins.map(originOf));
    this.subjectKey = secretBytes('subjectSecret', options.subjectSecret);
    this.diskKeyKey = secretBytes('diskKeySecret', options.diskKeySecret);
    this.signer = new Signer(options.signing);
    this.audience = options.proxyAudience ?? new URL(options.sandboxOrigins[0]).hostname.toLowerCase();
    this.codeTtlMs = (options.codeTtlSeconds ?? 60) * 1000;
    this.grantTtlSeconds = options.proxyGrantTtlSeconds ?? 300;
    this.resumeGraceMs = (options.resumeGraceSeconds ?? 120) * 1000;
    const sweep = setInterval(() => this.sweepCodes(), 15_000);
    const ping = setInterval(() => this.pingAll(), (options.pingIntervalSeconds ?? 20) * 1000);
    sweep.unref();
    ping.unref();
    this.timers.push(sweep, ping);
    this.wss.on('connection', (ws) => this.onConnection(ws));
  }

  log(level: 'warn' | 'error', message: string, fields?: Record<string, unknown>) {
    (this.options.log ?? ((l, m, f) => console[l]('sandboxer sdk: ' + m, f ?? '')))(level, message, fields);
  }

  // --- 로그인 왕복 ---

  /**
   * 페이지가 `authorizeUrl?state=…&redirect=…`로 보낸 요청에 대한 답이다. 호스트 앱이 자기 로그인 세션으로 알아본 `user`를 넘기면
   * 일회용 code를 만들어 페이지로 돌아갈 주소를 돌려준다. 그 주소로 302하면 된다.
   * `state`는 페이지가 정한 값을 그대로 돌려주고, `redirect`는 설정한 샌드박스 출처 안의 페이지(`/` 또는 `/ko`)여야 한다.
   */
  authorize(input: { user: User; state: string | null | undefined; redirect: string | null | undefined }): string {
    if (typeof input.state !== 'string' || !STATE_PATTERN.test(input.state)) throw new AuthorizeError('invalid_state', 'state is missing or malformed');
    let page: URL;
    try { page = new URL(String(input.redirect)); } catch { throw new AuthorizeError('invalid_redirect', 'redirect is not a URL'); }
    if (!this.origins.has(page.origin) || !PAGE_PATHS.has(page.pathname) || page.search || page.hash || page.username || page.password) {
      throw new AuthorizeError('invalid_redirect', 'redirect is not a configured sandbox page');
    }
    if (!input.user.id || input.user.displayName.length === 0 || input.user.displayName.length > 100) throw new RangeError('user needs an id and a display name of 1 to 100 characters');
    const code = random(24);
    this.codes.set(fingerprint(code), { user: input.user, expiresAt: Date.now() + this.codeTtlMs });
    page.hash = 'host=' + encodeURIComponent(this.options.hostId) + '&code=' + code + '&state=' + input.state;
    return page.toString();
  }

  private sweepCodes() {
    const now = Date.now();
    for (const [key, entry] of this.codes) if (entry.expiresAt <= now) this.codes.delete(key);
    for (const [key, session] of this.byResume) if (session.isClosed) this.byResume.delete(key);
  }

  private takeCode(code: string): User | undefined {
    const key = fingerprint(code);
    const entry = this.codes.get(key);
    this.codes.delete(key);
    return entry && entry.expiresAt > Date.now() ? entry.user : undefined;
  }

  // --- WebSocket ---

  /** Node `http.Server`에 WebSocket 길을 단다. 경로가 `path`인 요청만 가져가고 나머지는 건드리지 않는다. */
  attach(server: Server, options: { path: string }) {
    server.on('upgrade', (req, socket, head) => {
      let pathname: string;
      try { pathname = new URL(req.url ?? '/', 'http://localhost').pathname; } catch {
        socket.write('HTTP/1.1 400 Bad Request\r\nConnection: close\r\nContent-Length: 0\r\n\r\n');
        socket.destroy();
        return;
      }
      if (pathname === options.path) this.handleUpgrade(req, socket, head);
    });
  }

  /** WebSocket 업그레이드 한 건을 처리한다. Origin이 설정한 샌드박스 출처가 아니면 403이다. */
  handleUpgrade(req: IncomingMessage, socket: Duplex, head: Buffer) {
    const origin = req.headers.origin;
    if (this.closed || typeof origin !== 'string' || !this.origins.has(origin)) {
      this.log('warn', 'a WebSocket upgrade was refused: the Origin is not a configured sandbox page', { origin: String(origin).slice(0, 100) });
      socket.write('HTTP/1.1 403 Forbidden\r\nConnection: close\r\nContent-Length: 0\r\n\r\n');
      socket.destroy();
      return;
    }
    this.wss.handleUpgrade(req, socket, head, (ws) => this.wss.emit('connection', ws, req));
  }

  private onConnection(ws: WebSocket) {
    this.alive.set(ws, true);
    ws.on('pong', () => this.alive.set(ws, true));
    const onPreHelloError = (error: unknown) => this.log('warn', 'connection error before hello', { error: String(error) });
    ws.on('error', onPreHelloError);
    // 첫 메시지(hello나 resume)가 정해진 시간 안에 오지 않으면 닫는다.
    const timer = setTimeout(() => ws.close(4408, 'no hello'), 10_000);
    timer.unref();
    ws.once('message', (data, isBinary) => {
      clearTimeout(timer);
      if (isBinary) { ws.close(1003, 'binary messages are not used'); return; }
      void this.first(ws, String(data), onPreHelloError).catch((error) => {
        this.log('error', 'handling hello or resume failed', { error: String(error) });
        this.reject(ws, 'unavailable');
      });
    });
    ws.once('close', () => clearTimeout(timer));
  }

  private reject(ws: WebSocket, reason: RejectReason) {
    if (ws.readyState === 1) ws.send(JSON.stringify({ t: 'reject', reason } satisfies HostMessage));
    ws.close(1000, reason);
  }

  private async first(ws: WebSocket, raw: string, onPreHelloError: (error: unknown) => void) {
    const parsed = parsePageMessage(raw);
    if (!parsed.ok) {
      this.log('warn', 'the first message was refused', { error: parsed.error });
      ws.close(1002, 'protocol error');
      return;
    }
    const message = parsed.message;
    if (message.t === 'hello') {
      if (message.protocolVersion !== PROTOCOL_VERSION) return this.reject(ws, 'unsupported_version');
      const user = this.takeCode(message.code);
      if (!user) {
        this.log('warn', 'hello refused: the code is unknown, used or expired');
        return this.reject(ws, 'invalid_code');
      }
      await this.open(ws, user, message.capabilities, onPreHelloError);
    } else if (message.t === 'resume') {
      if (message.protocolVersion !== PROTOCOL_VERSION) return this.reject(ws, 'unsupported_version');
      const hash = fingerprint(message.resumeToken);
      const session = this.byResume.get(hash);
      if (!session || !session.acceptsResume(hash)) {
        this.log('warn', 'resume refused: the token is unknown, used, expired or its session ended');
        return this.reject(ws, 'invalid_resume');
      }
      this.byResume.delete(hash);
      const next = this.newResumeToken(session);
      ws.off('error', onPreHelloError);
      session.attach(ws);
      session.sendHost({ t: 'resumed', resumeToken: next });
    } else {
      ws.close(1002, 'the first message must be hello or resume');
    }
  }

  private newResumeToken(session: Session): string {
    const token = random(24);
    const hash = fingerprint(token);
    this.byResume.set(hash, session);
    session.setResumeToken(hash);
    return token;
  }

  private async open(ws: WebSocket, user: User, capabilities: Capability[], onPreHelloError: (error: unknown) => void) {
    const subject = deriveSubject(this.subjectKey, this.options.hostId, user.id);
    const settings = (await this.options.settings?.(user)) ?? {};
    // 설정을 기다리는 사이 호스트가 닫히거나 소켓이 끊겼으면 세션을 등록하지 않는다.
    if (this.closed || ws.readyState !== 1) {
      ws.close(1000, 'closed');
      return;
    }
    const session = new Session(this, { id: random(16), subject, user, settings, capabilities: capabilities.filter((c) => CAPABILITIES.includes(c)) });
    const resumeToken = random(24);
    const welcome: HostMessage = {
      t: 'welcome', protocolVersion: PROTOCOL_VERSION, sessionId: session.id, subject, displayName: user.displayName,
      proxyGrant: this.grantFor(session).proxyGrant, resumeToken,
      diskKey: deriveDiskKey(this.diskKeyKey, this.options.hostId, subject), settings,
    };
    const checked = parseHostMessage(welcome);
    if (!checked.ok) {
      // 호스트 앱이 만든 값(표시 이름, 설정)이 프로토콜에 맞지 않는다. 페이지가 거절하기 전에 여기서 알린다.
      this.log('error', 'the welcome message is invalid: ' + checked.error);
      this.reject(ws, 'unavailable');
      return;
    }
    const resumeHash = fingerprint(resumeToken);
    this.byResume.set(resumeHash, session);
    session.setResumeToken(resumeHash);
    this.byId.set(session.id, session);
    ws.off('error', onPreHelloError);
    session.attach(ws);
    session.sendHost(welcome);
    this.emit('session', session);
  }

  // --- SessionOwner ---

  grantFor(session: Session): { proxyGrant: string } {
    const now = Math.floor(Date.now() / 1000);
    return {
      proxyGrant: this.signer.sign({
        iss: this.options.hostId, aud: this.audience, sub: session.subject, sid: deriveSandboxId(this.subjectKey, this.options.hostId, session.subject),
        iat: now, exp: now + this.grantTtlSeconds, jti: random(16),
      }),
    };
  }

  forget(session: Session) {
    this.byId.delete(session.id);
    for (const [hash, owner] of this.byResume) if (owner === session) this.byResume.delete(hash);
  }

  supersede(session: Session) {
    for (const other of [...this.byId.values()]) {
      if (other !== session && other.subject === session.subject && !other.isClosed) other.close('superseded');
    }
  }

  // --- 조회 ---

  /** 열려 있는 세션 모두. */
  sessions(): Session[] {
    return [...this.byId.values()];
  }

  /** 이 사용자의 지금 샌드박스(준비된 세션 가운데 가장 늦게 만든 것). */
  sessionForUser(userId: string): Session | undefined {
    const subject = deriveSubject(this.subjectKey, this.options.hostId, userId);
    return this.sessions().filter((s) => s.subject === subject && s.isReady).sort((a, b) => b.createdAt - a.createdAt)[0];
  }

  private pingAll() {
    for (const ws of this.wss.clients) {
      if (this.alive.get(ws) === false) { ws.terminate(); continue; }
      this.alive.set(ws, false);
      ws.ping();
    }
  }

  /** 모든 세션과 연결을 끝낸다. */
  close() {
    this.closed = true;
    for (const timer of this.timers) clearInterval(timer);
    for (const session of this.sessions()) session.close('server_shutdown');
    for (const ws of this.wss.clients) ws.terminate();
    this.wss.close();
  }
}

function originOf(value: string): string {
  const url = new URL(value);
  if (url.pathname !== '/' || url.search || url.hash || url.username || url.password) throw new RangeError('a sandbox origin has no path or credentials: ' + value);
  return url.origin;
}

export function createHost(options: HostOptions): SandboxHost {
  return new SandboxHost(options);
}
