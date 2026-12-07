// 호스트의 에이전트 요청을 게스트 에이전트 클라이언트로 옮기고 진행·결과를 호스트로 돌려보낸다.
//
// ## 파이프라인
//   호스트 request → [Bridge.receive] 허용 확인 → [RequestGate] 제어 확인 → 게스트 에이전트 요청 → progress → result
//
// ## 불변식
//   - 호스트 프로토콜이 허용한 동작(`HOST_OPS`)만 게스트로 간다. 클립보드·내려받기 폴더·붙여넣기·세션 시작은 호스트가 보낼 수 없다.
//   - 요청마다 결과는 한 번만 보낸다. 취소·세션 끝과 경합해도 두 번 보내지 않는다.
//   - 게스트가 준비되기 전과 세션이 끝난 뒤의 요청은 대기시키지 않고 곧바로 오류로 끝낸다.
//   - 제어 상태는 호스트가 알 수 있게 바뀔 때마다 `state`로 보낸다.
import { ERROR_CODES, HOST_OPS, MAX_INPUT_BYTES, type ErrorBody, type ErrorCode, type HostOp, type Request } from '../../../protocol/host.v1.ts';
import { AgentError } from '../agent/connection.ts';
import { fromBase64 } from '../agent/frame.ts';
import { RequestGate } from './gate.ts';

// 게스트 에이전트 클라이언트 가운데 브리지가 쓰는 부분. 시험은 가짜로 갈아 끼운다.
export interface AgentLike {
  request(op: string, args?: object, options?: { signal?: AbortSignal; onEvent?: (name: string, data: any) => void; input?: Uint8Array | string }): Promise<any>;
}

export type BridgeOutput = {
  progress(id: number, name: string, data: Record<string, unknown> | undefined): void;
  result(id: number, outcome: { ok: true; result: Record<string, unknown> } | { ok: false; error: ErrorBody }): void;
  // 제어 상태나 대기 수가 바뀌었다.
  changed(state: { control: 'user' | 'agent'; held: number }): void;
  log(level: 'debug' | 'warn' | 'error', message: string, fields?: Record<string, unknown>): void;
};

const KNOWN = new Set<string>(HOST_OPS);
const KNOWN_ERRORS = new Set<string>(ERROR_CODES);

export class Bridge {
  readonly gate: RequestGate<Request>;
  private agent: AgentLike | undefined;
  private running = new Map<number, AbortController>();
  // 이 id는 이미 받았다(대기 중·실행 중·끝남). 같은 id를 다시 보내는 호스트 오류를 거절한다.
  private seen = new Set<number>();
  private out: BridgeOutput;
  private ended = false;
  // 세대. 연결이 끊기거나 호스트 세션이 바뀌면 올라가고, 앞 세대에서 시작한 요청의 늦은 결과는 보내지 않는다(호스트는 이미 실패로 보았다).
  private generation = 0;

  constructor(out: BridgeOutput) {
    this.out = out;
    this.gate = new RequestGate<Request>((request) => this.run(request), (state) => out.changed(state));
  }

  // 게스트가 준비되면 에이전트를 붙인다.
  attach(agent: AgentLike) { this.agent = agent; }

  get ready() { return this.agent !== undefined && !this.ended; }

  receive(request: Request) {
    if (this.seen.has(request.id)) {
      this.out.log('warn', 'the host reused a request id', { id: request.id });
      return;
    }
    this.seen.add(request.id);
    if (this.ended) return this.fail(request.id, 'session_closed', 'The session has ended');
    if (!KNOWN.has(request.op)) return this.fail(request.id, 'unknown_op', 'The operation is not available to hosts');
    if (!this.agent) return this.fail(request.id, 'not_ready', 'The sandbox is still starting');
    this.gate.submit(request);
  }

  cancel(id: number) {
    const held = this.gate.cancel(id);
    if (held) {
      this.fail(id, 'cancelled', 'The request was cancelled before it started');
      return;
    }
    this.running.get(id)?.abort();
  }

  private fail(id: number, code: ErrorCode, message: string) {
    this.out.result(id, { ok: false, error: { code, message } });
  }

  private async run(request: Request) {
    const agent = this.agent;
    if (!agent) return this.fail(request.id, 'not_ready', 'The sandbox is still starting');
    const controller = new AbortController();
    const generation = this.generation;
    this.running.set(request.id, controller);
    // 시작 순서를 관측할 수 있게 한 줄 남긴다(내용은 싣지 않는다).
    this.out.log('debug', 'host request started', { id: request.id, op: request.op });
    try {
      let input: Uint8Array | undefined;
      if (request.input !== undefined) {
        input = fromBase64(request.input);
        if (input.length > MAX_INPUT_BYTES) throw new AgentError('too_large', 'The request body is larger than ' + MAX_INPUT_BYTES + ' bytes');
      }
      const result = await agent.request(request.op as HostOp, request.args, {
        signal: controller.signal,
        input,
        onEvent: (name, data) => {
          if (this.ended || generation !== this.generation || typeof name !== 'string' || name.length === 0) return;
          this.out.progress(request.id, name.slice(0, 32), data && typeof data === 'object' && !Array.isArray(data) ? data : undefined);
        },
      });
      if (!this.ended && generation === this.generation) this.out.result(request.id, { ok: true, result: result && typeof result === 'object' && !Array.isArray(result) ? result : {} });
    } catch (error) {
      if (this.ended || generation !== this.generation) return;
      const body = describe(error, controller.signal.aborted);
      if (body.code === 'internal') this.out.log('error', 'a host request failed unexpectedly', { id: request.id, op: request.op, error: String(error).slice(0, 500) });
      this.out.result(request.id, { ok: false, error: body });
    } finally {
      if (generation === this.generation) this.running.delete(request.id);
    }
  }

  // 호스트와의 연결이 끊겼거나(같은 세션) 다른 창의 새 세션을 가져왔다(newSession). 호스트는 진행 중인 요청을 모두 실패로 보았으므로
  // 붙잡은 것은 버리고 실행 중인 것은 멈춘다(다시 보내는 것은 호스트의 몫이다). 새 세션은 요청 번호가 1부터 다시 시작하므로 번호 기억도 비운다.
  reset(newSession = false) {
    this.generation++;
    this.gate.clear();
    for (const controller of this.running.values()) controller.abort();
    this.running.clear();
    if (newSession) this.seen.clear();
  }

  // 세션이 끝났다. 붙잡은 요청은 `session_closed`로 끝내고, 실행 중인 요청은 멈춘다(호스트는 닫기 메시지로 남은 요청을 모두 실패로 본다).
  end() {
    if (this.ended) return;
    this.ended = true;
    for (const request of this.gate.clear()) this.fail(request.id, 'session_closed', 'The session has ended');
    for (const controller of this.running.values()) controller.abort();
    this.running.clear();
  }
}

function describe(error: unknown, aborted: boolean): ErrorBody {
  if (error instanceof AgentError) {
    const code: ErrorCode = KNOWN_ERRORS.has(error.code) ? (error.code as ErrorCode) : 'internal';
    return { code, message: error.message.slice(0, 4000) };
  }
  if (aborted) return { code: 'cancelled', message: 'The request was cancelled' };
  return { code: 'internal', message: 'The sandbox could not complete the request' };
}
