import assert from 'node:assert/strict';
import { generateKeyPairSync, verify } from 'node:crypto';
import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { after, before, test } from 'node:test';
import { WebSocket } from 'ws';
import { AuthorizeError, SandboxError, createHost, type SandboxHost, type Session } from '../src/index.ts';

const origin = 'https://sandbox.example.com';
const secret = (label: string) => label.repeat(40).slice(0, 40);
const { privateKey: edPrivate, publicKey: edPublic } = generateKeyPairSync('ed25519');

let server: Server;
let host: SandboxHost;
let url: string;
const opened: Session[] = [];

function options(extra: Partial<Parameters<typeof createHost>[0]> = {}) {
  return {
    hostId: 'example-host', sandboxOrigins: [origin], subjectSecret: secret('s'), diskKeySecret: secret('d'),
    signing: { kid: 'k1', privateKey: edPrivate }, proxyAudience: 'sandbox.example.com', log: () => {}, ...extra,
  };
}

before(async () => {
  server = createServer();
  host = createHost(options({ proxyGrantTtlSeconds: 120 }));
  host.attach(server, { path: '/ws' });
  host.on('session', (session) => opened.push(session));
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  url = 'ws://127.0.0.1:' + (server.address() as AddressInfo).port + '/ws';
});
after(() => { host.close(); server.close(); });

// 페이지 역할을 하는 시험용 클라이언트.
class FakePage {
  ws: WebSocket;
  messages: any[] = [];
  private waiters: ((m: any) => boolean)[] = [];
  constructor(headers: Record<string, string> = { origin }) {
    this.ws = new WebSocket(url, { headers });
    this.ws.on('message', (data) => {
      const message = JSON.parse(String(data));
      this.messages.push(message);
      this.waiters = this.waiters.filter((waiter) => !waiter(message));
    });
  }
  open() { return new Promise<this>((resolve, reject) => { this.ws.once('open', () => resolve(this)); this.ws.once('error', reject); this.ws.once('unexpected-response', (_, res) => reject(new Error('HTTP ' + res.statusCode))); }); }
  send(message: object) { this.ws.send(JSON.stringify(message)); }
  next(type?: string): Promise<any> {
    const seen = this.messages.findIndex((m) => !type || m.t === type);
    if (seen >= 0) return Promise.resolve(this.messages.splice(seen, 1)[0]);
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error('no ' + (type ?? 'message') + ' in time')), 3000);
      this.waiters.push((m) => {
        if (type && m.t !== type) return false;
        clearTimeout(timer);
        this.messages.splice(this.messages.indexOf(m), 1);
        resolve(m);
        return true;
      });
    });
  }
  closed() { return new Promise<number>((resolve) => this.ws.once('close', (code) => resolve(code))); }
  close() { this.ws.close(); }
}

async function launch(userId = 'user-1', displayName = 'Ada Example') {
  const redirect = origin + '/';
  const target = new URL(host.authorize({ user: { id: userId, displayName }, state: 'S'.repeat(24), redirect }));
  const code = new URLSearchParams(target.hash.slice(1)).get('code')!;
  const page = await new FakePage().open();
  page.send({ t: 'hello', protocolVersion: 1, code, capabilities: ['exec', 'files', 'browser', 'control'] });
  const welcome = await page.next('welcome');
  const session = opened.at(-1)!;
  return { page, welcome, session, code };
}

