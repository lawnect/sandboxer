import type { WorkerKernel } from 'unkernel/web';
import { startRender, type GuestSize } from './display';
import { registerChunkCache, type CacheState } from './chunk-cache/register';
import { StorageBlocked, type GuestExec, type SandboxStorage } from './storage/manager.svelte';
import { AgentClient } from './agent/client';
import type { LaunchContext } from './host/launch';

type State = 'boot' | 'display' | 'packages' | 'ready' | 'stopped' | 'error';
export type Update = (state: State, detail?: string) => void;
const launcher = '/opt/sandboxer/bin/sandboxer-guest';
const startPage = 'file:///opt/sandboxer/share/start.html';
const sdkURL = '/sdk/web.mjs';

// 부팅이 끝난 게스트에 호스트 쪽 기능(입력, 클립보드, 파일)이 붙는 손잡이.
export type Guest = {
  vm: WorkerKernel;
  sdk: typeof import('unkernel/web');
  canvas: HTMLCanvasElement;
  size: GuestSize;
  signal: AbortSignal;
  // 게스트 에이전트 데몬(root로 한 번 띄운 `sandboxer-guest agent`)과 말하는 손잡이. 죽으면 스스로 다시 띄운다.
  agent: AgentClient;
};

export type GuestEvents = {
  update: Update;
  cache: (state: CacheState) => void;
  ready: (guest: Guest) => void;
  // 저장소 관리자: 부팅 전에 디스크를 준비하고 게스트에 /home을 붙인다.
  storage: SandboxStorage;
};

// 부팅 옵션. context는 이 세션의 실행 맥락이다: 호스트가 준 디스크 열쇠·설정·(호스트, subject), 개발 모드는 개발 값.
// 호스트에서 연 세션은 프록시 세션 id가 실린 Wisp 주소(`/wisp/<id>/`)를 넘긴다. 개발 모드는 `/wisp/`다.
export type GuestOptions = {
  context: LaunchContext;
  wisp?: string;
};

