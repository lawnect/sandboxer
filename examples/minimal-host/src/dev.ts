// 한 줄로 개발 환경을 띄운다: 샌드박스 서버(`sandboxer dev` 또는 `serve`) + 관리 콘솔에 등록한 이 호스트 + 최소 호스트.
//
// ## 파이프라인
//   (페이지가 안 빌드돼 있으면 빌드) → 서버 바이너리 빌드 → 서버 시작 → 관리 콘솔 설정(첫 관리자) → 최소 호스트 시작
//   → 콘솔 API로 호스트 등록(주소 두 개와 공개키) → 주소 안내
//
// ## 불변식
//   - 포트는 `portBase`부터 차례로 쓴다: 샌드박스 페이지, 관리 콘솔, 호스트.
//   - 개발용 관리자 비밀번호와 서명 키는 임시 폴더에만 두고 끝나면 지운다. 서명 키는 이 프로세스의 메모리에만 있다.
//   - 모든 하위 프로세스는 `stop()`이나 종료 신호에 끝낸다.
import { spawn, execFile, type ChildProcess } from 'node:child_process';
import { generateKeyPairSync, randomBytes } from 'node:crypto';
import { once } from 'node:events';
import { existsSync } from 'node:fs';
import { mkdir, mkdtemp, readFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { promisify } from 'node:util';
import { startMinimalHost, type MinimalHostOptions, type RunningHost } from './server.ts';

const run = promisify(execFile);
const repository = resolve(fileURLToPath(new URL('../../..', import.meta.url)));

export type DevelopmentOptions = {
  // 이미지 폴더(`manifest.json`과 이미지 파일이 있는 곳).
  imageDir: string;
  // 'dev'는 `sandboxer dev`(프록시 세션 없음), 'serve'는 운영 서버(프록시 세션 필요).
  mode?: 'dev' | 'serve';
  portBase?: number;
  // 비우면 임시 폴더를 만들고 끝날 때 지운다.
  workDir?: string;
  // 서버 로그를 이 파일에 쓴다. 비우면 작업 폴더 안의 `sandboxer.log`.
  logFile?: string;
  // `serve`에서 이용자 브라우저가 보는 주소. 비우면 `http://127.0.0.1:<포트>`다. TLS 방식(acme·files)이나 앞단 프록시 뒤에서 시험할 때 https 주소를 준다.
  publicUrl?: string;
  // `serve`의 리스너 인자. 비우면 `--listen 127.0.0.1:<포트>`(앞단 프록시 방식)다. TLS 방식은 `--https-listen`·`--http-listen`을 여기에 준다.
  listenArgs?: string[];
  // `serve`에 더하는 인자(예: `--tls=acme`, `--trusted-proxies`).
  serverArgs?: string[];
  // 이미 떠 있는 서버(예: compose의 컨테이너)에 붙는다. 서버를 빌드하거나 띄우지 않고, 이 관리 콘솔에서 첫 관리자를 만들고 호스트를 등록한다.
  // 이때 publicUrl은 이용자 브라우저가 보는 서버 주소이고, 서버 로그는 호출한 쪽이 남긴다.
  attach?: { adminUrl: string; setupCode(): Promise<string> };
  hostId?: string;
  hostName?: string;
  host?: Pick<MinimalHostOptions, 'sdk' | 'subjectSecret' | 'diskKeySecret' | 'log'>;
  // 페이지가 이미 빌드돼 있어도 다시 빌드한다.
  rebuild?: boolean;
  say?: (line: string) => void;
};

export type Development = {
  sandboxUrl: string;
  adminUrl: string;
  adminName: string;
  adminPassword: string;
  host: RunningHost;
  workDir: string;
  logFile: string;
  stop(): Promise<void>;
};

const sleep = (ms: number) => new Promise((resolveSleep) => setTimeout(resolveSleep, ms));

export async function startDevelopment(options: DevelopmentOptions): Promise<Development> {
  const say = options.say ?? (() => {});
  const mode = options.mode ?? 'dev';
  const base = options.portBase ?? 18120;
  const sandboxUrl = options.publicUrl ?? `http://127.0.0.1:${base}`;
  const adminUrl = options.attach?.adminUrl ?? `http://127.0.0.1:${base + 1}`; // 띄우는 서버의 관리 콘솔은 늘 루프백의 평문이다
  const ownsWork = !options.workDir;
  const workDir = options.workDir ?? (await mkdtemp(join(tmpdir(), 'sandboxer-dev-')));
  await mkdir(workDir, { recursive: true });
  const logFile = options.logFile ?? join(workDir, 'sandboxer.log');
  const children: ChildProcess[] = [];
  let host: RunningHost | undefined;

  const stop = async () => {
    await host?.close().catch(() => {});
    for (const child of children) {
      if (child.exitCode === null && child.signalCode === null) {
        child.kill('SIGTERM');
        await Promise.race([once(child, 'exit'), sleep(8000)]);
        if (child.exitCode === null && child.signalCode === null) child.kill('SIGKILL');
      }
    }
    if (ownsWork) await rm(workDir, { recursive: true, force: true });
  };

  try {
    let exited = false;
    if (!options.attach) {
      if (options.rebuild || !existsSync(join(repository, 'web/dist/index.html'))) {
        say('Building the sandbox page (npm run build)');
        await run('npm', ['run', 'build'], { cwd: repository, maxBuffer: 16 << 20 });
      }
      say('Building the sandbox server (go build)');
      const binary = join(workDir, 'sandboxer');
      await run('go', ['build', '-o', binary, './cmd/sandboxer'], { cwd: repository });

      const dataDir = join(workDir, 'data');
      const common = ['--data-dir', dataDir, '--admin-listen', `127.0.0.1:${base + 1}`, '--image-dir', options.imageDir];
      const listen = options.listenArgs ?? ['--listen', `127.0.0.1:${base}`];
      const args = mode === 'serve' ? ['serve', ...common, ...listen, '--public-url', sandboxUrl, ...(options.serverArgs ?? [])] : ['dev', ...common, ...listen];
      const { closeSync, openSync } = await import('node:fs');
      // 서버 로그는 실행마다 새로 쓴다(시험이 이번 실행의 줄만 세게 한다).
      const out = openSync(logFile, 'w');
      let server: ChildProcess;
      try {
        server = spawn(binary, args, { cwd: repository, stdio: ['ignore', out, out] });
      } finally {
        closeSync(out);
      }
      children.push(server);
      server.on('exit', () => { exited = true; });
      say(`Starting the sandbox server (${mode}) on ${sandboxUrl}`);
    }
    for (const deadline = Date.now() + 30_000; ; await sleep(150)) {
      if (exited) throw new Error('The sandbox server stopped early. See ' + logFile);
      try { if ((await fetch(`${adminUrl}/admin/api/v1/setup-state`)).ok) break; } catch { /* 아직 뜨는 중이다. */ }
      if (Date.now() > deadline) throw new Error('The sandbox server did not start. See ' + logFile);
    }

    // 관리 콘솔: 첫 관리자를 만들고 로그인한다.
    const adminName = 'admin';
    const adminPassword = randomBytes(12).toString('base64url');
    const api = async (path: string, method: string, body: unknown, session?: { cookie: string; csrf: string }) => {
      const response = await fetch(`${adminUrl}/admin/api/v1${path}`, {
        method,
        headers: { 'Content-Type': 'application/json', Origin: adminUrl, ...(session ? { Cookie: session.cookie, 'X-CSRF-Token': session.csrf } : {}) },
        body: body === undefined ? undefined : JSON.stringify(body),
      });
      const text = await response.text();
      if (!response.ok) throw new Error(`The admin console refused ${method} ${path}: ${response.status} ${text.slice(0, 300)}`);
      return { response, body: text ? JSON.parse(text) : undefined };
    };
    const code = options.attach ? (await options.attach.setupCode()).trim() : (await readFile(join(workDir, 'data', 'setup-code'), 'utf8')).trim();
    await api('/setup', 'POST', { code, name: adminName, password: adminPassword });
    const login = await api('/login', 'POST', { name: adminName, password: adminPassword });
    const cookie = (login.response.headers.getSetCookie?.() ?? []).map((c) => c.split(';')[0]).join('; ');
    const session = { cookie, csrf: login.body.csrfToken as string };

    // 호스트: 서명 키는 메모리에만 있고 공개키만 콘솔에 등록한다.
    const { privateKey, publicKey } = generateKeyPairSync('ed25519');
    const kid = 'dev-1';
    host = await startMinimalHost({
      port: base + 2, hostId: options.hostId, hostName: options.hostName, sandboxUrl, signing: { kid, privateKey }, ...options.host,
    });
    await api('/hosts', 'POST', {
      id: host.hostId, name: options.hostName ?? 'Example Host', origins: [host.url],
      authorizeUrl: host.url + '/sandbox/authorize', websocketUrl: host.url.replace(/^http/, 'ws') + '/sandbox/ws',
      enabled: true, keys: [{ kid, publicKey: publicKey.export({ type: 'spki', format: 'pem' }).toString() }],
    }, session);
    say(`Registered ${host.hostId} in the admin console`);

    return { sandboxUrl, adminUrl, adminName, adminPassword, host, workDir, logFile, stop };
  } catch (error) {
    await stop();
    throw error;
  }
}