test('authorize builds the way back to the page and refuses anything else', () => {
  const state = 'abcdefghijklmnopqrst';
  const back = new URL(host.authorize({ user: { id: 'u', displayName: 'U' }, state, redirect: origin + '/' }));
  assert.equal(back.origin + back.pathname, origin + '/');
  const fragment = new URLSearchParams(back.hash.slice(1));
  assert.equal(fragment.get('host'), 'example-host');
  assert.equal(fragment.get('state'), state);
  assert.match(fragment.get('code')!, /^[A-Za-z0-9_-]{32}$/);
  assert.ok(host.authorize({ user: { id: 'u', displayName: 'U' }, state, redirect: origin + '/ko' }).startsWith(origin + '/ko#host='));
  for (const redirect of ['https://evil.example/', origin + '.evil.example/', 'http://sandbox.example.com/', origin + '/admin', origin + '/?x=1', origin + '/#x', 'javascript:alert(1)', '', null, undefined]) {
    assert.throws(() => host.authorize({ user: { id: 'u', displayName: 'U' }, state, redirect }), (e: unknown) => e instanceof AuthorizeError && e.reason === 'invalid_redirect', String(redirect));
  }
  for (const bad of ['', 'short', 'has space has space has space', null, undefined, 'x'.repeat(129)]) {
    assert.throws(() => host.authorize({ user: { id: 'u', displayName: 'U' }, state: bad as string, redirect: origin + '/' }), (e: unknown) => e instanceof AuthorizeError && e.reason === 'invalid_state', String(bad));
  }
});

test('hello with a fresh code opens a session; the subject and disk key carry nothing about the user', async () => {
  const { page, welcome, session } = await launch('ada@example.com', 'Ada Example');
  assert.equal(welcome.protocolVersion, 1);
  assert.equal(welcome.displayName, 'Ada Example');
  assert.equal(welcome.subject, session.subject);
  assert.match(welcome.subject, /^[A-Za-z0-9_-]{43}$/);
  assert.match(welcome.diskKey, /^[A-Za-z0-9_-]{43}$/);
  assert.equal(Buffer.from(welcome.diskKey, 'base64url').length, 32);
  for (const field of Object.values(welcome)) assert.ok(!JSON.stringify(field).includes('ada@example.com'), 'the user id leaked');
  assert.ok(!JSON.stringify(welcome).includes('ada'), 'a part of the user id leaked');
  // 같은 사용자는 늘 같은 subject와 디스크 열쇠, 다른 사용자는 다른 값을 받는다.
  const again = await launch('ada@example.com', 'Ada');
  assert.equal(again.welcome.subject, welcome.subject);
  assert.equal(again.welcome.diskKey, welcome.diskKey);
  const other = await launch('grace@example.com', 'Grace');
  assert.notEqual(other.welcome.subject, welcome.subject);
  assert.notEqual(other.welcome.diskKey, welcome.diskKey);
  for (const p of [page, again.page, other.page]) p.close();
});

test('the proxy grant is a signed JWT with the claims the proxy checks', async () => {
  const { page, welcome, session } = await launch('jwt-user');
  const [header, payload, signature] = welcome.proxyGrant.split('.');
  const head = JSON.parse(Buffer.from(header, 'base64url').toString());
  const claims = JSON.parse(Buffer.from(payload, 'base64url').toString());
  assert.deepEqual(head, { alg: 'EdDSA', kid: 'k1', typ: 'JWT' });
  assert.ok(verify(null, Buffer.from(header + '.' + payload), edPublic, Buffer.from(signature, 'base64url')), 'the signature does not verify');
  assert.equal(claims.iss, 'example-host');
  assert.equal(claims.aud, 'sandbox.example.com');
  assert.equal(claims.sub, session.subject);
  assert.ok(claims.sid.length >= 16 && claims.jti.length >= 8);
  assert.equal(claims.exp - claims.iat, 120);
  assert.ok(Math.abs(claims.iat - Date.now() / 1000) < 5);
  assert.ok(!JSON.stringify(claims).includes('jwt-user'));
  // sid는 같은 사용자의 세션마다 같아서 한 프록시 세션을 어느 세션의 grant로도 연장할 수 있다. jti는 매번 다르다.
  page.send({ t: 'proxyGrantRequest' });
  const next = await page.next('proxyGrant');
  const nextClaims = JSON.parse(Buffer.from(next.proxyGrant.split('.')[1], 'base64url').toString());
  assert.equal(nextClaims.sid, claims.sid);
  assert.notEqual(nextClaims.jti, claims.jti);
  page.close();
});

