import { expect, test } from '@playwright/test';
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import { request as httpRequest } from 'node:http';
import { request as httpsRequest } from 'node:https';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { connect } from 'node:tls';
import type { Development } from '../../../examples/minimal-host/src/dev.ts';
import { hostPort, openBrowser, openSandbox, signIn, startEnvironment, waitReady, type Browser } from './session.ts';
import { PEBBLE_CONTAINER, PEBBLE_HOST, docker, dockerAvailable, startPebble, trustFlags, type Pebble } from './tls.ts';

// `--tls=acme`: 서버가 Pebble(Let's Encrypt의 시험용 ACME 서버)에서 인증서를 실제로 받고, 그 인증서로 https·wss가 서고, 게스트가 부팅한다.
// 시험 전용 우회 둘: (1) 도메인을 127.0.0.1에 묶는 --host-resolver-rules, (2) Pebble 루트·중간 인증서의 공개키 지문을 --ignore-certificate-errors-spki-list로 넘겨
// Chromium이 이번 실행의 Pebble 사슬을 받게 한다(운영 브라우저에는 쓰지 않는 플래그다). 서버 쪽은 우회가 없다: 확인(HTTP-01·TLS-ALPN-01)은 Pebble이 호스트 포트로 실제 접속해 한다.
//
// 포트(시험 번호, 오프셋 전): Pebble 디렉터리 18120·관리 18121, 서버 https 18122(Pebble의 TLS-ALPN-01 확인 포트), http 18123(HTTP-01 확인 포트),
// 서버 관리 콘솔 18124, 최소 호스트 18125.
const ports = { directory: hostPort(18120), management: hostPort(18121), https: hostPort(18122), http: hostPort(18123) };
const publicUrl = `https://${PEBBLE_HOST}:${ports.https}`;
const outputRoot = process.env.TEST_OUTPUT_DIR || tmpdir();

test.describe.configure({ mode: 'serial' });

let pebble: Pebble;
let dev: Development;
let browser: Browser;
let hasDocker = false;

test.beforeAll(async () => {
  hasDocker = await dockerAvailable();
  if (!hasDocker) return;
  pebble = await startPebble({ directory: ports.directory, management: ports.management, http: ports.http, tls: ports.https });
  dev = await startEnvironment('tls-acme', {
    portBase: 18123, mode: 'serve', publicUrl,
    listenArgs: ['--https-listen', `0.0.0.0:${ports.https}`, '--http-listen', `0.0.0.0:${ports.http}`],
    serverArgs: ['--tls=acme', `--acme-directory=${pebble.directoryUrl}`, `--acme-ca-file=${pebble.caFile}`, `--acme-email=ops@${PEBBLE_HOST}`],
  });
  browser = await openBrowser({}, [], [`--host-resolver-rules=MAP ${PEBBLE_HOST} 127.0.0.1`, ...trustFlags([pebble.root, pebble.intermediate])]);
});
test.afterAll(async () => {
  await browser?.close();
  await dev?.stop();
  if (pebble) {
    await mkdir(join(outputRoot, 'logs'), { recursive: true });
    await writeFile(join(outputRoot, 'logs', 'tls-acme-pebble.log'), await pebble.logs());
    await pebble.stop();
  }
});
test.beforeEach(() => { test.skip(!hasDocker, 'Docker is not available, so Pebble cannot run'); });

const serverLog = async () => (await readFile(dev.logFile, 'utf8')).split('\n');

// 서버가 Pebble에서 받은 인증서를 Node가 Pebble 루트로 검증한다: 이름·발급자·HTTP/2·허용 이름 밖 거절.
test('the server obtained a certificate from the CA, Node verifies it against the CA root, and names outside the allow-list are refused', async () => {
  await expect.poll(async () => (await serverLog()).find((line) => line.includes('serving a certificate') && line.includes(`name=${PEBBLE_HOST}`)), { timeout: 60_000 }).toBeTruthy();
  const line = (await serverLog()).find((entry) => entry.includes('serving a certificate'))!;
  expect(line).toContain('issuer="Pebble Intermediate CA');

  const peer = await new Promise<{ authorized: boolean; alpn: string | false; names: string; issuer: string; error?: string }>((resolve, reject) => {
    const socket = connect({ host: '127.0.0.1', port: ports.https, servername: PEBBLE_HOST, ca: pebble.root, ALPNProtocols: ['h2', 'http/1.1'] }, () => {
      const cert = socket.getPeerCertificate();
      resolve({ authorized: socket.authorized, alpn: socket.alpnProtocol ?? false, names: String(cert.subjectaltname), issuer: String(cert.issuer.CN), error: socket.authorizationError as unknown as string | undefined });
      socket.end();
    });
    socket.on('error', reject);
  });
  expect(peer.authorized, `verification against the CA root: ${peer.error}`).toBe(true);
  expect(peer.names).toBe(`DNS:${PEBBLE_HOST}`);
  expect(peer.issuer).toContain('Pebble Intermediate CA');
  expect(peer.alpn, 'HTTP/2 is negotiated').toBe('h2');

  // 허용 이름이 아닌 SNI는 인증서를 주문하기 전에 거절한다.
  const refused = await new Promise<string>((resolve) => {
    const socket = connect({ host: '127.0.0.1', port: ports.https, servername: 'other.test', rejectUnauthorized: false }, () => { resolve('connected'); socket.end(); });
    socket.on('error', (error) => resolve(error.message));
  });
  expect(refused).not.toBe('connected');
  expect((await pebble.logs()).includes('other.test'), 'the CA never saw an order for a name outside the allow-list').toBe(false);
});

