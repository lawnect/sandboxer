import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { Request } from '../../protocol/host.v1.ts';
import { AgentError } from '../src/agent/connection.ts';
import { Bridge, type AgentLike, type BridgeOutput } from '../src/host/bridge.ts';
import { RequestGate } from '../src/host/gate.ts';

const req = (id: number, op: Request['op'] = 'exec.start', extra: Partial<Request> = {}): Request => ({ t: 'request', id, op, args: {}, ...extra });

test('requests start at once while the agent is in control', () => {
  const started: number[] = [];
  const gate = new RequestGate<Request>((r) => started.push(r.id));
  assert.equal(gate.submit(req(1)), 'started');
  assert.deepEqual(started, [1]);
});

test('requests wait while the user is in control and start in arrival order when control returns', () => {
  const started: number[] = [];
  const changes: string[] = [];
  const gate = new RequestGate<Request>((r) => started.push(r.id), (s) => changes.push(s.control + ':' + s.held));
  assert.equal(gate.setControl('user'), true);
  assert.equal(gate.setControl('user'), false);
  for (const id of [5, 3, 9]) assert.equal(gate.submit(req(id, 'browser.screenshot')), 'held');
  assert.deepEqual(started, []);
  assert.equal(gate.heldCount, 3);
  gate.setControl('agent');
  assert.deepEqual(started, [5, 3, 9]);
  assert.equal(gate.heldCount, 0);
  assert.deepEqual(changes, ['user:0', 'user:1', 'user:2', 'user:3', 'agent:0']);
});

test('a held request can be cancelled, and cancelling a started or unknown one does nothing here', () => {
  const started: number[] = [];
  const gate = new RequestGate<Request>((r) => started.push(r.id));
  gate.submit(req(1));
  gate.setControl('user');
  gate.submit(req(2));
  gate.submit(req(3));
  assert.equal(gate.cancel(1), undefined);
  assert.equal(gate.cancel(99), undefined);
  assert.equal(gate.cancel(2)?.id, 2);
  gate.setControl('agent');
  assert.deepEqual(started, [1, 3]);
});

test('a request that arrives while the held ones are released starts after them', () => {
  const started: number[] = [];
  let gate!: RequestGate<Request>;
  gate = new RequestGate<Request>((r) => { started.push(r.id); if (r.id === 1) gate.submit(req(10)); });
  gate.setControl('user');
  gate.submit(req(1));
  gate.submit(req(2));
  gate.setControl('agent');
  assert.deepEqual(started, [1, 2, 10]);
});

test('if the user takes control again while held requests are being released, the rest stay held', () => {
  const started: number[] = [];
  let gate!: RequestGate<Request>;
  gate = new RequestGate<Request>((r) => { started.push(r.id); if (r.id === 1) gate.setControl('user'); });
  gate.setControl('user');
  for (const id of [1, 2, 3]) gate.submit(req(id));
  gate.setControl('agent');
  assert.deepEqual(started, [1]);
  assert.equal(gate.heldCount, 2);
  assert.equal(gate.control, 'user');
  gate.setControl('agent');
  assert.deepEqual(started, [1, 2, 3]);
});

test('clear returns what was held', () => {
  const gate = new RequestGate<Request>(() => {});
  gate.setControl('user');
  gate.submit(req(1));
  gate.submit(req(2));
  assert.deepEqual(gate.clear().map((r) => r.id), [1, 2]);
  assert.equal(gate.heldCount, 0);
});

function harness(agent: AgentLike) {
  const events: string[] = [];
  const results = new Map<number, unknown>();
  const out: BridgeOutput = {
    progress: (id, name) => events.push('progress:' + id + ':' + name),
    result: (id, outcome) => { events.push('result:' + id); results.set(id, outcome); },
    changed: () => {},
    log: (_level, message, fields) => events.push('log:' + message + ':' + JSON.stringify(fields ?? {})),
  };
  return { bridge: new Bridge(out), events, results };
}

test('the bridge refuses operations the host protocol does not allow and requests before the guest is ready', () => {
  const { bridge, results } = harness({ request: async () => ({}) });
  bridge.receive(req(1));
  assert.deepEqual(results.get(1), { ok: false, error: { code: 'not_ready', message: 'The sandbox is still starting' } });
  bridge.attach({ request: async () => ({}) });
  bridge.receive({ t: 'request', id: 2, op: 'clipboard.read' as never, args: {} });
  assert.equal((results.get(2) as { error: { code: string } }).error.code, 'unknown_op');
  // 같은 id는 두 번 받지 않는다.
  bridge.receive(req(2));
  assert.equal([...results.keys()].filter((id) => id === 2).length, 1);
});

