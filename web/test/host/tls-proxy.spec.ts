import { expect, test } from '@playwright/test';
import { mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { request as httpsRequest } from 'node:https';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import type { Development } from '../../../examples/minimal-host/src/dev.ts';
import { hostPort, imageDir, openBrowser, openSandbox, signIn, startEnvironment, waitReady, type Browser } from './session.ts';
import { containerLogs, docker, dockerAvailable, trustFlags } from './tls.ts';

// `--tls=proxy`: 저장소의 deploy/compose.yaml 그대로(서버 컨테이너 + 앞단 Caddy)를 띄워, Caddy 뒤에서 같은 호스트 흐름이 되는지 본다.
// 서버는 compose가 정한 Caddy 주소(--trusted-proxies)에서 온 요청의 접속 주소만 믿는다. 시험이 보는 것:
//  - 서버 접근 기록의 ip가 프록시 주소가 아니라 Caddy가 본 클라이언트 주소이고(proxy에 프록시 주소가 따로 남는다), 위조한 X-Forwarded-For·Forwarded가 무시된다.
//  - 믿지 않는 곳(관리 콘솔 게시 포트)에서 위조한 X-Forwarded-For·X-Forwarded-Proto가 감사 기록의 IP·쿠키 Secure에 끼지 않는다.
//  - Caddy를 거친 wss로 게스트가 부팅하고, Caddy 기록에는 세션 id가 남지 않는다.
// 시험 전용 우회: 도메인을 127.0.0.1에 묶는 --host-resolver-rules, Caddy 내부 CA의 공개키 지문을 --ignore-certificate-errors-spki-list로 넘김(운영 브라우저에는 쓰지 않는다).
//
// 포트(시험 번호, 오프셋 전): Caddy http 18126·https 18127, 서버 관리 콘솔(게시 포트) 18128, 최소 호스트 18129.
const ports = { http: hostPort(18126), https: hostPort(18127), admin: hostPort(18128) };
const DOMAIN = 'sandbox.localhost';
const publicUrl = `https://${DOMAIN}:${ports.https}`;
const PROJECT = 'sbx-tls-proxy';
const SERVER = `${PROJECT}-sandboxer-1`;
const CADDY = `${PROJECT}-caddy-1`;
const PROXY_IP = '172.29.84.2'; // compose.yaml가 Caddy에 고정한 주소(SANDBOXER_PROXY_IP의 기본값)
const repository = resolve(dirname(fileURLToPath(import.meta.url)), '../../..');
const outputRoot = process.env.TEST_OUTPUT_DIR || tmpdir();

test.describe.configure({ mode: 'serial' });

let hasDocker = false;
let dev: Development;
let browser: Browser;
let caddyRoot = '';
let composeFiles: string[] = [];
// 이 시험이 만드는 임시 파일(compose 덮어쓰기, 컨테이너에서 꺼낸 파일)은 모두 여기에 둬 끝에 지운다. 설정 코드와 시험용 CA가 임시 폴더에 남지 않게 한다.
let scratch = '';
const composeEnv = {
  SANDBOXER_DOMAIN: DOMAIN, SANDBOXER_PUBLIC_URL: publicUrl, SANDBOXER_HTTP_PORT: String(ports.http),
  SANDBOXER_HTTPS_PORT: String(ports.https), SANDBOXER_ADMIN_PORT: String(ports.admin),
};
const compose = (...args: string[]) => docker(['compose', '-p', PROJECT, ...composeFiles, ...args], { env: composeEnv, cwd: join(repository, 'deploy') });

let copies = 0;
async function copyOut(container: string, path: string): Promise<string> {
  const target = join(scratch, `copy-${copies++}`);
  await docker(['cp', `${container}:${path}`, target]);
  return readFile(target, 'utf8');
}

test.beforeAll(async () => {
  hasDocker = await dockerAvailable();
  if (!hasDocker) return;
  // 게스트 이미지는 읽기 전용으로 붙인다(서버 컨테이너의 기본 이미지 폴더는 /data/image).
  scratch = await mkdtemp(join(tmpdir(), 'sbx-tls-'));
  const override = join(scratch, 'override.yaml');
  await writeFile(override, `services:\n  sandboxer:\n    volumes:\n      - ${imageDir}:/data/image:ro\n`);
  composeFiles = ['-f', join(repository, 'deploy', 'compose.yaml'), '-f', override];
  await compose('down', '-v');
  await compose('up', '-d', '--build');

  // Caddy가 .localhost 사이트용 내부 CA를 만든 뒤 그 루트·중간 인증서를 꺼낸다.
  let intermediate = '';
  for (const deadline = Date.now() + 60_000; ; await new Promise((r) => setTimeout(r, 500))) {
    try {
      caddyRoot = await copyOut(CADDY, '/data/caddy/pki/authorities/local/root.crt');
      intermediate = await copyOut(CADDY, '/data/caddy/pki/authorities/local/intermediate.crt');
      break;
    } catch (error) {
      if (Date.now() > deadline) throw new Error(`Caddy did not create its internal CA: ${error}\n${await containerLogs(CADDY)}`);
    }
  }

  dev = await startEnvironment('tls-proxy', {
    portBase: 18127, mode: 'serve', publicUrl,
    attach: { adminUrl: `http://127.0.0.1:${ports.admin}`, setupCode: () => copyOut(SERVER, '/data/setup-code') },
  });
  browser = await openBrowser({}, [], [`--host-resolver-rules=MAP ${DOMAIN} 127.0.0.1`, ...trustFlags([caddyRoot, intermediate])]);
});
test.afterAll(async () => {
  await browser?.close();
  await dev?.stop();
  if (hasDocker) {
    await mkdir(join(outputRoot, 'logs'), { recursive: true });
    await writeFile(join(outputRoot, 'logs', 'tls-proxy-server.log'), await containerLogs(SERVER));
    await writeFile(join(outputRoot, 'logs', 'tls-proxy-caddy.log'), await containerLogs(CADDY));
    await compose('down', '-v');
  }
  if (scratch) await rm(scratch, { recursive: true, force: true });
});
test.beforeEach(() => { test.skip(!hasDocker, 'Docker is not available, so Caddy cannot run'); });

type Reply = { status: number; headers: Record<string, string | string[] | undefined> };
// Caddy의 게시 포트로 https 요청을 보낸다(Host는 공개 주소 그대로).
const viaCaddy = (path: string, headers: Record<string, string> = {}) => new Promise<Reply>((resolveReply, reject) => {
  const req = httpsRequest({ host: '127.0.0.1', port: ports.https, path, servername: DOMAIN, ca: caddyRoot, headers: { Host: `${DOMAIN}:${ports.https}`, ...headers } }, (res) => {
    res.resume();
    res.on('end', () => resolveReply({ status: res.statusCode ?? 0, headers: res.headers }));
  });
  req.on('error', reject);
  req.end();
});

type CaddyEntry = { request: { remote_ip: string; uri: string; host: string } };
const caddyEntries = async (): Promise<CaddyEntry[]> => (await containerLogs(CADDY)).split('\n')
  .filter((line) => line.startsWith('{') && line.includes('"handled request"')).map((line) => JSON.parse(line) as CaddyEntry);
const serverLines = async (needle: string) => (await containerLogs(SERVER)).split('\n').filter((line) => line.includes(needle));

test('the server logs the client address Caddy saw, shows the proxy separately, and ignores forged X-Forwarded-For and Forwarded', async () => {
  const reply = await viaCaddy('/forged-address-probe', { 'X-Forwarded-For': '6.6.6.6, 7.7.7.7', 'X-Forwarded-Proto': 'http', Forwarded: 'for=6.6.6.6;proto=http' });
  expect(reply.status, 'the request reached the server through Caddy').toBeLessThan(500);

  const seen = (await caddyEntries()).filter((entry) => entry.request.uri === '/forged-address-probe');
  expect(seen, 'Caddy handled the probe once').toHaveLength(1);
  const client = seen[0].request.remote_ip;
  expect(client, 'the client address as Caddy saw it is not the proxy itself').not.toBe(PROXY_IP);

  const logged = await serverLines('path=/forged-address-probe');
  expect(logged, 'the probe is in the server access log once').toHaveLength(1);
  expect(logged[0]).toContain(` ip=${client} `);
  expect(logged[0], 'the trusted proxy address is shown separately').toContain(`proxy=${PROXY_IP}`);
  expect(logged[0]).not.toContain('6.6.6.6');
  expect(logged[0]).not.toContain('7.7.7.7');
  expect(String(reply.headers['strict-transport-security']), 'the https public URL gets HSTS behind the proxy').toMatch(/max-age=\d+/);
});

test('an untrusted peer cannot forge the client address or claim https on the admin console', async () => {
  const base = `http://127.0.0.1:${ports.admin}/admin/api/v1`;
  const forged = { 'Content-Type': 'application/json', Origin: `http://127.0.0.1:${ports.admin}`, 'X-Forwarded-For': '6.6.6.6', 'X-Forwarded-Proto': 'https', Forwarded: 'for=6.6.6.6;proto=https' };
  const attempt = await fetch(`${base}/login`, { method: 'POST', headers: forged, body: JSON.stringify({ name: 'forger', password: 'wrong' }) });
  expect(attempt.status).toBe(401);
  const login = await fetch(`${base}/login`, { method: 'POST', headers: forged, body: JSON.stringify({ name: dev.adminName, password: dev.adminPassword }) });
  expect(login.status).toBe(200);
  const cookies = login.headers.getSetCookie();
  expect(cookies.length).toBeGreaterThan(0);
  expect(cookies.every((cookie) => !/;\s*Secure/i.test(cookie)), `an untrusted peer's X-Forwarded-Proto does not make the cookie Secure: ${cookies.join(' | ')}`).toBe(true);

  const session = { cookie: cookies.map((cookie) => cookie.split(';')[0]).join('; ') };
  const audit = await (await fetch(`${base}/audit?limit=50`, { headers: { Cookie: session.cookie } })).json() as { entries: { action: string; target: string; ip: string }[] };
  // 이 서버에서 실패한 로그인은 위 시도 하나뿐이다(없는 이름은 감사 기록의 대상이 "(unknown)"으로 남는다).
  const failures = audit.entries.filter((entry) => entry.action === 'session.login_failed');
  expect(failures, JSON.stringify(audit.entries.map((entry) => [entry.action, entry.target, entry.ip]))).toHaveLength(1);
  const failed = failures[0];
  expect(failed.ip).not.toBe('6.6.6.6');
  expect(failed.ip, 'the audit IP is the real peer, inside the compose network').toMatch(/^172\.29\.84\.\d+$/);
  expect(failed.ip, 'the untrusted peer is not the trusted proxy').not.toBe(PROXY_IP);
});

test('a browser opens the host through Caddy, Wisp connects over wss, the guest boots, and Caddy never logs the session id', async () => {
  const hostPage = await browser.open();
  await signIn(hostPage, dev.host.url, 'alice');
  const sandbox = await openSandbox(hostPage);
  const wisp: string[] = [];
  sandbox.on('console', (m) => { if (m.text().includes('[net]')) wisp.push(m.text()); });
  await waitReady(sandbox);

  expect(new URL(sandbox.url()).origin).toBe(publicUrl);
  expect(await sandbox.evaluate(() => ({ secure: isSecureContext, isolated: crossOriginIsolated }))).toEqual({ secure: true, isolated: true });
  await expect.poll(() => wisp.some((line) => line.includes('wisp connected') && line.includes(`wss://${DOMAIN}:${ports.https}/wisp/`)), { timeout: 30_000, message: wisp.join('\n') }).toBe(true);

  const session = dev.host.host.sessionForUser('user:alice')!;
  expect((await session.exec({ shell: 'echo booted-behind-caddy' })).stdout.toString()).toBe('booted-behind-caddy\n');

  // 서버는 믿는 프록시가 https라고 알린 것을 받아들였다(경고가 없다). 접근 기록의 ip는 모두 Caddy가 본 클라이언트 주소다.
  const serverLog = await containerLogs(SERVER);
  expect(serverLog).not.toContain('was not marked https');
  expect(serverLog).not.toContain('not a trusted proxy');
  const clients = new Set((await caddyEntries()).map((entry) => entry.request.remote_ip));
  const requests = serverLog.split('\n').filter((line) => line.includes(' request ') && line.includes('proxy='));
  expect(requests.length).toBeGreaterThan(5);
  for (const line of requests) {
    const ip = /\bip=(\S+)/.exec(line)?.[1] ?? '';
    expect(clients.has(ip), `server ip ${ip} is a client address Caddy saw (${[...clients].join(', ')}): ${line}`).toBe(true);
    expect(line).toContain(`proxy=${PROXY_IP}`);
  }
  expect(serverLog.split('\n').filter((line) => /[A-Za-z0-9_-]{22,}/.test(line.replace(/started|version=\S+/g, '')) && line.includes('wisp')), 'the session id never appears in the server log').toEqual([]);

  // Caddy는 응답이 끝나야 요청을 기록한다. WebSocket은 연결이 닫혀야 끝나므로 샌드박스 창을 닫은 뒤 Wisp 줄이 나오길 기다린다.
  await sandbox.close();
  await expect.poll(async () => (await containerLogs(CADDY)).includes('/wisp/'), { timeout: 30_000, message: 'Caddy logged the closed Wisp connection' }).toBe(true);
  const caddyLog = await containerLogs(CADDY);
  expect(caddyLog, 'Caddy logged the Wisp path with the session id masked').toContain('/wisp/[session]');
  expect(caddyLog, 'no Wisp session id in the Caddy log').not.toMatch(/\/wisp\/[A-Za-z0-9_-]{20,}/);
  expect(browser.problems, browser.problems.join('\n')).toEqual([]);
});
