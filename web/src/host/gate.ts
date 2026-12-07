// 이용자가 제어하는 동안 에이전트 요청을 붙잡아 두는 대기열.
//
// ## 목적
//   - 이용자의 제어는 실제여야 한다. 제어가 이용자에게 있는 동안 도착한 요청은 화면 찍기·읽기를 포함해 하나도 게스트에 닿지 않는다.
//   - 이용자가 AI에게 돌려주면 붙잡아 둔 요청을 도착한 순서대로 시작한다.
//
// ## 불변식
//   - 제어가 `agent`이고 대기열이 비어 있을 때 도착한 요청은 곧바로 시작하고, 아니면 대기열 뒤에 들어간다.
//   - 대기열은 도착 순서(FIFO)다. 돌려주는 순간 앞에서부터 하나씩 시작하며, 시작할 때마다 제어를 다시 본다(시작 중 이용자가 다시 입력하면 나머지는 계속 붙잡는다).
//   - 이용자가 제어하기 전에 이미 시작한 요청은 멈추지 않는다. 막는 대상은 새로 도착하는 요청이다.
//   - 취소는 대기 중인 요청을 대기열에서 빼고 알려 준다. 이미 시작한 요청의 취소는 시작한 쪽(브리지)이 맡는다.
import type { Control } from '../../../protocol/host.v1.ts';

export class RequestGate<T extends { id: number }> {
  private current: Control = 'agent';
  private held: T[] = [];
  private start: (request: T) => void;
  private changed: (state: { control: Control; held: number }) => void;

  constructor(start: (request: T) => void, changed: (state: { control: Control; held: number }) => void = () => {}) {
    this.start = start;
    this.changed = changed;
  }

  get control(): Control { return this.current; }
  get heldCount(): number { return this.held.length; }

  // 요청 하나를 받는다. 곧바로 시작했으면 'started', 붙잡았으면 'held'.
  submit(request: T): 'started' | 'held' {
    if (this.current === 'agent' && this.held.length === 0) {
      this.start(request);
      return 'started';
    }
    // 이용자가 제어하거나, 앞서 붙잡은 요청이 아직 풀리는 중이면 뒤에 선다(새 요청이 앞질러 가지 않는다).
    this.held.push(request);
    this.changed({ control: this.current, held: this.held.length });
    return 'held';
  }

  // 대기 중인 요청을 뺀다. 대기열에 없으면(이미 시작했거나 모르는 id) false.
  cancel(id: number): T | undefined {
    const at = this.held.findIndex((r) => r.id === id);
    if (at < 0) return undefined;
    const [request] = this.held.splice(at, 1);
    this.changed({ control: this.current, held: this.held.length });
    return request;
  }

  // 제어를 바꾼다. 바뀌었으면 true. `agent`로 돌아오면 붙잡아 둔 요청을 도착 순서대로 시작한다.
  setControl(next: Control): boolean {
    if (next === this.current) return false;
    this.current = next;
    while (this.current === 'agent' && this.held.length > 0) this.start(this.held.shift()!);
    this.changed({ control: this.current, held: this.held.length });
    return true;
  }

  // 세션이 끝날 때 대기열을 비우고 비운 요청을 돌려준다.
  clear(): T[] {
    const batch = this.held.splice(0);
    this.changed({ control: this.current, held: 0 });
    return batch;
  }
}
