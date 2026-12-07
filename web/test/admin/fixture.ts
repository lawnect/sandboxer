import { chromium, expect, test as base, type Page } from '@playwright/test';
import { execFile, spawn, type ChildProcess } from 'node:child_process';
import { once } from 'node:events';
import { chmod, mkdir, mkdtemp, readFile, rm, symlink, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { promisify } from 'node:util';

const run = promisify(execFile);
const repository = fileURLToPath(new URL('../../../', import.meta.url));

export const adminPort = Number(process.env.SANDBOXER_ADMIN_PORT || 18090);
export const sandboxPort = Number(process.env.SANDBOXER_E2E_SANDBOX_PORT || 18091);
export const origin = `http://127.0.0.1:${adminPort}`;

export type Console = { dataDir: string; workDir: string; setupCode: () => Promise<string>; stop: () => Promise<void> };

// 이미지 빌드 화면을 시험하려고 PATH 앞에 두는 가짜 go·docker다. 시험이 실행할 때 만들고 저장소에는 넣지 않는다.
// 가짜 go는 빌드 로그처럼 줄을 천천히 찍고 끝난다. 같은 폴더에 fail 파일이 있으면 마지막에 실패한다.
const fakeTool = `#!/usr/bin/env node
// 폴더의 package.json type에 따라 CommonJS나 ESM으로 읽히므로 둘 다 되는 getBuiltinModule을 쓴다.
const { existsSync } = process.getBuiltinModule('node:fs');
const { join, dirname } = process.getBuiltinModule('node:path');
if (!process.argv[1].endsWith('/go')) process.exit(0);
const lines = ['resolving package lists', 'step 1 of 5: base layers', 'step 2 of 5: system packages', 'step 3 of 5: python packages', 'step 4 of 5: node packages', 'step 5 of 5: packing the image'];
let index = 0;
const next = () => {
  if (index < lines.length) { console.log(lines[index++]); setTimeout(next, Number(process.env.SANDBOXER_FAKE_STEP_MS) || 700); return; }
  if (existsSync(join(dirname(process.argv[1]), 'fail'))) { console.error('build failed: the package mirror could not be reached'); process.exit(1); }
  console.log('done');
};
next();
`;

async function installFakeTools(dir: string): Promise<void> {
  await mkdir(dir, { recursive: true });
  for (const name of ['go', 'docker']) {
    await writeFile(join(dir, name), fakeTool);
    await chmod(join(dir, name), 0o755);
  }
}

// 읽기 전용 이미지 폴더의 파일을 심볼릭 링크로 이어 붙인 임시 이미지 폴더를 만든다(원본은 읽기만 한다).
export async function linkImageDir(source: string, target: string): Promise<string> {
  const { readdir } = await import('node:fs/promises');
  await mkdir(target, { recursive: true });
  for (const entry of await readdir(source)) {
    if (entry.startsWith('.') || entry === 'cache') continue;
    await symlink(join(source, entry), join(target, entry));
  }
  return target;
}

export type ConsoleOptions = { imageDir?: string; linkImageFrom?: string; builder?: boolean };

// 서버를 빌드해 임시 데이터 폴더로 띄운다. 이미지 폴더를 따로 주지 않으면 이미지 없이 콘솔만 도는 모드다.
export async function startConsole(options: ConsoleOptions = {}): Promise<Console> {
  const root = process.env.TEST_OUTPUT_DIR || tmpdir();
  await mkdir(root, { recursive: true });
  const work = await mkdtemp(join(root, 'admin-console-'));
  const binary = join(work, 'sandboxer');
  await run('go', ['build', '-o', binary, './cmd/sandboxer'], { cwd: repository });
  const dataDir = join(work, 'data');
  let imageDir = options.imageDir || join(work, 'image');
  if (options.linkImageFrom) imageDir = await linkImageDir(options.linkImageFrom, imageDir);
  await mkdir(imageDir, { recursive: true });
  const args = ['dev', '--image-dir', imageDir, '--data-dir', dataDir, '--admin-listen', `127.0.0.1:${adminPort}`, '--listen', `127.0.0.1:${sandboxPort}`];
  const env = { ...process.env };
  if (options.builder) {
    const fakeDir = join(work, 'fake-tools');
    await installFakeTools(fakeDir);
    env.PATH = `${fakeDir}:${process.env.PATH}`;
    args.push('--builder', 'docker', '--builder-dir', repository);
  }
  const child: ChildProcess = spawn(binary, args, { cwd: repository, env, stdio: ['ignore', 'pipe', 'pipe'] });
  const log: string[] = [];
  const collect = (chunk: Buffer) => { log.push(chunk.toString()); if (log.length > 400) log.shift(); };
  child.stdout?.on('data', collect);
  child.stderr?.on('data', collect);
  let exited = false;
  child.on('exit', () => { exited = true; });
  const deadline = Date.now() + 30_000;
  for (;;) {
    if (exited) throw new Error(`the server exited early:\n${log.join('')}`);
    try {
      if ((await fetch(`${origin}/admin/api/v1/setup-state`)).ok) break;
    } catch { /* 아직 뜨는 중이다. */ }
    if (Date.now() > deadline) throw new Error(`the server did not start:\n${log.join('')}`);
    await new Promise((resolve) => setTimeout(resolve, 150));
  }
  return {
    dataDir,
    workDir: work,
    setupCode: async () => (await readFile(join(dataDir, 'setup-code'), 'utf8')).trim(),
    stop: async () => {
      if (!exited) {
        child.kill('SIGTERM');
        await Promise.race([once(child, 'exit'), new Promise((resolve) => setTimeout(resolve, 8000))]);
        if (!exited) child.kill('SIGKILL');
      }
      await rm(work, { recursive: true, force: true });
    },
  };
}

export type Scene = { colorScheme: 'light' | 'dark'; width: number; height: number };

// 화면 하나를 새 프로필의 헤드리스 Chromium으로 연다. 콘솔 오류와 CSP 위반이 하나라도 있으면 시험이 실패한다.
export async function openPage(scene: Scene, use: (page: Page, problems: string[]) => Promise<void>): Promise<void> {
  const executablePath = process.env.CHROMIUM_EXECUTABLE;
  if (!executablePath) throw Error('Set CHROMIUM_EXECUTABLE');
  const root = process.env.TEST_OUTPUT_DIR || tmpdir();
  await mkdir(root, { recursive: true });
  const profile = await mkdtemp(join(root, 'admin-profile-'));
  try {
    const context = await chromium.launchPersistentContext(profile, {
      executablePath,
      headless: true,
      deviceScaleFactor: 1,
      colorScheme: scene.colorScheme,
      locale: 'en-US',
      viewport: { width: scene.width, height: scene.height },
    });
    try {
      const page = context.pages()[0];
      const problems: string[] = [];
      page.on('pageerror', (error) => problems.push(`page error: ${error.message}`));
      // 시험이 일부러 만든 거절(잘못된 코드·암호, 입력 검증 실패)은 브라우저가 콘솔에 오류로도 남긴다. 그 4xx 응답 기록만 빼고 나머지는 모두 문제로 센다.
      const expectedRejection = /^Failed to load resource: the server responded with a status of (401|403|409|422)\b/;
      page.on('console', (message) => { if (message.type() === 'error' && !expectedRejection.test(message.text())) problems.push(`console: ${message.text()}`); });
      page.on('requestfailed', (request) => problems.push(`request failed: ${request.url()} ${request.failure()?.errorText}`));
      await page.addInitScript(() => {
        document.addEventListener('securitypolicyviolation', (event) => {
          console.error(`CSP violation: ${event.violatedDirective} ${event.blockedURI}`);
        });
      });
      await page.emulateMedia({ colorScheme: scene.colorScheme });
      await use(page, problems);
    } finally {
      await context.close();
    }
  } finally {
    await rm(profile, { recursive: true, force: true });
  }
}

export const test = base.extend<{ consoleServer: Console; builderServer: Console }>({
  // eslint-disable-next-line no-empty-pattern
  consoleServer: async ({}, use) => {
    const server = await startConsole();
    try {
      await use(server);
    } finally {
      await server.stop();
    }
  },
  // eslint-disable-next-line no-empty-pattern
  builderServer: async ({}, use) => {
    const server = await startConsole({ builder: true });
    try {
      await use(server);
    } finally {
      await server.stop();
    }
  },
});

export { expect };
