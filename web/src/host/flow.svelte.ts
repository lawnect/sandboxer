// 호스트에서 시작한 세션의 전체 흐름: 시작 왕복 → 연결 → 창 잠금 → 프록시 세션 → 에이전트 요청·제어 상태 → 끝.
//
// ## 목적
//   - PLAN의 "Launch and connect" 1~7단계를 한 곳에서 순서대로 실행하고, 화면이 읽을 상태를 `$state`로 둔다.
//   - 게스트 부팅은 `start()`가 `{ context, wisp }`를 돌려준 뒤에만 시작한다.
//
// ## 파이프라인
//   #host=<id> → GET /hosts/<id> → state 저장 → 호스트 로그인 주소로 이동
//   #host=<id>&code&state → state 확인 → 조각 정리 → WebSocket hello → welcome
//     → 창 잠금(acquire): 비어 있음 | 다른 창에 넘김(이 창은 닫음) | 빼앗음
//     → POST /sessions(운영 서버만) → { context, wisp } 반환 → (App이 게스트 부팅) → guestReady → ready·state 보고
//
// ## 불변식
//   - 끝은 한 번이다(`end`). 끝나면 요청이 모두 끝나고, 프록시 연장·창 잠금·소켓이 정리되고, 게스트가 멈춘다.
//   - 이용자가 입력하면 곧바로 제어가 이용자에게 가고, 그동안 도착한 에이전트 요청은 `RequestGate`가 붙잡는다.
//   - 호스트가 준 문자열은 화면에 글자로만 그린다. 상태 코드(이유)는 사전에서 고른 문장만 보인다.
//   - 실패는 이유와 함께 콘솔에 남긴다(비밀값 제외).
import type { Control, HostMessage, Visibility } from '../../../protocol/host.v1.ts';
import { Bridge, type AgentLike } from './bridge.ts';
import { pairHash } from '../storage/names.ts';
import { acquire, type Holder } from './handover.ts';
import { authorizeTarget, hasConsent, parseLaunchHash, parsePublicHost, randomState, saveConsent, saveState, takeState, type LaunchContext, type PublicHost } from './launch.ts';
import { HostLink } from './link.ts';
import { ExchangeError, ProxyLease, exchange } from './proxy.ts';
import type { EndKind } from './text.ts';

export type FlowPhase = 'starting' | 'confirming' | 'authorizing' | 'connecting' | 'handover' | 'booting' | 'running' | 'ended';
export type BootPlan = { context: LaunchContext; wisp: string };

// 끝낸 이유가 이 목록에 있으면 '시작하지 못함'으로, 아니면 '끝남'으로 본다.
const START_FAILURES = new Set<string>([
  'unknown_host', 'invalid_link', 'state_mismatch', 'unreachable', 'invalid_code', 'unsupported_version', 'unavailable', 'protocol', 'network_refused',
]);

export class HostFlow {
  phase = $state<FlowPhase>('starting');
  hostName = $state('');
  displayName = $state('');
  control = $state<Control>('agent');
  held = $state(0);
  visibility = $state<Visibility>('visible');
  reconnecting = $state(false);
  // 프록시 세션의 연장이 끝나 네트워크가 끊겼는지. 운영 서버에서만 뜻이 있다.
  networkEnded = $state(false);
  ended = $state<{ kind: EndKind; reason: string } | undefined>();
  hostId = $state('');
  // (호스트, subject)마다 정해지는 칸 이름(해시). 이용자마다 저장소 칸이 따로라는 것을 시험이 본다. Web Lock 이름과 같은 값이다.
  slot = $state('');

  private info: PublicHost | undefined;
  private link: HostLink | undefined;
  private holder: Holder | undefined;
  private lease: ProxyLease | undefined;
  private leaseTimer: ReturnType<typeof setTimeout> | undefined;
  private context: LaunchContext | undefined;
  private readySent = false;
  private bridge: Bridge;
  private stopGuest: () => void = () => {};
  private detached = false;
  private replacedWhileWaiting = false;
  // 'confirming' 단계에서 이용자의 확인·취소를 기다리는 약속을 푼다.
  private answer: ((confirmed: boolean) => void) | undefined;
  private listeners = new AbortController();