test('P-256 signing keys produce ES256 tokens in the raw R||S form', async () => {
  const { privateKey, publicKey } = generateKeyPairSync('ec', { namedCurve: 'prime256v1' });
  const es = createHost(options({ signing: { kid: 'ec-1', privateKey: privateKey.export({ type: 'pkcs8', format: 'pem' }) as string } }));
  const s = createServer();
  es.attach(s, { path: '/ws' });
  await new Promise<void>((resolve) => s.listen(0, '127.0.0.1', resolve));
  const code = new URLSearchParams(new URL(es.authorize({ user: { id: 'u', displayName: 'U' }, state: 'x'.repeat(20), redirect: origin + '/' })).hash.slice(1)).get('code')!;
  const ws = new WebSocket('ws://127.0.0.1:' + (s.address() as AddressInfo).port + '/ws', { headers: { origin } });
  const welcome: any = await new Promise((resolve) => { ws.on('open', () => ws.send(JSON.stringify({ t: 'hello', protocolVersion: 1, code, capabilities: [] }))); ws.on('message', (d) => resolve(JSON.parse(String(d)))); });
  const [header, payload, signature] = welcome.proxyGrant.split('.');
  assert.equal(JSON.parse(Buffer.from(header, 'base64url').toString()).alg, 'ES256');
  assert.ok(verify('sha256', Buffer.from(header + '.' + payload), { key: publicKey, dsaEncoding: 'ieee-p1363' }, Buffer.from(signature, 'base64url')));
  assert.equal(Buffer.from(signature, 'base64url').length, 64);
  ws.close(); es.close(); s.close();
});

test('unsupported signing keys are refused when the host is created', () => {
  const rsa = generateKeyPairSync('rsa', { modulusLength: 2048 }).privateKey;
  assert.throws(() => createHost(options({ signing: { kid: 'rsa', privateKey: rsa } })), /Ed25519 or P-256/);
  assert.throws(() => createHost(options({ subjectSecret: 'short' })), /32 bytes/);
});

test('a code works once, and an expired code never works', async () => {
  const { code, page } = await launch('once');
  const second = await new FakePage().open();
  second.send({ t: 'hello', protocolVersion: 1, code, capabilities: [] });
  assert.deepEqual(await second.next('reject'), { t: 'reject', reason: 'invalid_code' });
  assert.equal(await second.closed(), 1000);
  page.close();

  const quick = createHost(options({ codeTtlSeconds: 0.05 }));
  const s = createServer();
  quick.attach(s, { path: '/ws' });
  await new Promise<void>((resolve) => s.listen(0, '127.0.0.1', resolve));
  const old = new URLSearchParams(new URL(quick.authorize({ user: { id: 'u', displayName: 'U' }, state: 'x'.repeat(20), redirect: origin + '/' })).hash.slice(1)).get('code')!;
  await new Promise((resolve) => setTimeout(resolve, 120));
  const ws = new WebSocket('ws://127.0.0.1:' + (s.address() as AddressInfo).port + '/ws', { headers: { origin } });
  const answer: any = await new Promise((resolve) => { ws.on('open', () => ws.send(JSON.stringify({ t: 'hello', protocolVersion: 1, code: old, capabilities: [] }))); ws.on('message', (d) => resolve(JSON.parse(String(d)))); });
  assert.equal(answer.reason, 'invalid_code');
  ws.close(); quick.close(); s.close();
});

test('unknown codes, wrong versions and bad first messages are refused', async () => {
  const wrongCode = await new FakePage().open();
  wrongCode.send({ t: 'hello', protocolVersion: 1, code: 'a-code-nobody-issued', capabilities: [] });
  assert.equal((await wrongCode.next('reject')).reason, 'invalid_code');
  const wrongVersion = await new FakePage().open();
  wrongVersion.send({ t: 'hello', protocolVersion: 2, code: 'x', capabilities: [] });
  assert.equal((await wrongVersion.next('reject')).reason, 'unsupported_version');
  const notHello = await new FakePage().open();
  notHello.send({ t: 'ready' });
  assert.equal(await notHello.closed(), 1002);
  const garbage = await new FakePage().open();
  garbage.ws.send('{not json');
  assert.equal(await garbage.closed(), 1002);
});