// 인증서 확인은 실제로 일어났다: Pebble은 확인을 건너뛰는 설정(PEBBLE_VA_ALWAYS_VALID) 없이 떠 있고, 로그에 확인 시작과 발급이 남는다.
test('the CA validated the name for real (no always-valid shortcut)', async () => {
  const env = await docker(['inspect', '-f', '{{json .Config.Env}}', PEBBLE_CONTAINER]);
  expect(env).not.toContain('ALWAYS_VALID');
  const log = await pebble.logs();
  expect(log).toMatch(/Starting \d+ validations/);
  expect(log).toMatch(/Issued certificate serial/);
});

test('plain HTTP on the redirect port answers /healthz and sends everything else to https; HTTPS carries HSTS and ignores a forged client address', async () => {
  const get = (scheme: 'http' | 'https', port: number, path: string, headers: Record<string, string>) => new Promise<{ status: number; headers: Record<string, string | string[] | undefined> }>((resolve, reject) => {
    const makeRequest = scheme === 'http' ? httpRequest : httpsRequest;
    const req = makeRequest({ host: '127.0.0.1', port, path, headers, ...(scheme === 'https' ? { ca: pebble.root, servername: PEBBLE_HOST } : {}) }, (res) => {
      res.resume();
      res.on('end', () => resolve({ status: res.statusCode ?? 0, headers: res.headers }));
    });
    req.on('error', reject);
    req.end();
  });

  const health = await get('http', ports.http, '/healthz', {});
  expect(health.status).toBe(200);
  const moved = await get('http', ports.http, '/some/page?x=1', { Host: `${PEBBLE_HOST}:${ports.https}` });
  expect(moved.status).toBe(308);
  expect(moved.headers.location).toBe(`${publicUrl}/some/page?x=1`);
  const otherHost = await get('http', ports.http, '/some/page', { Host: 'evil.example' });
  expect(otherHost.status).toBe(308);
  expect(String(otherHost.headers.location), 'the redirect never echoes a Host the server does not own').toBe(`${publicUrl}/some/page`);

  const secure = await get('https', ports.https, '/forged-address-probe', { Host: `${PEBBLE_HOST}:${ports.https}`, 'X-Forwarded-For': '6.6.6.6', 'X-Forwarded-Proto': 'https', Forwarded: 'for=6.6.6.6' });
  expect(String(secure.headers['strict-transport-security'])).toMatch(/max-age=\d+/);
  const logged = (await serverLog()).filter((entry) => entry.includes('path=/forged-address-probe'));
  expect(logged, 'the probe is in the access log').toHaveLength(1);
  expect(logged[0]).toContain('ip=127.0.0.1');
  expect(logged[0], 'a forged client address is not believed on a direct TLS listener').not.toContain('6.6.6.6');
  expect(logged[0]).not.toContain('proxy=');
});

test('a browser opens the host, the sandbox page loads over https, Wisp connects over wss, the guest boots and the host console runs a command', async () => {
  const hostPage = await browser.open();
  await signIn(hostPage, dev.host.url, 'alice');
  const sandbox = await openSandbox(hostPage);
  const wisp: string[] = [];
  sandbox.on('console', (m) => { if (m.text().includes('[net]')) wisp.push(m.text()); });
  await waitReady(sandbox);

  expect(new URL(sandbox.url()).origin).toBe(publicUrl);
  expect(await sandbox.evaluate(() => ({ secure: isSecureContext, isolated: crossOriginIsolated, protocol: (performance.getEntriesByType('navigation')[0] as PerformanceNavigationTiming).nextHopProtocol })))
    .toEqual({ secure: true, isolated: true, protocol: 'h2' });
  await expect.poll(() => wisp.some((line) => line.includes('wisp connected') && line.includes(`wss://${PEBBLE_HOST}:${ports.https}/wisp/`)), { timeout: 30_000, message: wisp.join('\n') }).toBe(true);

  const session = dev.host.host.sessionForUser('user:alice')!;
  expect((await session.exec({ shell: 'echo booted-over-acme-tls' })).stdout.toString()).toBe('booted-over-acme-tls\n');

  const opened = (await serverLog()).filter((line) => line.includes('proxy session opened'));
  expect(opened).toHaveLength(1);
  expect(opened.join('\n'), 'the session id never appears in the server log').not.toMatch(/[A-Za-z0-9_-]{22,}/);
  expect(browser.problems, browser.problems.join('\n')).toEqual([]);
});