export function startGuest(canvas: HTMLCanvasElement, size: GuestSize, events: GuestEvents, options: GuestOptions) {
  const lifetime = new AbortController();
  const { signal } = lifetime;
  let vm: WorkerKernel | undefined;
  // createKernel이 도는 동안은 VM이 아직 변수에 없다. 이때 멈추면 부팅 코드가 만든 VM을 멈춘 뒤에 잠금을 놓는다.
  let creating = false;
  const change = (state: State, detail?: string) => { if (!signal.aborted) events.update(state, detail); };
  // 디스크의 잠금은 VM이 멈춘 뒤에 놓는다. 그래야 같은 사용자의 다음 창이 아직 쓰는 중인 디스크를 열지 못한다.
  const stop = () => {
    lifetime.abort();
    if (vm) {
      void Promise.resolve(vm.stop()).catch((cause) => console.warn('Stopping the guest failed', cause)).finally(() => events.storage.release());
    } else if (!creating) {
      events.storage.release();
    }
  };
  window.addEventListener('pagehide', stop, { once: true, signal });

  async function boot() {
    // 서비스 워커를 먼저 켠다. 이미지 첫 읽기가 조각 캐시를 지나야 두 번째 시작에 받는 양이 준다.
    events.cache(await registerChunkCache());
    const sdk: typeof import('unkernel/web') = await import(/* @vite-ignore */ sdkURL);
    const response = await fetch('/image/manifest.json', { signal });
    if (!response.ok) throw Error('Image manifest unavailable');
    const { image, imageSha256 } = await response.json();
    if (signal.aborted) return;
    if (typeof image !== 'string' || !/^[\w.-]+\.erofs$/.test(image)) throw Error('Invalid image name');
    // 디스크를 열다 멈춰도 화면 비율이 CSS의 --aspect와 어긋나 문서가 넘치지 않게 캔버스 크기를 먼저 정한다.
    canvas.width = size.width;
    canvas.height = size.height;
    let disks;
    try {
      disks = await events.storage.prepare(imageSha256, options.context);
    } catch (error) {
      // 디스크를 열면 안 되는 상황(다른 창이 쓰는 중, 데이터를 열 수 없음)이다. 이유는 화면 알림이 설명한다.
      if (error instanceof StorageBlocked) { change('error'); stop(); return; }
      throw error;
    }
    const ws = new URL(options.wisp ?? '/wisp/', location.href);
    ws.protocol = location.protocol === 'https:' ? 'wss:' : 'ws:';
    creating = true;
    try {
      vm = await sdk.createKernel({
        worker: true, cpus: 4, memoryMiB: 3072, memoryFallbackMiB: [], signal,
        distro: new URL('/image/' + image, location.href).href,
        disks: events.storage.kernelDisks(disks),
        display: { width: size.width, height: size.height },
        net: { kind: 'net', backend: { kind: 'wisp', servers: ws.href } },
        log: (msg) => console.debug(msg),
      });
    } catch (error) {
      creating = false;
      // 만드는 도중 멈춘 경우 stop()은 잠금을 놓지 않고 넘겼다. VM이 없으므로 여기서 놓는다.
      if (signal.aborted) events.storage.release();
      throw error;
    }
    creating = false;
    if (signal.aborted) {
      try { await vm.stop(); } finally { events.storage.release(); }
      return;
    }
    const current = vm;
    vm.exited.then(({ code, reason }) => {
      events.storage.release();
      change(code ? 'error' : 'stopped', code ? reason : undefined);
    }).catch((cause) => {
      events.storage.release();
      if (!signal.aborted) change('error', String(cause));
    });
    startRender(current, canvas, signal);
    const input = current.evdev;
    if (!input) throw Error('Guest input unavailable');
    const stats = await current.stats();
    console.info('Guest resources', JSON.stringify({ cpus: stats.cpus, memoryMiB: current.memoryMiB, width: size.width, height: size.height, transport: current.transport }));
    if (stats.cpus !== 4 || current.memoryMiB !== 3072) throw Error('Guest resource allocation differs from the requested size');
    const root: GuestExec = async (args, { input: data, timeoutSeconds = 90 } = {}) => {
      const result = await current.exec(launcher, args, { user: 'root', input: data, signal: AbortSignal.any([signal, AbortSignal.timeout(timeoutSeconds * 1000)]) });
      return { stdout: String(result.stdout), stderr: String(result.stderr), exitCode: result.signal === null ? result.exitCode : -1 };
    };
    // 데이터 디스크를 /home에 붙이고 호스트 꾸러미를 설치하는 일은 root 명령으로 한 번씩 돌리고, 끝난 뒤에야 에이전트에게 제어를 넘긴다.
    // 이 둘은 데몬 동작이 아니므로 에이전트의 어떤 요청도 디스크와 꾸러미 목록을 바꿀 수 없다(protocol/GUEST-AGENT.md).
    if (disks.length) await events.storage.mount({ vm: current, exec: root });
    if (disks.length && events.storage.hasPackages) {
      change('packages');
      await events.storage.installPackages({ exec: root });
    }
    change('display');
    // 에이전트 데몬은 root로 한 번 띄운다. 입출력 파이프는 데몬만 쥐고, 게스트 안의 어떤 계정도 닿는 소켓을 열지 않는다.
    // 연결될 때마다(처음과 데몬이 죽어 다시 뜬 뒤) 화면과 브라우저를 세운다: 이미 있는 것은 그대로 두고 없는 것만 띄운다.
    // 사이트 로그인 유지는 브라우저를 띄우는 요청에 실어 보내고 프로필 자리는 데몬이 고른다. 데이터 디스크가 없으면 켜지 않는다.
    const keepLogins = disks.length > 0 && events.storage.keepLogins;
    const agent = new AgentClient(() => current.spawn(launcher, ['agent'], { pty: false, user: 'root' }), {
      log: (level, message) => console[level]('Guest ' + message),
      onConnect: async (client) => {
        await client.session.start(startPage, { keepLogins, signal: AbortSignal.any([signal, AbortSignal.timeout(90_000)]) });
      },
      onExit: ({ reason, willRestart }) => {
        if (!signal.aborted) console.error('Guest agent exited', JSON.stringify({ reason, willRestart }));
      },
      restartDelayMs: 500,
    });
    signal.addEventListener('abort', () => agent.close(), { once: true });
    await agent.start();
    if (signal.aborted) return;
    change('ready');
    events.storage.start(signal);
    events.ready({ vm: current, sdk, canvas, size, signal, agent });
  }
  boot().catch((e) => {
    if (signal.aborted) return;
    console.error(e);
    // 데이터를 열 수 없어 부팅이 멈춘 것이면 화면 알림이 이유를 말한다. 오류 문구를 따로 띄우지 않는다.
    change('error', e instanceof StorageBlocked || events.storage.explainBootFailure() ? undefined : String(e));
    stop();
  });
  return stop;
}