test('only the configured sandbox origin may open the WebSocket', async () => {
  for (const headers of [{ origin: 'https://evil.example' }, {} as Record<string, string>, { origin: 'http://sandbox.example.com' }]) {
    await assert.rejects(new FakePage(headers).open(), /HTTP 403/, JSON.stringify(headers));
  }
});

test('resume hands out a new token each time and each token works once', async () => {
  const { page, welcome, session } = await launch('resume-user');
  const first = welcome.resumeToken;
  page.ws.terminate();
  await new Promise<void>((resolve) => session.once('disconnected', () => resolve()));
  const second = await new FakePage().open();
  second.send({ t: 'resume', protocolVersion: 1, resumeToken: first });
  const resumed = await second.next('resumed');
  assert.notEqual(resumed.resumeToken, first);
  assert.equal(session.connected, true);
  second.ws.terminate();
  await new Promise<void>((resolve) => session.once('disconnected', () => resolve()));
  // 이미 쓴 토큰은 다시 쓸 수 없다.
  const replay = await new FakePage().open();
  replay.send({ t: 'resume', protocolVersion: 1, resumeToken: first });
  assert.equal((await replay.next('reject')).reason, 'invalid_resume');
  // 가장 새 토큰은 쓸 수 있다.
  const third = await new FakePage().open();
  third.send({ t: 'resume', protocolVersion: 1, resumeToken: resumed.resumeToken });
  assert.ok((await third.next('resumed')).resumeToken);
  const unknown = await new FakePage().open();
  unknown.send({ t: 'resume', protocolVersion: 1, resumeToken: 'x'.repeat(24) });
  assert.equal((await unknown.next('reject')).reason, 'invalid_resume');
  third.close();
});

test('a session that is not resumed in time ends, and then its token is useless', async () => {
  const fast = createHost(options({ resumeGraceSeconds: 0.15 }));
  const s = createServer();
  fast.attach(s, { path: '/ws' });
  await new Promise<void>((resolve) => s.listen(0, '127.0.0.1', resolve));
  const address = 'ws://127.0.0.1:' + (s.address() as AddressInfo).port + '/ws';
  const code = new URLSearchParams(new URL(fast.authorize({ user: { id: 'u', displayName: 'U' }, state: 'x'.repeat(20), redirect: origin + '/' })).hash.slice(1)).get('code')!;
  const ws = new WebSocket(address, { headers: { origin } });
  const welcome: any = await new Promise((resolve) => { ws.on('open', () => ws.send(JSON.stringify({ t: 'hello', protocolVersion: 1, code, capabilities: [] }))); ws.on('message', (d) => resolve(JSON.parse(String(d)))); });
  const [session] = fast.sessions();
  const ended = new Promise<any>((resolve) => session.once('closed', resolve));
  ws.terminate();
  assert.equal((await ended).reason, 'connection_lost');
  const late = new WebSocket(address, { headers: { origin } });
  const answer: any = await new Promise((resolve) => { late.on('open', () => late.send(JSON.stringify({ t: 'resume', protocolVersion: 1, resumeToken: welcome.resumeToken }))); late.on('message', (d) => resolve(JSON.parse(String(d)))); });
  assert.equal(answer.reason, 'invalid_resume');
  late.close(); fast.close(); s.close();
});

