import assert from 'node:assert/strict';
import { test } from 'node:test';
import { proxySessionOf } from '../guest-dns.ts';
import { DEV_DISK_KEY, authorizeTarget, devContext, hasConsent, parseLaunchHash, parsePublicHost, saveConsent, saveState, takeState } from '../src/host/launch.ts';
import { ExchangeError, ProxyLease, exchange, type Fetch } from '../src/host/proxy.ts';

test('launch fragments: dev, start, return and invalid', () => {
  assert.deepEqual(parseLaunchHash(''), { kind: 'dev' });
  assert.deepEqual(parseLaunchHash('#'), { kind: 'dev' });
  assert.deepEqual(parseLaunchHash('#other=1'), { kind: 'dev' });
  assert.deepEqual(parseLaunchHash('#host=example-host'), { kind: 'start', hostId: 'example-host' });
  const state = 'S'.repeat(43);
  assert.deepEqual(parseLaunchHash('#host=example-host&code=abcdefgh12345678&state=' + state), { kind: 'return', hostId: 'example-host', code: 'abcdefgh12345678', state });
  for (const bad of ['#host=', '#host=UPPER', '#host=-x', '#host=a b', '#host=x&code=abcdefgh12345678', '#host=x&state=' + state, '#host=x&code=short&state=' + state, '#host=x&code=abcdefgh12345678&state=short', '#host=x&code=<script>alert(1)</script>&state=' + state]) {
    assert.deepEqual(parseLaunchHash(bad), { kind: 'invalid' }, bad);
  }
});

function memory() {
  const data = new Map<string, string>();
  return { getItem: (k: string) => data.get(k) ?? null, setItem: (k: string, v: string) => void data.set(k, v), removeItem: (k: string) => void data.delete(k), data };
}

test('a confirmed host request is remembered per host, and a broken record counts as not confirmed', () => {
  const store = memory();
  assert.equal(hasConsent(store, 'host-a'), false);
  saveConsent(store, 'host-a');
  saveConsent(store, 'host-a');
  assert.equal(hasConsent(store, 'host-a'), true);
  assert.equal(hasConsent(store, 'host-b'), false, 'other host');
  saveConsent(store, 'host-b');
  assert.deepEqual(JSON.parse(store.getItem('sandboxer.launch.confirmed')!), ['host-a', 'host-b'], 'each host once');
  for (const raw of ['{not json', '"host-a"', '{"host-a":true}', '[1,null]']) {
    const broken = memory();
    broken.setItem('sandboxer.launch.confirmed', raw);
    assert.equal(hasConsent(broken, 'host-a'), false, raw);
    saveConsent(broken, 'host-a');
    assert.equal(hasConsent(broken, 'host-a'), true, 'saving over a broken record works: ' + raw);
  }
});

test('a saved state is used once, only for the same host, and only while fresh', () => {
  const state = 'S'.repeat(43);
  const store = memory();
  saveState(store, 'host-a', state, 1000);
  assert.equal(takeState(store, 'host-a', state, 2000), true);
  assert.equal(takeState(store, 'host-a', state, 2000), false, 'second use');
  saveState(store, 'host-a', state, 1000);
  assert.equal(takeState(store, 'host-b', state, 2000), false, 'other host');
  assert.equal(store.data.size, 0, 'a failed attempt still removes the state');
  saveState(store, 'host-a', state, 1000);
  assert.equal(takeState(store, 'host-a', 'T'.repeat(43), 2000), false, 'other state');
  saveState(store, 'host-a', state, 1000);
  assert.equal(takeState(store, 'host-a', state, 1000 + 11 * 60 * 1000), false, 'too old');
  assert.equal(takeState(memory(), 'host-a', state), false, 'nothing saved');
  const broken = memory();
  broken.setItem('sandboxer.launch', '{not json');
  assert.equal(takeState(broken, 'host-a', state), false);
});

test('the authorize address carries the state and the page to return to', () => {
  const url = new URL(authorizeTarget('https://host.example/sandbox/authorize?x=1', 'abc', { origin: 'https://sandbox.example.com', korean: false }));
  assert.equal(url.origin + url.pathname, 'https://host.example/sandbox/authorize');
  assert.equal(url.searchParams.get('x'), '1');
  assert.equal(url.searchParams.get('state'), 'abc');
  assert.equal(url.searchParams.get('redirect'), 'https://sandbox.example.com/');
  assert.equal(new URL(authorizeTarget('https://host.example/a', 's', { origin: 'https://sandbox.example.com', korean: true })).searchParams.get('redirect'), 'https://sandbox.example.com/ko/');
});

test('host public information is checked before it is used', () => {
  const good = { id: 'example-host', name: 'Example Host', authorizeUrl: 'https://host.example/authorize', websocketUrl: 'wss://host.example/ws', proxySessions: true };
  assert.deepEqual(parsePublicHost(good, 'example-host'), good);
  assert.equal(parsePublicHost({ ...good, id: 'other' }, 'example-host'), undefined);
  assert.equal(parsePublicHost({ ...good, name: '' }, 'example-host'), undefined);
  assert.equal(parsePublicHost({ ...good, authorizeUrl: 'javascript:alert(1)' }, 'example-host'), undefined);
  assert.equal(parsePublicHost({ ...good, websocketUrl: 'https://host.example/ws' }, 'example-host'), undefined);
  assert.equal(parsePublicHost({ ...good, proxySessions: 'yes' }, 'example-host'), undefined);
  assert.equal(parsePublicHost(null, 'example-host'), undefined);
});

