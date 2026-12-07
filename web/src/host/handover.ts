// (호스트, subject)마다 창 하나만 샌드박스를 쥐게 하는 Web Lock과, 두 번째 실행을 첫 창에 넘기는 BroadcastChannel.
//
// ## 목적
//   - 같은 사용자의 두 번째 실행은 새 샌드박스를 띄우지 않는다. 이미 도는 창이 새 세션을 가져가고 새 창은 닫힌다.
//   - 도는 창이 답하지 않으면(멈춤·정지) 몇 초 뒤 새 창이 잠금을 빼앗아(steal) 이어 간다.
//
// ## 파이프라인
//   welcome 뒤 → [acquire] 잠금 시도(ifAvailable)
//     비어 있음 → 이 창이 쥐고 `holder`로서 채널을 듣는다(adopt 요청을 받으면 소켓을 바꾼다)
//     쥐고 있는 창이 있음 → 채널로 adopt{resumeToken} → adopted(넘김 성공, 이 창은 닫음) | declined·무응답(steal)
//
// ## 불변식
//   - 잠금 이름과 채널 이름은 (호스트 id, subject)의 해시다. 다른 사용자·다른 호스트의 창은 서로 닿지 않는다.
//     이 해시는 디스크 데이터베이스 이름과 디스크 잠금 이름에 쓰는 것과 같은 함수(`storage/names.ts`의 `pairHash`)로 만든다.
//   - 잠금은 세션이 끝날 때까지 쥔다(콜백이 끝나지 않는다). 빼앗기면 쥐고 있던 창이 `stolen`으로 알아채 샌드박스를 멈춘다.
//   - resumeToken은 같은 출처 채널로만 오간다.
//   - 오래된 넘김 요청(보낸 지 `ADOPT_MAX_AGE_MS`가 지난 것)은 받지 않는다. 멈춰 있던 창이 깨어나 쌓인 요청을 처리할 때쯤이면 새 창은 이미 잠금을 빼앗고
//     자기 세션으로 돌고 있으므로, 그 세션을 다시 가져가면 안 된다.
import { pairHash } from '../storage/names.ts';

export type Handover =
  | { kind: 'acquired'; holder: Holder }
  | { kind: 'adopted' }
  | { kind: 'stolen'; holder: Holder };

export type Holder = {
  // 쥐고 있는 동안 adopt 요청을 처리한다. 처리기는 가져오기에 성공했는지 돌려준다.
  serve(onAdopt: (resumeToken: string) => Promise<boolean>): void;
  // 이 창이 빼앗겼을 때 불린다.
  onStolen(callback: () => void): void;
  release(): void;
};

type Wire =
  | { t: 'adopt'; nonce: string; resumeToken: string; at: number }
  | { t: 'adopted'; nonce: string }
  | { t: 'declined'; nonce: string };

const ANSWER_TIMEOUT_MS = 4000;
// 이보다 오래된 넘김 요청은 이미 새 창이 포기하고 빼앗았을 수 있다(응답 기한보다 짧게 잡는다).
export const ADOPT_MAX_AGE_MS = 3000;

export type LockApi = Pick<LockManager, 'request'>;

export type AcquireOptions = {
  answerTimeoutMs?: number;
  locks?: LockApi;
  channel?: (name: string) => BroadcastChannel;
  log?: (level: 'warn', message: string) => void;
};

// 잠금을 얻는다. 쥐고 있는 창이 있으면 새 세션을 넘기고, 답이 없으면 빼앗는다.
export async function acquire(hostId: string, subject: string, resumeToken: string, options: AcquireOptions = {}): Promise<Handover> {
  const name = await pairHash(hostId, subject);
  const locks = options.locks ?? navigator.locks;
  const open = options.channel ?? ((n: string) => new BroadcastChannel(n));
  const direct = await take(locks, 'sandboxer:' + name, { ifAvailable: true });
  if (direct) return { kind: 'acquired', holder: holder(name, direct, open) };

  // 쥐고 있는 창에 넘긴다.
  const channel = open('sandboxer-handover:' + name);
  const nonce = crypto.randomUUID();
  const answer = await new Promise<'adopted' | 'declined' | 'silent'>((resolve) => {
    const timer = setTimeout(() => finish('silent'), options.answerTimeoutMs ?? ANSWER_TIMEOUT_MS);
    const finish = (value: 'adopted' | 'declined' | 'silent') => { clearTimeout(timer); channel.onmessage = null; resolve(value); };
    channel.onmessage = (event: MessageEvent<Wire>) => {
      const m = event.data;
      if (m && m.nonce === nonce && (m.t === 'adopted' || m.t === 'declined')) finish(m.t);
    };
    channel.postMessage({ t: 'adopt', nonce, resumeToken, at: Date.now() } satisfies Wire);
  });
  channel.close();
  if (answer === 'adopted') return { kind: 'adopted' };
  options.log?.('warn', answer === 'declined' ? 'the open window declined the new session; taking the lock over' : 'the open window did not answer; taking the lock over');
  const stolen = await take(locks, 'sandboxer:' + name, { steal: true });
  if (!stolen) throw new Error('The lock could not be taken over');
  return { kind: 'stolen', holder: holder(name, stolen, open) };
}

type Taken = { release(): void; lost: Promise<void> };

// 잠금을 얻어 해제 함수와 '빼앗김' 약속을 돌려준다. 못 얻으면(ifAvailable) null.
function take(locks: LockApi, name: string, options: { ifAvailable: true } | { steal: true }): Promise<Taken | null> {
  return new Promise((resolve, reject) => {
    let release!: () => void;
    const held = new Promise<void>((done) => { release = done; });
    let lostCallback!: () => void;
    const lost = new Promise<void>((done) => { lostCallback = done; });
    locks.request(name, { mode: 'exclusive', ...options }, (lock) => {
      if (!lock) { resolve(null); return; }
      resolve({ release, lost });
      return held;
    }).catch((error: unknown) => {
      // 잠금을 쥔 채 빼앗기면 쥔 쪽의 request 약속이 AbortError로 거절된다.
      if (error instanceof DOMException && error.name === 'AbortError') { lostCallback(); return; }
      reject(error);
    });
  });
}

function holder(name: string, taken: Taken, open: (name: string) => BroadcastChannel): Holder {
  let channel: BroadcastChannel | undefined;
  return {
    serve(onAdopt) {
      channel?.close();
      const c = open('sandboxer-handover:' + name);
      channel = c;
      c.onmessage = async (event: MessageEvent<Wire>) => {
        const m = event.data;
        if (!m || m.t !== 'adopt' || typeof m.nonce !== 'string' || typeof m.resumeToken !== 'string' || typeof m.at !== 'number') return;
        let ok = false;
        const age = Date.now() - m.at;
        if (age >= 0 && age <= ADOPT_MAX_AGE_MS) {
          try { ok = await onAdopt(m.resumeToken); } catch { ok = false; }
        }
        try {
          if (channel === c) c.postMessage((ok ? { t: 'adopted', nonce: m.nonce } : { t: 'declined', nonce: m.nonce }) satisfies Wire);
        } catch { /* 채널이 이미 닫혔다. */ }
      };
    },
    onStolen(callback) { void taken.lost.then(callback); },
    release() {
      channel?.close();
      channel = undefined;
      taken.release();
    },
  };
}