test('requests carry ids, progress and results, and end with the page\'s answer', async () => {
  const { page, session } = await launch('request-user');
  await assert.rejects(session.exec({ shell: 'true' }), (e: unknown) => e instanceof SandboxError && e.code === 'not_ready');
  page.send({ t: 'ready' });
  await session.whenReady();
  const seen: string[] = [];
  const run = session.exec({ shell: 'echo hi' }, { onStdout: (chunk) => seen.push(chunk.toString()) });
  const request = await page.next('request');
  assert.equal(request.op, 'exec.start');
  assert.deepEqual(request.args, { shell: 'echo hi' });
  page.send({ t: 'progress', id: request.id, name: 'started', data: { pid: 4 } });
  page.send({ t: 'progress', id: request.id, name: 'stdout', data: { data: Buffer.from('hi\n').toString('base64') } });
  page.send({ t: 'result', id: request.id, ok: true, result: { pid: 4, exitCode: 0, signal: null, timedOut: false, truncated: false, killed: false, durationMs: 3, stdoutBytes: 3, stderrBytes: 0 } });
  const out = await run;
  assert.equal(out.exitCode, 0);
  assert.equal(out.stdout.toString(), 'hi\n');
  assert.deepEqual(seen, ['hi\n']);

  const failing = session.files.stat('/nope');
  const stat = await page.next('request');
  page.send({ t: 'result', id: stat.id, ok: false, error: { code: 'not_found', message: 'stat /nope: no such file' } });
  await assert.rejects(failing, (e: unknown) => e instanceof SandboxError && e.code === 'not_found' && /no such file/.test(e.message));
  // 모르는 id의 결과와 같은 id의 두 번째 결과는 버린다.
  page.send({ t: 'result', id: 999, ok: true, result: {} });
  page.send({ t: 'result', id: stat.id, ok: true, result: {} });
  page.close();
});

test('files.write splits bodies larger than one request and reads join data chunks', async () => {
  const { page, session } = await launch('files-user');
  page.send({ t: 'ready' });
  await session.whenReady();
  const body = Buffer.alloc(4 * 1024 * 1024 + 10, 7);
  const write = session.files.write('/home/agent/big.bin', body, { mode: 0o600, parents: true });
  const bodies: { disposition: unknown; length: number }[] = [];
  for (let i = 0; i < 2; i++) {
    const request = await page.next('request');
    assert.equal(request.op, 'files.write');
    bodies.push({ disposition: request.args.disposition, length: Buffer.from(request.input, 'base64').length });
    page.send({ t: 'result', id: request.id, ok: true, result: { bytes: bodies[i].length, size: 0 } });
  }
  await write;
  assert.deepEqual(bodies, [{ disposition: undefined, length: 4 * 1024 * 1024 }, { disposition: 'append', length: 10 }]);

  const read = session.files.read('/home/agent/big.bin');
  const request = await page.next('request');
  for (const part of ['ab', 'cd']) page.send({ t: 'progress', id: request.id, name: 'data', data: { data: Buffer.from(part).toString('base64') } });
  page.send({ t: 'result', id: request.id, ok: true, result: { size: 4, bytes: 4, eof: true } });
  assert.equal((await read).data.toString(), 'abcd');
  await assert.rejects(session.request('files.write', {}, { input: Buffer.alloc(4 * 1024 * 1024 + 1) }), (e: unknown) => e instanceof SandboxError && e.code === 'too_large');
  page.close();
});

test('cancel, timeout and a lost connection end requests with the matching code', async () => {
  const { page, session } = await launch('cancel-user');
  page.send({ t: 'ready' });
  await session.whenReady();
  const controller = new AbortController();
  const aborted = session.request('browser.screenshot', {}, { signal: controller.signal });
  const first = await page.next('request');
  controller.abort();
  assert.deepEqual(await page.next('cancel'), { t: 'cancel', id: first.id });
  page.send({ t: 'result', id: first.id, ok: false, error: { code: 'cancelled', message: 'cancelled' } });
  await assert.rejects(aborted, (e: unknown) => e instanceof SandboxError && e.code === 'cancelled');

  const slow = session.request('browser.read', {}, { waitSeconds: 0.1 });
  const second = await page.next('request');
  await assert.rejects(slow, (e: unknown) => e instanceof SandboxError && e.code === 'timeout');
  assert.deepEqual(await page.next('cancel'), { t: 'cancel', id: second.id });

  const lost = session.request('browser.read');
  await page.next('request');
  page.ws.terminate();
  await assert.rejects(lost, (e: unknown) => e instanceof SandboxError && e.code === 'connection_lost');
  await assert.rejects(session.request('browser.read'), (e: unknown) => e instanceof SandboxError && e.code === 'connection_lost');
});

