// 최소 호스트: 가짜 로그인(이용자 이름만)과 가운데 큰 [샌드박스 시작]만 있는 이용자 화면, 에이전트 요청(명령·파일·브라우저)을 손으로 보내는 개발자 도구(`/developer`)가 있는 예제 서버.
//
// ## 목적
//   - 참고 SDK(`@sandboxer/sdk`)로 호스트가 해야 할 일을 보여 준다: 로그인 왕복에 답하고, 붙은 세션으로 에이전트 동작을 보낸다.
//   - 실제 호스트는 자기 로그인과 이용자 저장소를 쓴다. 여기서는 이름만 넣으면 로그인된다.
//
// ## 불변식
//   - 로그인 쿠키는 HttpOnly·SameSite=Lax다. 로그인 왕복의 첫 요청은 샌드박스 페이지에서 오는 최상위 이동(GET)이라 Lax로 충분하다.
//   - 상태를 바꾸는 요청(POST)은 Origin이 이 서버의 출처와 같을 때만 받는다.
//   - 이용자 id는 로그인 이름에서 만들고, 화면에 보일 이름과 같다. 샌드박스 쪽에는 SDK가 도출한 불투명한 subject만 간다.
//   - 에이전트 동작은 로그인한 이용자의 샌드박스에만 닿는다(`sessionForUser`).
import { createServer, type IncomingMessage, type ServerResponse } from 'node:http';
import { randomBytes } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import { stripTypeScriptTypes } from 'node:module';
import type { AddressInfo } from 'node:net';
import { fileURLToPath } from 'node:url';
import { AuthorizeError, SandboxError, createHost, type HostOptions, type SandboxHost, type Session } from '@sandboxer/sdk';

export type MinimalHostOptions = {
  // 0이면 비어 있는 포트를 쓴다.
  port?: number;
  listen?: string;
  hostId?: string;
  hostName?: string;
  // 샌드박스 서버의 출처(예: https://sandbox.example.com). 로그인 왕복의 돌아갈 곳과 WebSocket Origin을 이 값으로 거른다.
  sandboxUrl: string;
  signing: HostOptions['signing'];
  // 비우면 시작할 때마다 새로 만든다. 실제 호스트는 오래 두고 쓸 비밀값을 넣는다(디스크 열쇠가 여기서 나온다).
  subjectSecret?: string;
  diskKeySecret?: string;
  sdk?: Partial<Pick<HostOptions, 'codeTtlSeconds' | 'proxyGrantTtlSeconds' | 'resumeGraceSeconds' | 'pingIntervalSeconds' | 'proxyAudience' | 'settings'>>;
  log?: HostOptions['log'];
};

export type RunningHost = {
  url: string;
  host: SandboxHost;
  hostId: string;
  close(): Promise<void>;
};

type User = { id: string; displayName: string };

const COOKIE = 'minimal_host_session';
const MAX_SESSIONS = 1000;
const USERNAME = /^[A-Za-z0-9][A-Za-z0-9 ._-]{0,39}$/;
const root = fileURLToPath(new URL('../web/', import.meta.url));

const CSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'";