  constructor() {
    this.bridge = new Bridge({
      progress: (id, name, data) => { this.link?.send({ t: 'progress', id, name, ...(data ? { data } : {}) }); },
      result: (id, outcome) => { this.link?.send(outcome.ok ? { t: 'result', id, ok: true, result: outcome.result } : { t: 'result', id, ok: false, error: outcome.error }); },
      changed: (state) => { this.control = state.control; this.held = state.held; this.sendState(); },
      log: (level, message, fields) => console[level]('Host ' + message, fields ? JSON.stringify(fields) : ''),
    });
    const { signal } = this.listeners;
    document.addEventListener('visibilitychange', () => this.visibilityChanged(), { signal });
    document.addEventListener('freeze', () => { this.visibility = 'frozen'; this.sendState(); }, { signal });
    document.addEventListener('resume', () => this.visibilityChanged(), { signal });
    window.addEventListener('pagehide', () => this.pageGone(), { once: true, signal });
    this.visibility = document.visibilityState === 'hidden' ? 'hidden' : 'visible';
  }

  // await 사이에 다른 경로가 세션을 끝냈는지(타입 좁히기에 걸리지 않게 메서드로 본다).
  private over(): boolean { return this.phase === 'ended'; }

  // App이 게스트를 멈추는 방법을 알려 준다. 세션이 끝나면 부른다.
  onStop(stop: () => void) { this.stopGuest = stop; }

  private visibilityChanged() {
    this.visibility = document.visibilityState === 'hidden' ? 'hidden' : 'visible';
    this.sendState();
  }

  private pageGone() {
    if (this.phase === 'ended') return;
    // 창이 닫히거나 이동한다. 호스트가 유예 시간을 기다리지 않고 바로 알게 한다.
    this.link?.close('page_closed');
  }

  private fail(reason: string): null {
    console.error('Host launch failed', reason);
    this.end(reason, false);
    return null;
  }

