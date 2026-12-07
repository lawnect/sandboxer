// 호스트가 서명한 proxyGrant를 프록시 세션으로 바꾸고 만료 전에 연장한다.
//
// ## 목적
//   - Wisp 주소에 실을 세션 id를 얻는다(`POST /sessions`). 운영 서버(`serve`)만 이 길을 열고, 개발 서버는 세션 없이 Wisp를 연다.
//   - 부팅 뒤에도 만료 전에 호스트에게 새 grant를 받아 같은 세션을 연장한다.
//
// ## 불변식
//   - grant와 세션 id는 로그·화면에 쓰지 않는다.
//   - 연장은 같은 세션 id로만 한다. 연장에 실패해도 세션을 끝내지 않는다(만료되면 서버가 Wisp를 끊고 게스트는 네트워크를 잃을 뿐이다).
//   - 연장 요청은 한 번에 하나다. grant가 올 때까지 같은 요청을 겹쳐 보내지 않는다.
export type ExchangeResult = { session: string; expiresIn: number };

export class ExchangeError extends Error {
  readonly status: number;
  readonly code: string;
  constructor(status: number, code: string) {
    super('The proxy refused the session (' + status + ' ' + code + ')');
    this.status = status;
    this.code = code;
  }
}

export type Fetch = (input: string, init: { method: string; headers: Record<string, string>; body: string }) => Promise<Pick<Response, 'ok' | 'status' | 'json'>>;

// 프록시 세션을 만들거나 연장한다. 거절하면 `ExchangeError`다.
export async function exchange(grant: string, existing: string | undefined, fetcher: Fetch = (input, init) => fetch(input, init)): Promise<ExchangeResult> {
  const response = await fetcher('/sessions', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(existing ? { token: grant, session: existing } : { token: grant }),
  });
  let body: unknown;
  try { body = await response.json(); } catch { body = undefined; }
  if (!response.ok) {
    const code = typeof (body as { error?: unknown })?.error === 'string' ? (body as { error: string }).error : 'unknown';
    throw new ExchangeError(response.status, code);
  }
  const value = body as { session?: unknown; expiresIn?: unknown };
  if (typeof value?.session !== 'string' || typeof value.expiresIn !== 'number' || !Number.isFinite(value.expiresIn) || value.expiresIn <= 0) {
    throw new ExchangeError(response.status, 'bad_response');
  }
  return { session: value.session, expiresIn: value.expiresIn };
}

export type ProxyHooks = {
  // 호스트에게 새 grant를 부탁한다(응답은 `grant()`로 들어온다).
  requestGrant(): void;
  // 연장이 끝났을 때(성공이면 남은 초, 실패면 undefined).
  extended?(expiresIn: number | undefined): void;
  log(level: 'warn' | 'error', message: string, fields?: Record<string, unknown>): void;
};

export class ProxyLease {
  readonly session: string;
  private hooks: ProxyHooks;
  private fetcher: Fetch;
  private timer: ReturnType<typeof setTimeout> | undefined;
  private expiresAt: number;
  private waiting = false;
  private stopped = false;
  private failures = 0;

  constructor(session: string, expiresIn: number, hooks: ProxyHooks, fetcher?: Fetch) {
    this.session = session;
    this.hooks = hooks;
    this.fetcher = fetcher ?? ((input, init) => fetch(input, init));
    this.expiresAt = Date.now() + expiresIn * 1000;
    this.schedule(expiresIn);
  }

  // 남은 시간의 절반(최소 1초)이 지나면 연장을 시작한다.
  private schedule(remainingSeconds: number) {
    clearTimeout(this.timer);
    if (this.stopped) return;
    const delay = Math.max(1000, remainingSeconds * 500);
    this.timer = setTimeout(() => this.ask(), delay);
  }

  private ask() {
    if (this.stopped || this.waiting) return;
    this.waiting = true;
    this.hooks.requestGrant();
    // 호스트가 속도 제한 등으로 요청을 건너뛰어도 영구 대기하지 않게 만료 전까지 다시 요청한다.
    const remaining = (this.expiresAt - Date.now()) / 1000;
    if (remaining > 2) {
      clearTimeout(this.timer);
      this.timer = setTimeout(() => {
        if (this.stopped || !this.waiting) return;
        this.waiting = false;
        this.ask();
      }, Math.min(5000, Math.max(1500, remaining * 250)));
    }
  }

  // 연결이 다시 붙었을 때 기다리던 연장이 있으면 다시 부탁한다(끊긴 동안 보낸 요청은 사라졌을 수 있다).
  reconnected() {
    if (this.waiting && !this.stopped) {
      this.waiting = false;
      this.ask();
    }
  }

  // 호스트가 새 grant를 보냈다.
  async grant(token: string) {
    if (this.stopped || !this.waiting) return;
    this.waiting = false;
    clearTimeout(this.timer);
    try {
      const result = await exchange(token, this.session, this.fetcher);
      if (this.stopped) return;
      this.failures = 0;
      this.expiresAt = Date.now() + result.expiresIn * 1000;
      this.hooks.extended?.(result.expiresIn);
      this.schedule(result.expiresIn);
    } catch (error) {
      if (this.stopped) return;
      this.failures++;
      this.hooks.log('warn', 'the proxy session could not be extended', { error: String(error).slice(0, 300), failures: this.failures });
      this.hooks.extended?.(undefined);
      // 만료까지 남은 시간 안에서 다시 시도한다. 서버가 거절한 이유는 되풀이해도 같으므로 느려지게 한다.
      const remaining = (this.expiresAt - Date.now()) / 1000;
      if (remaining > 1) this.schedule(Math.min(remaining, 2 * Math.min(this.failures, 5)));
    }
  }

  get secondsLeft(): number { return Math.max(0, (this.expiresAt - Date.now()) / 1000); }

  stop() {
    this.stopped = true;
    clearTimeout(this.timer);
  }
}