test('the bridge holds requests while the user has control, then runs them in order and relays progress and results', async () => {
  const order: string[] = [];
  const agent: AgentLike = {
    async request(op, args, options) {
      order.push(op + ':' + JSON.stringify(args));
      options?.onEvent?.('stdout', { data: 'aGk=' });
      return op === 'files.write' ? { bytes: options?.input?.length ?? 0, size: 0 } : { ok: 1 };
    },
  };
  const { bridge, events, results } = harness(agent);
  bridge.attach(agent);
  bridge.gate.setControl('user');
  bridge.receive(req(1, 'browser.screenshot'));
  bridge.receive(req(2, 'browser.read'));
  bridge.receive(req(3, 'files.write', { args: { path: '/x' }, input: 'aGk=' }));
  await new Promise((resolve) => setTimeout(resolve, 20));
  assert.deepEqual(order, []);
  assert.equal(results.size, 0);
  bridge.gate.setControl('agent');
  await new Promise((resolve) => setTimeout(resolve, 20));
  assert.deepEqual(order, ['browser.screenshot:{}', 'browser.read:{}', 'files.write:{"path":"/x"}']);
  assert.deepEqual(events.filter((e) => e.startsWith('log:host request started')).map((e) => JSON.parse(e.split(':').slice(2).join(':')).id), [1, 2, 3]);
  assert.deepEqual(results.get(3), { ok: true, result: { bytes: 2, size: 0 } });
  assert.ok(events.includes('progress:1:stdout'));
});

test('cancel removes a held request and aborts a running one', async () => {
  let aborted = false;
  const agent: AgentLike = {
    request: (_op, _args, options) => new Promise((_resolve, reject) => {
      options?.signal?.addEventListener('abort', () => { aborted = true; reject(new AgentError('cancelled', 'cancelled')); });
    }),
  };
  const { bridge, results } = harness(agent);
  bridge.attach(agent);
  bridge.receive(req(1));
  bridge.gate.setControl('user');
  bridge.receive(req(2));
  bridge.cancel(2);
  assert.equal((results.get(2) as { error: { code: string } }).error.code, 'cancelled');
  bridge.cancel(1);
  await new Promise((resolve) => setTimeout(resolve, 10));
  assert.equal(aborted, true);
  assert.equal((results.get(1) as { error: { code: string } }).error.code, 'cancelled');
});

test('a lost connection drops held requests and stops running ones without sending results; ending fails what remains', async () => {
  const agent: AgentLike = { request: (_o, _a, options) => new Promise((_r, reject) => options?.signal?.addEventListener('abort', () => reject(new AgentError('cancelled', 'x')))) };
  const { bridge, results } = harness(agent);
  bridge.attach(agent);
  bridge.receive(req(1));
  bridge.gate.setControl('user');
  bridge.receive(req(2));
  bridge.reset();
  await new Promise((resolve) => setTimeout(resolve, 10));
  assert.equal(results.size, 0);
  assert.equal(bridge.gate.heldCount, 0);
  bridge.gate.setControl('user');
  bridge.receive(req(3));
  bridge.end();
  assert.equal((results.get(3) as { error: { code: string } }).error.code, 'session_closed');
  bridge.receive(req(4));
  assert.equal((results.get(4) as { error: { code: string } }).error.code, 'session_closed');
});

test('unexpected agent failures become internal errors without leaking details', async () => {
  const agent: AgentLike = { request: async () => { throw new TypeError('secret path /home/x'); } };
  const { bridge, results } = harness(agent);
  bridge.attach(agent);
  bridge.receive(req(1));
  await new Promise((resolve) => setTimeout(resolve, 10));
  assert.deepEqual(results.get(1), { ok: false, error: { code: 'internal', message: 'The sandbox could not complete the request' } });
});

test('a new host session restarts request numbering, and late results of the old session are not sent', async () => {
  let finishOld!: (value: object) => void;
  const calls: number[] = [];
  const agent: AgentLike = {
    request: (_op, _args, options) => {
      calls.push(calls.length);
      if (calls.length === 1) return new Promise((resolve) => { finishOld = resolve; options?.signal?.addEventListener('abort', () => resolve({ late: true })); });
      return Promise.resolve({ fresh: true });
    },
  };
  const { bridge, results } = harness(agent);
  bridge.attach(agent);
  bridge.receive(req(1));
  bridge.reset(true);
  bridge.receive(req(1));
  await new Promise((resolve) => setTimeout(resolve, 10));
  finishOld({ late: true });
  await new Promise((resolve) => setTimeout(resolve, 10));
  assert.deepEqual(results.get(1), { ok: true, result: { fresh: true } });
  assert.equal(results.size, 1);
});