test('development mode has the dev values and a disk key of 32 bytes', () => {
  const context = devContext();
  assert.equal(context.mode, 'dev');
  assert.equal(context.hostId, 'dev');
  assert.equal(context.subject, 'dev');
  assert.equal(Buffer.from(DEV_DISK_KEY, 'base64url').length, 32);
});

test('the development override sets only the fields that pass the protocol rules', () => {
  const key = Buffer.alloc(32, 7).toString('base64url');
  const warned: string[] = [];
  const warn = console.warn;
  console.warn = (...args: unknown[]) => { warned.push(args.join(' ')); };
  try {
    assert.deepEqual(devContext(null), devContext());
    const given = devContext(JSON.stringify({ hostId: 'other-host', subject: 'alice', diskKey: key, settings: { keepLogins: true, syncIntervalSeconds: 3 } }));
    assert.deepEqual({ ...given }, { mode: 'dev', hostId: 'other-host', subject: 'alice', hostName: '', displayName: 'alice', diskKey: key, settings: { keepLogins: true, syncIntervalSeconds: 3 } });
    assert.equal(devContext(JSON.stringify({ displayName: 'Alice Kim' })).displayName, 'Alice Kim');
    // 암호화를 끄는 값은 개발 모드의 덮어쓰기에서만 만들 수 있다.
    assert.equal(devContext(JSON.stringify({ diskKey: null })).diskKey, null);
    assert.equal(warned.length, 0);

    // 맞지 않는 칸은 개발 기본값으로 두고, 맞는 칸은 그대로 쓴다.
    const partly = devContext(JSON.stringify({ subject: 'has space', hostId: 'UPPER', displayName: '', diskKey: 'short', settings: { diskSizeMiB: 5 }, extra: 1 }));
    assert.deepEqual({ ...partly }, { ...devContext() });
    assert.match(warned.join('\n'), /invalid fields that were ignored \["hostId","subject","displayName","diskKey","settings"\]/);
    assert.deepEqual({ ...devContext(JSON.stringify({ subject: 'bob', diskKey: 5 })) }, { ...devContext(JSON.stringify({ subject: 'bob' })) });
    for (const bad of ['{not json', '[]', 'null', '7', '"text"']) assert.deepEqual({ ...devContext(bad) }, { ...devContext() }, bad);
  } finally {
    console.warn = warn;
  }
});

test('proxy session ids come only from the Wisp address', () => {
  const id = 'A'.repeat(22);
  assert.equal(proxySessionOf('wss://sandbox.example.com/wisp/' + id + '/'), id);
  assert.equal(proxySessionOf(['ws://127.0.0.1:1/wisp/' + id]), id);
  assert.equal(proxySessionOf('/wisp/' + id + '/', 'https://sandbox.example.com'), id);
  for (const bad of ['/wisp/', 'wss://x/wisp/short/', 'wss://x/other/' + id + '/', 'wss://x/wisp/' + id + '/more', undefined, 5, []]) assert.equal(proxySessionOf(bad), undefined, String(bad));
});

const reply = (status: number, body: unknown): Fetch => async () => ({ ok: status >= 200 && status < 300, status, json: async () => body });

test('exchanging a grant returns the proxy session, and refusals carry the short code', async () => {
  const seen: { body: string }[] = [];
  const fetcher: Fetch = async (_url, init) => { seen.push(init); return { ok: true, status: 201, json: async () => ({ session: 'sid', expiresIn: 300 }) }; };
  assert.deepEqual(await exchange('a.b.c', undefined, fetcher), { session: 'sid', expiresIn: 300 });
  await exchange('a.b.c', 'sid', fetcher);
  assert.deepEqual(seen.map((s) => JSON.parse(s.body)), [{ token: 'a.b.c' }, { token: 'a.b.c', session: 'sid' }]);
  await assert.rejects(exchange('x', undefined, reply(401, { error: 'expired' })), (e: unknown) => e instanceof ExchangeError && e.status === 401 && e.code === 'expired');
  await assert.rejects(exchange('x', undefined, reply(200, { nope: 1 })), (e: unknown) => e instanceof ExchangeError && e.code === 'bad_response');
});

test('a lease asks for a new grant at half time and extends the same session', async () => {
  const asked: number[] = [];
  const extended: (number | undefined)[] = [];
  const bodies: string[] = [];
  const fetcher: Fetch = async (_url, init) => { bodies.push(init.body); return { ok: true, status: 200, json: async () => ({ session: 'sid', expiresIn: 0.4 }) }; };
  const lease = new ProxyLease('sid', 0.4, { requestGrant: () => asked.push(Date.now()), extended: (n) => extended.push(n), log: () => {} }, fetcher);
  await new Promise((resolve) => setTimeout(resolve, 1300));
  assert.equal(asked.length, 1, 'one request until the host answers');
  await lease.grant('g.r.t');
  assert.deepEqual(bodies.map((b) => JSON.parse(b)), [{ token: 'g.r.t', session: 'sid' }]);
  assert.deepEqual(extended, [0.4]);
  lease.stop();
  await lease.grant('late.grant.x');
  assert.equal(bodies.length, 1);
});

test('a lease keeps trying after a refusal and asks again after a reconnect', async () => {
  const asked: number[] = [];
  const extended: (number | undefined)[] = [];
  const lease = new ProxyLease('sid', 0.2, { requestGrant: () => asked.push(1), extended: (n) => extended.push(n), log: () => {} }, reply(401, { error: 'expired' }));
  await new Promise((resolve) => setTimeout(resolve, 1200));
  assert.equal(asked.length, 1);
  lease.reconnected();
  assert.equal(asked.length, 2);
  await lease.grant('g.r.t');
  assert.deepEqual(extended, [undefined]);
  lease.stop();
});