  // 시작 흐름을 실행한다. 게스트를 부팅해도 되면 계획을 돌려주고, 이 창이 이동하거나 끝났으면 null이다.
  async start(): Promise<BootPlan | null> {
    const parsed = parseLaunchHash(location.hash);
    if (parsed.kind === 'dev') return this.fail('invalid_link');
    if (parsed.kind === 'invalid') {
      history.replaceState(null, '', location.pathname + location.search);
      return this.fail('invalid_link');
    }
    this.hostId = parsed.hostId;
    // 돌아온 주소라면 무엇보다 먼저 조각에서 code와 state를 지운다(호스트 id만 남긴다: 새로고침이 새 시작 왕복이 되게).
    if (parsed.kind === 'return') history.replaceState(null, '', location.pathname + location.search + '#host=' + encodeURIComponent(parsed.hostId));
    let info: PublicHost | undefined;
    try {
      const response = await fetch('/hosts/' + encodeURIComponent(parsed.hostId), { headers: { Accept: 'application/json' } });
      if (response.ok) info = parsePublicHost(await response.json(), parsed.hostId);
      else console.warn('Host information refused', response.status);
    } catch (error) {
      console.warn('Host information unavailable', String(error));
    }
    if (!info) return this.fail('unknown_host');
    this.info = info;
    this.hostName = info.name;

    if (parsed.kind === 'start') {
      // 호스트가 연 새 창은 먼저 "<호스트>에서 샌드박스 사용을 요청합니다"를 묻는다. 확인해야 로그인 왕복으로 간다.
      if (!hasConsent(sessionStorage, info.id)) {
        this.phase = 'confirming';
        const confirmed = await new Promise<boolean>((resolve) => { this.answer = resolve; });
        this.answer = undefined;
        if (this.over()) return null;
        if (!confirmed) {
          this.end('declined', false, 'declined');
          // 호스트가 window.open으로 연 창이면 닫힌다. 닫히지 않으면 끝난 안내와 [다시 열기]가 남는다.
          window.close();
          return null;
        }
        saveConsent(sessionStorage, info.id);
      }
      const state = randomState();
      saveState(sessionStorage, info.id, state);
      this.phase = 'authorizing';
      location.replace(authorizeTarget(info.authorizeUrl, state, { origin: location.origin, korean: /^\/ko(?:\/|$)/.test(location.pathname) }));
      return null;
    }

    // 돌아온 주소: state를 확인한다.
    if (!takeState(sessionStorage, info.id, parsed.state)) return this.fail('state_mismatch');

    this.phase = 'connecting';
    const opened = await HostLink.connect(info.websocketUrl, parsed.code, this.linkHandlers());
    if (!opened.ok) return this.fail(opened.reason);
    this.link = opened.link;
    const welcome = opened.welcome;
    this.displayName = welcome.displayName;
    this.context = { mode: 'host', hostId: info.id, subject: welcome.subject, hostName: info.name, displayName: welcome.displayName, diskKey: welcome.diskKey, settings: welcome.settings };
    this.slot = await pairHash(info.id, welcome.subject);
    this.sendState();

    // 이 사용자(호스트, subject)의 창이 이미 있으면 새 세션을 그 창에 넘기고 이 창은 닫는다.
    this.phase = 'handover';
    let taken: Awaited<ReturnType<typeof acquire>>;
    try {
      taken = await acquire(info.id, welcome.subject, welcome.resumeToken, { log: (level, message) => console[level]('Host ' + message) });
    } catch (error) {
      console.error('Host window lock failed', String(error));
      this.link.close('unavailable');
      return this.fail('unavailable');
    }
    if (taken.kind === 'adopted') {
      // 세션은 이제 다른 창의 것이다. 이 창은 소켓을 놓고(닫기 메시지를 보내지 않는다) 닫는다.
      this.detached = true;
      this.link.detach();
      this.end('moved', false, 'moved');
      try { window.close(); } catch { /* 닫히지 않으면 안내 화면이 남는다. */ }
      return null;
    }
    if (this.replacedWhileWaiting) {
      // 기다리는 사이 다른 창이 이 세션을 가져갔는데 응답이 오지 않았다. 세션이 없으므로 이어 갈 수 없다.
      taken.holder.release();
      return this.fail('connection_lost');
    }
    if (this.over()) {
      taken.holder.release();
      return null;
    }
    this.holder = taken.holder;
    this.holder.onStolen(() => { console.warn('Host window lock was taken over by another window'); this.end('stolen', true); });
    this.holder.serve((token) => this.takeOver(token));

    // 프록시 세션: 운영 서버만 연다. 개발 서버는 세션 없이 Wisp를 연다.
    let wisp = '/wisp/';
    if (info.proxySessions) {
      try {
        const result = await exchange(welcome.proxyGrant, undefined);
        if (this.over()) return null;
        wisp = '/wisp/' + result.session + '/';
        this.lease = new ProxyLease(result.session, result.expiresIn, {
          requestGrant: () => { this.link?.send({ t: 'proxyGrantRequest' }); },
          extended: (expiresIn) => {
            if (expiresIn !== undefined) {
              this.networkEnded = false;
              this.watchLease();
            }
          },
          log: (level, message, fields) => console[level]('Host ' + message, fields ? JSON.stringify(fields) : ''),
        });
        this.watchLease();
      } catch (error) {
        if (this.over()) return null;
        console.error('Proxy session refused', error instanceof ExchangeError ? error.message : String(error));
        this.link.close('network_refused');
        return this.fail('network_refused');
      }
    }
    if (this.over()) return null;
    this.phase = 'booting';
    return { context: this.context, wisp };
  }

  // 만료까지 연장이 오지 않으면 네트워크가 끊긴 것으로 표시한다.
  private watchLease() {
    clearTimeout(this.leaseTimer);
    const lease = this.lease;
    if (!lease || this.phase === 'ended') return;
    if (lease.secondsLeft <= 0.5) {
      this.networkEnded = true;
      return;
    }
    this.leaseTimer = setTimeout(() => {
      if (this.lease !== lease || this.phase === 'ended') return;
      if (lease.secondsLeft <= 0.5) {
        this.networkEnded = true;
        return;
      }
      this.watchLease();
    }, Math.max(500, Math.min(5000, lease.secondsLeft * 1000 + 200)));
  }

