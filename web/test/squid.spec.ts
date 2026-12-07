import { expect } from '@playwright/test';
import { execFile, spawn, type ChildProcess } from 'node:child_process';
import { once } from 'node:events';
import { closeSync, openSync } from 'node:fs';
import { mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { connect } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { promisify } from 'node:util';
import { linkImageDir } from './admin/fixture';
import { inspectGuest, test, typeURL, clickGuest } from './session';

// 상위 프록시(Squid) 시험. Docker와 공개 인터넷이 필요하다.
//   SANDBOXER_SQUID_TEST=1 SANDBOXER_IMAGE_DIR=<이미지 폴더> SANDBOXER_ORIGIN=http://127.0.0.1:18113 \
//   npx playwright test --config web/test/playwright.config.ts squid.spec.ts
// 이 시험은 자기 서버를 SANDBOXER_ORIGIN 포트에 직접 띄운다(관리 콘솔은 SANDBOXER_ADMIN_PORT, 기본 18112).
test.skip(process.env.SANDBOXER_SQUID_TEST !== '1', 'set SANDBOXER_SQUID_TEST=1 (needs docker and internet access)');

const run = promisify(execFile);
const repository = fileURLToPath(new URL('../../', import.meta.url));
const sandboxPort = Number(new URL(process.env.SANDBOXER_ORIGIN || 'http://127.0.0.1:18113').port);
const adminPort = Number(process.env.SANDBOXER_ADMIN_PORT || 18112);
const adminOrigin = `http://127.0.0.1:${adminPort}`;
const defaultPort = 18111;
const authPort = 18114;
// 인증 정보는 다른 글과 겹치지 않을 만큼 독특하게 정한다. 게스트에서 이 문자열이 하나라도 나오면 시험이 실패한다.
const proxyUser = 'm6-proxy-user';
const proxyPassword = 'm6-S3cret-Passw0rd-xyzzy';
const proxyPasswordBase64 = Buffer.from(`${proxyUser}:${proxyPassword}`).toString('base64');

const authConfig = `http_port 3128
visible_hostname sandboxer-e2e
acl SSL_ports port 443
acl Safe_ports port 80
acl Safe_ports port 443
acl CONNECT method CONNECT
auth_param basic program /usr/lib/squid/basic_ncsa_auth /etc/squid/passwd
auth_param basic realm sandboxer-e2e
auth_param basic children 2
acl authenticated proxy_auth REQUIRED
http_access deny !Safe_ports
http_access deny CONNECT !SSL_ports
http_access allow authenticated
http_access deny all
cache deny all
access_log stdio:/var/log/squid/access.log squid
`;

async function docker(...args: string[]) {
  return (await run('docker', args)).stdout;
}

const containers = ['sbx-m6-e2e-squid-default', 'sbx-m6-e2e-squid-auth'];

async function startSquid(name: string, port: number, files: Record<string, string>) {
  await run('docker', ['rm', '-f', name]).catch(() => undefined);
  await docker('create', '--name', name, '-p', `127.0.0.1:${port}:3128`, 'ubuntu/squid');
  const dir = await mkdtemp(join(process.env.TEST_OUTPUT_DIR || tmpdir(), 'squid-files-'));
  try {
    for (const [target, body] of Object.entries(files)) {
      const local = join(dir, target.split('/').pop()!);
      await writeFile(local, body);
      await docker('cp', local, `${name}:${target}`);
    }
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
  await docker('start', name);
  const deadline = Date.now() + 40_000;
  for (;;) {
    // 포트가 열려도 Squid가 아직 안 떴을 수 있어(도커가 먼저 받는다) 실제 응답 한 바이트를 기다린다.
    const ok = await new Promise<boolean>((resolve) => {
      const socket = connect(port, '127.0.0.1');
      socket.setTimeout(2000);
      socket.once('connect', () => socket.write('GET / HTTP/1.0\r\n\r\n'));
      socket.once('data', () => { socket.destroy(); resolve(true); });
      socket.once('error', () => resolve(false));
      socket.once('timeout', () => { socket.destroy(); resolve(false); });
      socket.once('close', () => resolve(false));
    });
    if (ok) return;
    if (Date.now() > deadline) throw Error(`squid ${name} did not start:\n${await docker('logs', name)}`);
    await new Promise((resolve) => setTimeout(resolve, 400));
  }
}

const accessLog = (name: string) => docker('exec', name, 'cat', '/var/log/squid/access.log');

async function waitForLog(name: string, ...parts: string[]) {
  await expect
    .poll(async () => (await accessLog(name)).split('\n').some((line) => parts.every((p) => line.includes(p))), {
      message: `Squid ${name} log line with ${parts.join(' + ')}`,
      timeout: 20_000,
    })
    .toBe(true);
}

type Admin = { cookie: string; csrf: string };

async function adminApi(method: string, path: string, body?: unknown, auth?: Admin) {
  const headers: Record<string, string> = { 'Content-Type': 'application/json', Origin: adminOrigin };
  if (auth) {
    headers.Cookie = auth.cookie;
    headers['X-CSRF-Token'] = auth.csrf;
  }
  const res = await fetch(`${adminOrigin}/admin/api/v1${path}`, {
    method,
    headers,
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await res.text();
  if (!res.ok) throw Error(`${method} ${path}: ${res.status} ${text}`);
  return { res, json: text ? JSON.parse(text) : undefined };
}

let server: ChildProcess | undefined;
let work = '';
let serverLog = '';
let admin: Admin;

async function setUpstream(port: number, username: string, password: string | null) {
  const { json: current } = await adminApi('GET', '/network', undefined, admin);
  await adminApi(
    'PUT',
    '/network',
    {
      upstreamProxy: { url: `http://127.0.0.1:${port}`, username, password },
      deniedCidrs: current.deniedCidrs,
      allowedPorts: current.allowedPorts,
      maxConnectionsPerSession: current.maxConnectionsPerSession,
      maxNewConnectionsPerSecond: current.maxNewConnectionsPerSecond,
    },
    admin,
  );
}

test.beforeAll(async () => {
  const imageSource = process.env.SANDBOXER_IMAGE_DIR;
  if (!imageSource) throw Error('Set SANDBOXER_IMAGE_DIR to the built image directory');
  const root = process.env.TEST_OUTPUT_DIR || tmpdir();
  await mkdir(root, { recursive: true });
  work = await mkdtemp(join(root, 'squid-e2e-'));
  const hash = (await docker('run', '--rm', '--name', 'sbx-m6-e2e-openssl', '--entrypoint', 'openssl', 'ubuntu/squid', 'passwd', '-apr1', proxyPassword)).trim();
  await startSquid(containers[0], defaultPort, {});
  await startSquid(containers[1], authPort, { '/etc/squid/squid.conf': authConfig, '/etc/squid/passwd': `${proxyUser}:${hash}\n` });

  const binary = join(work, 'sandboxer');
  await run('go', ['build', '-o', binary, './cmd/sandboxer'], { cwd: repository });
  const imageDir = await linkImageDir(imageSource, join(work, 'image'));
  serverLog = join(work, 'server.log');
  const fd = openSync(serverLog, 'a');
  server = spawn(
    binary,
    ['dev', '--image-dir', imageDir, '--data-dir', join(work, 'data'), '--admin-listen', `127.0.0.1:${adminPort}`, '--listen', `127.0.0.1:${sandboxPort}`],
    { cwd: repository, stdio: ['ignore', fd, fd] },
  );
  closeSync(fd);
  const deadline = Date.now() + 30_000;
  for (;;) {
    try {
      if ((await fetch(`${adminOrigin}/admin/api/v1/setup-state`)).ok) break;
    } catch { /* 아직 뜨는 중이다. */ }
    if (Date.now() > deadline) throw Error('the server did not start:\n' + (await readFile(serverLog, 'utf8')));
    await new Promise((resolve) => setTimeout(resolve, 150));
  }
  const code = (await readFile(join(work, 'data', 'setup-code'), 'utf8')).trim();
  await adminApi('POST', '/setup', { code, name: 'owner', password: 'correct horse battery' });
  const login = await adminApi('POST', '/login', { name: 'owner', password: 'correct horse battery' });
  admin = { cookie: login.res.headers.getSetCookie().map((c) => c.split(';')[0]).join('; '), csrf: login.json.csrfToken };
  await setUpstream(defaultPort, '', null);
});

test.afterAll(async () => {
  if (server && server.exitCode === null) {
    server.kill('SIGTERM');
    await Promise.race([once(server, 'exit'), new Promise((resolve) => setTimeout(resolve, 8000))]);
    if (server.exitCode === null) server.kill('SIGKILL');
  }
  for (const name of containers) await run('docker', ['rm', '-f', name]).catch(() => undefined);
  if (work) {
    const log = await readFile(serverLog, 'utf8').catch(() => '');
    if (process.env.TEST_OUTPUT_DIR) await writeFile(join(process.env.TEST_OUTPUT_DIR, 'squid-e2e-server.log'), log);
    await rm(work, { recursive: true, force: true });
  }
});

test('guest Chromium and curl reach public sites through Squid, and the credentials never enter the guest', async ({ guestPage: page }) => {
  await expect(page.getByRole('status')).toHaveText('Ready', { timeout: 150_000 });
  const guest = await inspectGuest(page);
  try {
    const curl = (url: string) =>
      guest.exec('curl', ['-sS', '-m', '10', '-o', '/dev/null', '-w', '%{http_code}', url], undefined, 'browser', 20_000);

    const windowTitle = async () => {
      try {
        return (await guest.title()).trim();
      } catch {
        return ''; // 창이 아직 없거나 그려지는 중이다.
      }
    };
    const openInGuest = async (url: string) => {
      await expect.poll(windowTitle, { timeout: 60_000 }).not.toBe('');
      await page.waitForTimeout(2000);
      await clickGuest(page, 240, 62);
      await page.keyboard.press('Control+a');
      await typeURL(page, url);
    };

    // 1. 기본 설정 Squid: 이름 풀이는 Squid가 한다. 게스트의 이름은 SDK의 가상 주소다.
    const answer = await guest.exec('getent', ['ahostsv4', 'example.com']);
    for (const row of answer.trim().split('\n')) expect(row.split(/\s+/)[0]).toMatch(/^198\.(18|19)\./);
    expect(await curl('http://example.com/')).toBe('200');
    await waitForLog(containers[0], 'GET http://example.com/ ', 'TCP_MISS/200');
    expect(await curl('https://example.com/')).toBe('200');
    await waitForLog(containers[0], 'CONNECT example.com:443', 'TCP_TUNNEL/200');

    // 게스트 Chromium: 주소 표시줄에 직접 입력한다.
    await openInGuest('https://example.org');
    await expect.poll(windowTitle, { timeout: 60_000 }).toContain('Example Domain');
    await waitForLog(containers[0], 'CONNECT example.org:443', 'TCP_TUNNEL/200');

    // 2. Basic 인증 Squid로 바꾼다(재시작 없음).
    await setUpstream(authPort, proxyUser, proxyPassword);
    expect(await curl('http://example.com/?auth=1')).toBe('200');
    await waitForLog(containers[1], 'GET http://example.com/?', ` ${proxyUser} `, 'TCP_MISS/200');
    expect(await curl('https://example.net/')).toBe('200');
    await waitForLog(containers[1], 'CONNECT example.net:443', ` ${proxyUser} `, 'TCP_TUNNEL/200');
    await openInGuest('https://example.com');
    await expect.poll(windowTitle, { timeout: 60_000 }).toContain('Example Domain');
    await waitForLog(containers[1], 'CONNECT example.com:443', ` ${proxyUser} `);

    // 3. 인증 정보가 게스트 어디에도 없다. root 권한으로 모든 프로세스의 환경과 인자, 쓰기 가능한 곳의 파일을 훑는다.
    // 패턴은 표준 입력으로 넘겨 이 검사 프로세스의 인자에는 비밀이 없다.
    const patterns = `${proxyPassword}\n${proxyPasswordBase64}\n`;
    const script = [
      'cat > /tmp/.m6-patterns',
      "for p in /proc/[0-9]*; do tr '\\0' '\\n' < $p/environ 2>/dev/null; tr '\\0' '\\n' < $p/cmdline 2>/dev/null; done | grep -c -F -f /tmp/.m6-patterns || true",
      'echo ---files',
      'grep -rIl -F -f /tmp/.m6-patterns --exclude=.m6-patterns /etc /home /root /tmp /var /run /srv /opt /usr/local /mnt 2>/dev/null | head -20 || true',
      'rm -f /tmp/.m6-patterns',
    ].join('\n');
    const scan = async () => {
      const report = await guest.exec('sh', ['-c', script], patterns, 'root', 90_000);
      const [processHits, fileHits = ''] = report.split('---files');
      return { processHits: Number(processHits.trim()), fileHits: fileHits.trim() };
    };
    // 대조 실험: 비밀을 일부러 파일과 프로세스 인자에 두면 같은 검사가 잡아내야 한다(검사가 헛돌지 않음을 보인다).
    await guest.exec('sh', ['-c', 'cat > /tmp/m6-planted'], proxyPassword, 'root');
    await guest.exec('sh', ['-c', 'sh -c "sleep 40; true" "$0" >/dev/null 2>&1 & echo $! > /tmp/m6-planted.pid', proxyPassword], undefined, 'root');
    const control = await scan();
    expect(control.processHits).toBeGreaterThan(0);
    expect(control.fileHits).toContain('/tmp/m6-planted');
    await guest.exec('sh', ['-c', 'kill $(cat /tmp/m6-planted.pid) 2>/dev/null; rm -f /tmp/m6-planted /tmp/m6-planted.pid'], undefined, 'root');
    const clean = await scan();
    expect(clean.processHits).toBe(0);
    expect(clean.fileHits).toBe('');
    // 게스트는 상위 프록시의 존재를 모른다: 프록시 환경 변수와 Chromium 인자가 없다.
    // 찾을 패턴도 표준 입력으로 넘겨 검사 프로세스 자신이 걸리지 않게 한다.
    const traceScript = [
      'cat > /tmp/.m6-traces',
      "for p in /proc/[0-9]*; do tr '\\0' '\\n' < $p/environ 2>/dev/null; tr '\\0' ' ' < $p/cmdline 2>/dev/null; echo; done | grep -i -E -f /tmp/.m6-traces | head -5 || true",
      'rm -f /tmp/.m6-traces',
    ].join('\n');
    const proxyTraces = await guest.exec(
      'sh',
      ['-c', traceScript],
      '(^|[^a-z])(http|https|all|ftp)_proxy=\n--proxy-server\n--proxy-pac-url\n--proxy-auto-detect\n',
      'root',
      30_000,
    );
    expect(proxyTraces.trim()).toBe('');

    // 4. 비밀번호가 틀리면 연결이 닫히고 이유가 서버 로그에 남는다.
    await setUpstream(authPort, proxyUser, 'definitely-the-wrong-password');
    await expect(curl('https://example.org/')).rejects.toThrow();
    await waitForLog(containers[1], 'CONNECT example.org:443', 'TCP_DENIED/407');
    await expect
      .poll(async () => (await readFile(serverLog, 'utf8')).includes('credentials were rejected'), { timeout: 15_000 })
      .toBe(true);
    const logText = await readFile(serverLog, 'utf8');
    expect(logText).not.toContain(proxyPassword);
    expect(logText).not.toContain('definitely-the-wrong-password');
    expect(logText).not.toContain(proxyPasswordBase64);
  } finally {
    // 보고서에 붙일 증거: 실제로 Squid를 거친 요청 기록(시험이 끝나면 컨테이너와 함께 사라진다).
    for (const name of containers) console.log(`--- ${name} access.log\n${(await accessLog(name).catch(() => '')).trim()}`);
    await guest.close();
  }
});