export async function startMinimalHost(options: MinimalHostOptions): Promise<RunningHost> {
  const hostId = options.hostId ?? 'example-host';
  const hostName = options.hostName ?? 'Example Host';
  const sandboxOrigin = new URL(options.sandboxUrl).origin;
  const sessions = new Map<string, User>();

  const host = createHost({
    hostId,
    sandboxOrigins: [sandboxOrigin],
    subjectSecret: options.subjectSecret ?? randomBytes(32).toString('base64url'),
    diskKeySecret: options.diskKeySecret ?? randomBytes(32).toString('base64url'),
    signing: options.signing,
    log: options.log,
    ...options.sdk,
  });

  let origin = '';
  const allowedOrigins = new Set<string>();
  const server = createServer((req, res) => {
    handle(req, res).catch((error) => {
      console.error('request failed', req.method, req.url?.split('?')[0], error);
      if (!res.headersSent) send(res, 500, { error: { code: 'internal', message: 'Something went wrong.' } });
      else res.destroy();
    });
  });
  host.attach(server, { path: '/sandbox/ws' });

  function send(res: ServerResponse, status: number, body: unknown, headers: Record<string, string> = {}) {
    res.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8', 'Cache-Control': 'no-store', 'Content-Security-Policy': CSP, ...headers });
    res.end(JSON.stringify(body));
  }

  function userOf(req: IncomingMessage): User | undefined {
    const cookie = /(?:^|;\s*)minimal_host_session=([A-Za-z0-9_-]{20,64})/.exec(req.headers.cookie ?? '');
    return cookie ? sessions.get(cookie[1]) : undefined;
  }

  async function readJson(req: IncomingMessage): Promise<Record<string, unknown> | undefined> {
    if (!/^application\/json\b/.test(req.headers['content-type'] ?? '')) return undefined;
    const chunks: Buffer[] = [];
    let size = 0;
    for await (const chunk of req) {
      size += (chunk as Buffer).length;
      if (size > 64 * 1024) return undefined;
      chunks.push(chunk as Buffer);
    }
    try {
      const value = JSON.parse(Buffer.concat(chunks).toString('utf8'));
      return typeof value === 'object' && value !== null && !Array.isArray(value) ? value : undefined;
    } catch {
      return undefined;
    }
  }

  const asset = async (name: string, type: string, transform?: (text: string) => string) => {
    const text = await readFile(root + name, 'utf8');
    return { type, body: transform ? transform(text) : text };
  };

  async function handle(req: IncomingMessage, res: ServerResponse) {
    const url = new URL(req.url ?? '/', origin);
    const path = url.pathname;
    const method = req.method ?? 'GET';

    if (method === 'GET' && (path === '/' || path === '/index.html')) return page(res, await asset('index.html', 'text/html; charset=utf-8'));
    // 개발자 도구: 에이전트 요청을 손으로 보내 보는 시험 화면. 이용자 화면에서는 이어 두지 않는다.
    if (method === 'GET' && path === '/developer') return page(res, await asset('developer.html', 'text/html; charset=utf-8'));
    if (method === 'GET' && path === '/style.css') return page(res, await asset('style.css', 'text/css; charset=utf-8'));
    if (method === 'GET' && path === '/app.js') return page(res, await asset('app.ts', 'text/javascript; charset=utf-8', (text) => stripTypeScriptTypes(text)));

    if (method === 'GET' && path === '/sandbox/authorize') return authorize(req, res, url);
    if (path === '/api/config' && method === 'GET') return send(res, 200, { hostId, hostName, sandboxUrl: sandboxOrigin });

    // 상태를 바꾸는 요청은 같은 출처에서만 받는다.
    if (method === 'POST' && (!req.headers.origin || !allowedOrigins.has(req.headers.origin))) {
      return send(res, 403, { error: { code: 'forbidden', message: 'Invalid request origin.' } });
    }

    if (path === '/api/login' && method === 'POST') {
      const body = await readJson(req);
      const name = typeof body?.username === 'string' ? body.username.trim() : '';
      if (!USERNAME.test(name)) return send(res, 422, { error: { code: 'invalid_username', message: 'Username must be 1–40 characters (letters, digits, spaces, dots, hyphens, or underscores).' } });
      const token = randomBytes(24).toString('base64url');
      if (sessions.size >= MAX_SESSIONS) {
        const oldest = sessions.keys().next().value;
        if (oldest !== undefined) sessions.delete(oldest);
      }
      sessions.set(token, { id: 'user:' + name.toLowerCase(), displayName: name });
      return send(res, 200, { user: { name } }, { 'Set-Cookie': `${COOKIE}=${token}; HttpOnly; SameSite=Lax; Path=/` });
    }
    if (path === '/api/logout' && method === 'POST') {
      const cookie = /(?:^|;\s*)minimal_host_session=([A-Za-z0-9_-]+)/.exec(req.headers.cookie ?? '');
      if (cookie) {
        const current = sessions.get(cookie[1]);
        sessions.delete(cookie[1]);
        if (current) host.sessionForUser(current.id)?.close('signed_out');
      }
      return send(res, 200, { ok: true }, { 'Set-Cookie': `${COOKIE}=; HttpOnly; SameSite=Lax; Path=/; Max-Age=0` });
    }

    const user = userOf(req);
    if (path === '/api/me' && method === 'GET') return send(res, 200, { user: user ? { name: user.displayName } : null });
    if (!path.startsWith('/api/sandbox')) return send(res, 404, { error: { code: 'not_found', message: 'Not found.' } });
    if (!user) return send(res, 401, { error: { code: 'signed_out', message: 'Authentication required.' } });

    if (path === '/api/sandbox' && method === 'GET') {
      const session = host.sessionForUser(user.id);
      return send(res, 200, session ? { state: 'ready', control: session.control, visibility: session.visibility, connected: session.connected } : { state: 'none' });
    }
    const session = host.sessionForUser(user.id);
    if (!session) return send(res, 409, { error: { code: 'no_sandbox', message: 'No active sandbox session. Start the sandbox first.' } });
    await agent(req, res, url, session, method);
  }

  function page(res: ServerResponse, file: { type: string; body: string }) {
    res.writeHead(200, { 'Content-Type': file.type, 'Cache-Control': 'no-store', 'Content-Security-Policy': CSP, 'X-Content-Type-Options': 'nosniff' });
    res.end(file.body);
  }

  // 로그인 왕복의 두 번째 단계: 이용자를 알아보고 일회용 code를 실어 샌드박스 페이지로 돌려보낸다.
  function authorize(req: IncomingMessage, res: ServerResponse, url: URL) {
    const user = userOf(req);
    if (!user) {
      res.writeHead(302, { Location: '/?next=' + encodeURIComponent(url.pathname + url.search), 'Cache-Control': 'no-store' });
      res.end();
      return;
    }
    try {
      const location = host.authorize({ user, state: url.searchParams.get('state'), redirect: url.searchParams.get('redirect') });
      res.writeHead(302, { Location: location, 'Cache-Control': 'no-store', 'Referrer-Policy': 'no-referrer' });
      res.end();
    } catch (error) {
      if (!(error instanceof AuthorizeError)) throw error;
      send(res, 400, { error: { code: error.reason, message: 'Invalid sandbox launch link. Launch the sandbox again from this page.' } });
    }
  }

  // 에이전트 콘솔의 동작. 이용자가 샌드박스를 조작하는 동안은 페이지가 요청을 붙잡으므로 결과가 늦게 온다.
  async function agent(req: IncomingMessage, res: ServerResponse, url: URL, session: Session, method: string) {
    const wait = { waitSeconds: 120 };
    try {
      if (url.pathname === '/api/sandbox/exec' && method === 'POST') {
        const body = await readJson(req);
        if (typeof body?.command !== 'string' || body.command.length === 0 || body.command.length > 4000) return send(res, 422, { error: { code: 'bad_request', message: 'Command must be between 1 and 4000 characters.' } });
        const result = await session.exec({ shell: body.command, timeoutSeconds: 60 }, wait);
        return send(res, 200, { exitCode: result.exitCode, timedOut: result.timedOut, stdout: result.stdout.toString('utf8'), stderr: result.stderr.toString('utf8') });
      }
      if (url.pathname === '/api/sandbox/files' && method === 'GET') {
        const listing = await session.files.list(url.searchParams.get('path') || '/home/agent');
        return send(res, 200, listing);
      }
      if (url.pathname === '/api/sandbox/browser/navigate' && method === 'POST') {
        const body = await readJson(req);
        if (typeof body?.url !== 'string') return send(res, 422, { error: { code: 'bad_request', message: 'Enter a valid URL.' } });
        return send(res, 200, await session.browser.navigate(body.url, { timeoutSeconds: 30 }));
      }
      if (url.pathname === '/api/sandbox/browser/read' && method === 'POST') return send(res, 200, await session.browser.read());
      if (url.pathname === '/api/sandbox/browser/screenshot' && method === 'GET') {
        const shot = await session.browser.screenshot();
        res.writeHead(200, { 'Content-Type': 'image/png', 'Cache-Control': 'no-store', 'Content-Security-Policy': CSP });
        res.end(shot.data);
        return;
      }
      send(res, 404, { error: { code: 'not_found', message: 'Not found.' } });
    } catch (error) {
      if (!(error instanceof SandboxError)) throw error;
      const status = ['not_ready', 'session_closed', 'connection_lost'].includes(error.code) ? 409 : error.code === 'timeout' ? 504 : ['bad_request', 'invalid_path', 'not_found', 'exists', 'is_directory', 'not_directory', 'permission_denied'].includes(error.code) ? 422 : 502;
      send(res, status, { error: { code: error.code, message: error.message } });
    }
  }

  await new Promise<void>((resolve, reject) => {
    server.once('error', reject);
    server.listen(options.port ?? 0, options.listen ?? '127.0.0.1', resolve);
  });
  const address = server.address() as AddressInfo;
  origin = 'http://' + (address.address.includes(':') ? '[' + address.address + ']' : address.address) + ':' + address.port;
  allowedOrigins.add(origin);
  if (address.address === '127.0.0.1' || address.address === '::1') {
    allowedOrigins.add(`http://localhost:${address.port}`);
  }

  return {
    url: origin,
    host,
    hostId,
    close: async () => {
      host.close();
      server.closeAllConnections();
      await new Promise<void>((resolve) => server.close(() => resolve()));
    },
  };
}