  private linkHandlers() {
    return {
      message: (message: HostMessage) => this.onHostMessage(message),
      reconnecting: () => {
        this.reconnecting = true;
        // 호스트는 끊김으로 모든 요청을 실패로 보았다. 붙잡은 요청과 실행 중인 요청을 정리한다.
        this.bridge.reset();
      },
      open: (kind: 'resumed' | 'adopted') => {
        // 다른 창의 새 세션을 가져왔다면 앞 세션의 요청은 모두 끝난 것이다.
        if (kind === 'adopted') this.bridge.reset(true);
        this.reconnecting = false;
        this.sendState();
        if (this.readySent) this.link?.send({ t: 'ready' });
        this.lease?.reconnected();
      },
      lost: (reason: 'connection_lost' | 'invalid_resume' | 'protocol' | 'replaced') => {
        // 대기 중인 새 창이 다른 창에 넘겨진 경우: 곧 'adopted' 응답이 온다(acquire가 처리한다).
        if (reason === 'replaced' && this.phase === 'handover') { this.replacedWhileWaiting = true; return; }
        this.end(reason === 'replaced' ? 'superseded' : reason, false);
      },
      log: (level: 'warn' | 'error', message: string, fields?: Record<string, unknown>) => console[level]('Host ' + message, fields ? JSON.stringify(fields) : ''),
    };
  }

  // 다른 창이 넘긴 새 세션의 소켓을 이 창으로 가져온다.
  private async takeOver(resumeToken: string): Promise<boolean> {
    const link = this.link;
    if (!link || this.phase === 'ended') return false;
    console.info('Host session handed over from another window');
    return link.adopt(resumeToken);
  }

  private onHostMessage(message: HostMessage) {
    switch (message.t) {
      case 'request': this.bridge.receive(message); return;
      case 'cancel': this.bridge.cancel(message.id); return;
      case 'proxyGrant': void this.lease?.grant(message.proxyGrant); return;
      case 'closed': this.end(message.reason, false); return;
      default: return;
    }
  }

  private sendState() {
    this.link?.send({ t: 'state', control: this.bridge.gate.control, visibility: this.visibility });
  }

  // 게스트가 부팅을 마쳤다. 호스트에 준비됨을 알리고 요청을 받기 시작한다.
  guestReady(agent: AgentLike) {
    if (this.phase === 'ended') return;
    this.bridge.attach(agent);
    this.phase = 'running';
    this.readySent = true;
    this.link?.send({ t: 'ready' });
    this.sendState();
  }

  // 게스트가 멈췄다(부팅 실패·종료).
  guestEnded(reason: 'guest_stopped' | 'guest_error') {
    if (this.phase === 'ended') return;
    this.end(reason, true);
  }

  // 이용자가 직접 조작했다. 제어가 이용자에게 간다.
  userActivity() {
    if (this.phase !== 'running') return;
    this.bridge.gate.setControl('user');
  }

  // 이용자가 AI에게 돌려준다. 붙잡아 둔 요청이 도착 순서대로 시작된다.
  giveBack() {
    if (this.phase !== 'running') return;
    this.bridge.gate.setControl('agent');
  }

  // 컴포넌트가 내려갈 때 전역 리스너와 남은 자원을 정리한다.
  dispose() {
    this.listeners.abort();
    clearTimeout(this.leaseTimer);
    this.lease?.stop();
    this.holder?.release();
  }

  // 세션을 끝낸다. 이유는 화면 문구의 열쇠이고, 호스트에 알릴 때는 같은 이유를 쓴다.
  end(reason: string, notifyHost: boolean, kind?: EndKind) {
    if (this.phase === 'ended') return;
    // 요청 확인을 기다리던 중이면 그 기다림도 끝낸다(start가 끝난 것을 보고 멈춘다).
    const waiting = this.answer;
    const endKind: EndKind = kind ?? (START_FAILURES.has(reason) ? 'failed' : 'ended');
    this.phase = 'ended';
    this.ended = { kind: endKind, reason };
    waiting?.(false);
    this.reconnecting = false;
    this.listeners.abort();
    this.bridge.end();
    this.lease?.stop();
    clearTimeout(this.leaseTimer);
    this.holder?.release();
    if (notifyHost && !this.detached) this.link?.close(/^[a-z][a-z0-9_]{0,31}$/.test(reason) ? reason : 'closed');
    else if (!this.detached) this.link?.detach();
    this.stopGuest();
  }

  // 처음부터 다시 연다: 같은 호스트의 시작 주소로 돌아간다.
  // 요청 확인 단계의 [확인]·[취소]. 그 단계가 아니면 아무것도 하지 않는다.
  confirm() { this.answer?.(true); }
  cancel() { this.answer?.(false); }

  reopen() {
    if (this.hostId) history.replaceState(null, '', location.pathname + location.search + '#host=' + encodeURIComponent(this.hostId));
    location.reload();
  }
}