test('control and visibility reports reach the host and wake waiters', async () => {
  const { page, session } = await launch('control-user');
  page.send({ t: 'ready' });
  await session.whenReady();
  assert.equal(session.control, 'agent');
  const changes: string[] = [];
  session.on('control', (c) => changes.push(c));
  const before = session.controlSince;
  await new Promise((resolve) => setTimeout(resolve, 5));
  page.send({ t: 'state', control: 'user', visibility: 'visible' });
  await new Promise((resolve) => session.once('control', resolve));
  assert.equal(session.control, 'user');
  assert.ok(session.controlSince > before);
  const waiting = session.waitForAgentControl({ timeoutSeconds: 5 });
  page.send({ t: 'state', control: 'user', visibility: 'frozen' });
  await new Promise((resolve) => session.once('state', resolve));
  assert.equal(session.visibility, 'frozen');
  assert.equal(session.control, 'user');
  page.send({ t: 'state', control: 'agent', visibility: 'visible' });
  await waiting;
  assert.deepEqual(changes, ['user', 'agent']);
  await session.waitForAgentControl();
  page.send({ t: 'state', control: 'user', visibility: 'visible' });
  await new Promise((resolve) => session.once('control', resolve));
  await assert.rejects(session.waitForAgentControl({ timeoutSeconds: 0.05 }), (e: unknown) => e instanceof SandboxError && e.code === 'timeout');
  page.close();
});

test('grant requests are answered unless the host stopped extending', async () => {
  const { page, session } = await launch('grant-user');
  page.send({ t: 'proxyGrantRequest' });
  assert.ok((await page.next('proxyGrant')).proxyGrant);
  session.proxyGrants = false;
  await new Promise((resolve) => setTimeout(resolve, 1100));
  page.send({ t: 'proxyGrantRequest' });
  page.send({ t: 'state', control: 'agent', visibility: 'visible' });
  await new Promise((resolve) => session.once('state', resolve));
  assert.equal(page.messages.filter((m) => m.t === 'proxyGrant').length, 0);
  page.close();
});

test('a newer ready session of the same user ends the older one', async () => {
  const first = await launch('same-user');
  first.page.send({ t: 'ready' });
  await first.session.whenReady();
  const other = await launch('other-user');
  other.page.send({ t: 'ready' });
  await other.session.whenReady();
  assert.equal(first.session.isClosed, false, 'a different user must not end it');
  const second = await launch('same-user');
  const ended = first.page.next('closed');
  second.page.send({ t: 'ready' });
  await second.session.whenReady();
  assert.deepEqual(await ended, { t: 'closed', reason: 'superseded' });
  assert.equal(first.session.isClosed, true);
  assert.equal(second.session.isClosed, false);
  assert.equal(host.sessionForUser('same-user'), second.session);
  for (const p of [first.page, second.page, other.page]) p.close();
});

test('closing from either side ends the session for both', async () => {
  const a = await launch('close-a');
  const b = await launch('close-b');
  a.page.send({ t: 'ready' });
  await a.session.whenReady();
  const pending = a.session.request('session.status');
  await a.page.next('request');
  const ended = new Promise<any>((resolve) => a.session.once('closed', resolve));
  a.page.send({ t: 'closed', reason: 'page_closed' });
  assert.deepEqual(await ended, { reason: 'page_closed', by: 'page' });
  await assert.rejects(pending, (e: unknown) => e instanceof SandboxError && e.code === 'session_closed');
  const token = b.welcome.resumeToken;
  b.session.close('time_limit');
  assert.deepEqual(await b.page.next('closed'), { t: 'closed', reason: 'time_limit' });
  const late = await new FakePage().open();
  late.send({ t: 'resume', protocolVersion: 1, resumeToken: token });
  assert.equal((await late.next('reject')).reason, 'invalid_resume');
});
