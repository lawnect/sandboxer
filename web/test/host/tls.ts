import { execFile } from 'node:child_process';
import { X509Certificate, createHash } from 'node:crypto';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import { request } from 'node:https';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

// TLS 시험이 쓰는 Docker 도우미: Pebble(Let's Encrypt의 시험용 ACME 서버)을 띄우고, 컨테이너 로그와 인증서 지문을 다룬다.
// 컨테이너 이름은 늘 `sbx-tls-`로 시작한다(다른 컨테이너는 건드리지 않는다).

export const PEBBLE_CONTAINER = 'sbx-tls-pebble';
export const PEBBLE_IMAGE = 'ghcr.io/letsencrypt/pebble:latest';
// Pebble의 확인 서버가 컨테이너 안에서 이 이름을 호스트 주소로 풀어(--add-host) 호스트의 시험 포트로 접속한다. 공개 접미사가 아닌 `.test`라 Pebble이 받는다.
export const PEBBLE_HOST = 'sandbox.test';

export function docker(args: string[], options: { allowFailure?: boolean; env?: Record<string, string>; cwd?: string } = {}): Promise<string> {
  return new Promise((resolve, reject) => {
    execFile('docker', args, { maxBuffer: 32 << 20, cwd: options.cwd, env: options.env ? { ...process.env, ...options.env } : process.env }, (error, stdout, stderr) => {
      if (error && !options.allowFailure) reject(new Error(`docker ${args.join(' ')} failed: ${error.message}\n${stderr}`));
      else resolve(String(stdout) + String(stderr));
    });
  });
}

export async function dockerAvailable(): Promise<boolean> {
  try { await docker(['info', '--format', '{{.ServerVersion}}']); return true; } catch { return false; }
}

// 컨테이너가 쓴 로그 전체(표준 출력과 오류).
export const containerLogs = (name: string) => docker(['logs', name], { allowFailure: true });

// PEM 인증서의 공개키(SPKI) SHA-256을 base64로 돌려준다. Chromium의 --ignore-certificate-errors-spki-list가 받는 모양이다.
export function spkiHash(pem: string): string {
  const der = new X509Certificate(pem).publicKey.export({ type: 'spki', format: 'der' });
  return createHash('sha256').update(der).digest('base64');
}

// 이 지문 목록의 인증서가 서버가 보낸 사슬에 있으면 Chromium이 그 사슬의 오류를 무시한다. 시험 전용이다: 운영 브라우저에는 쓰지 않는다.
export const trustFlags = (pems: string[]) => [`--ignore-certificate-errors-spki-list=${pems.map(spkiHash).join(',')}`];

function getPem(url: string, ca: string): Promise<string> {
  return new Promise((resolve, reject) => {
    // Pebble은 User-Agent가 없는 요청을 거절한다(400).
    const req = request(url, { ca, timeout: 5000, headers: { 'User-Agent': 'sandboxer-tls-test' } }, (res) => {
      const chunks: Buffer[] = [];
      res.on('data', (c) => chunks.push(c));
      res.on('end', () => (res.statusCode === 200 ? resolve(Buffer.concat(chunks).toString()) : reject(new Error(`${url}: ${res.statusCode}`))));
    });
    req.on('error', reject);
    req.on('timeout', () => req.destroy(new Error(`${url}: timeout`)));
    req.end();
  });
}

export type Pebble = {
  // --acme-directory에 줄 주소와, 그 디렉터리 서버의 인증서를 확인할 CA 파일(--acme-ca-file).
  directoryUrl: string;
  caFile: string;
  // Pebble이 이번 실행에서 만든 루트와 중간 인증서(PEM). 발급한 인증서를 확인할 때 쓴다.
  root: string;
  intermediate: string;
  logs(): Promise<string>;
  stop(): Promise<void>;
};

export type PebblePorts = { directory: number; management: number; http: number; tls: number };

// Pebble을 띄운다. http·tls는 Pebble의 확인 서버가 호스트에서 접속할 포트이고, 시험 서버가 그 포트에서 HTTP-01과 TLS-ALPN-01에 답한다.
// PEBBLE_VA_ALWAYS_VALID는 쓰지 않는다: 확인은 건너뛰지 않고 실제로 한다.
export async function startPebble(ports: PebblePorts): Promise<Pebble> {
  await docker(['rm', '-f', PEBBLE_CONTAINER], { allowFailure: true });
  const dir = await mkdtemp(join(tmpdir(), 'sbx-tls-pebble-'));
  const config = {
    pebble: {
      listenAddress: '0.0.0.0:14000', managementListenAddress: '0.0.0.0:15000',
      certificate: '/test/certs/localhost/cert.pem', privateKey: '/test/certs/localhost/key.pem',
      httpPort: ports.http, tlsPort: ports.tls, ocspResponderURL: '', externalAccountBindingRequired: false,
    },
  };
  const configFile = join(dir, 'pebble-config.json');
  await writeFile(configFile, JSON.stringify(config));
  await docker(['create', '--name', PEBBLE_CONTAINER, '--add-host', `${PEBBLE_HOST}:host-gateway`,
    '-p', `127.0.0.1:${ports.directory}:14000`, '-p', `127.0.0.1:${ports.management}:15000`,
    '-e', 'PEBBLE_VA_NOSLEEP=1', PEBBLE_IMAGE, '-config', '/pebble-config.json']);
  const caFile = join(dir, 'pebble.minica.pem');
  try {
    await docker(['cp', configFile, `${PEBBLE_CONTAINER}:/pebble-config.json`]);
    await docker(['cp', `${PEBBLE_CONTAINER}:/test/certs/pebble.minica.pem`, caFile]);
    await docker(['start', PEBBLE_CONTAINER]);
    const { readFile } = await import('node:fs/promises');
    const ca = await readFile(caFile, 'utf8');
    const directoryUrl = `https://localhost:${ports.directory}/dir`;
    for (const deadline = Date.now() + 30_000; ; await new Promise((r) => setTimeout(r, 300))) {
      try { await getPem(directoryUrl, ca); break; } catch (error) {
        if (Date.now() > deadline) throw new Error(`Pebble did not answer on its directory: ${error}\n${await containerLogs(PEBBLE_CONTAINER)}`);
      }
    }
    const management = `https://localhost:${ports.management}`;
    const root = await getPem(`${management}/roots/0`, ca);
    const intermediate = await getPem(`${management}/intermediates/0`, ca);
    return {
      directoryUrl, caFile, root, intermediate,
      logs: () => containerLogs(PEBBLE_CONTAINER),
      stop: async () => { await docker(['rm', '-f', PEBBLE_CONTAINER], { allowFailure: true }); await rm(dir, { recursive: true, force: true }); },
    };
  } catch (error) {
    await docker(['rm', '-f', PEBBLE_CONTAINER], { allowFailure: true });
    await rm(dir, { recursive: true, force: true });
    throw error;
  }
}
