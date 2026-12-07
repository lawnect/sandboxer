import assert from 'node:assert/strict';
import { test } from 'node:test';
import { AgentClient } from '../src/agent/client.ts';
import { AgentConnection, AgentError, type Transport } from '../src/agent/connection.ts';
import { CHUNK_BYTES, FrameDecoder, MAX_FRAME_BYTES, encodeFrame, fromBase64, toBase64 } from '../src/agent/frame.ts';

const text = (bytes: Uint8Array) => new TextDecoder().decode(bytes);

test('프레임은 한 바이트씩 끊겨 와도 경계가 맞다', () => {
  const messages = [{ t: 'req', id: 1, op: 'x' }, { t: 'res', id: 1, ok: true, result: { 글: '한글' } }, { big: 'x'.repeat(100_000) }];
  const wire = messages.flatMap((message) => [...encodeFrame(message)]);
  const decoder = new FrameDecoder();
  const out: unknown[] = [];
  for (const byte of wire) out.push(...decoder.push(Uint8Array.of(byte)));
  assert.deepEqual(out, messages);
  assert.equal(decoder.pending, 0);
});

test('프레임 여러 개가 한 조각으로 와도 모두 나온다', () => {
  const joined = new Uint8Array([...encodeFrame({ a: 1 }), ...encodeFrame({ b: 2 }), ...encodeFrame({ c: 3 }).subarray(0, 3)]);
  const decoder = new FrameDecoder();
  assert.deepEqual(decoder.push(joined), [{ a: 1 }, { b: 2 }]);
  assert.equal(decoder.pending, 3);
});

test('상한을 넘거나 빈 프레임, 깨진 JSON은 거절한다', () => {
  const header = (length: number) => { const h = new Uint8Array(4); new DataView(h.buffer).setUint32(0, length); return h; };
  assert.throws(() => new FrameDecoder().push(header(MAX_FRAME_BYTES + 1)), RangeError);
  assert.throws(() => new FrameDecoder().push(header(0)), RangeError);
  assert.throws(() => new FrameDecoder().push(new Uint8Array([...header(3), ...new TextEncoder().encode('{x}')])));
  assert.throws(() => encodeFrame({ data: 'x'.repeat(MAX_FRAME_BYTES) }), RangeError);
});

test('base64는 모든 바이트를 되돌린다', () => {
  const bytes = new Uint8Array(70_000).map((_, i) => (i * 31) & 0xff);
  assert.deepEqual(fromBase64(toBase64(bytes)), bytes);
  assert.equal(toBase64(new Uint8Array(0)), '');
});

// 시험용 가짜 데몬: 클라이언트가 쓴 프레임을 받아 handler에 넘기고, 보낼 프레임을 stdout으로 내보낸다.
function fakeDaemon(handler: (daemon: Daemon, message: any) => void, options: { version?: number; sendHello?: boolean } = {}) {
  const outController: { current?: ReadableStreamDefaultController<Uint8Array> } = {};
  const errController: { current?: ReadableStreamDefaultController<Uint8Array> } = {};
  const stdout = new ReadableStream<Uint8Array>({ start(c) { outController.current = c; } });
  const stderr = new ReadableStream<Uint8Array>({ start(c) { errController.current = c; } });
  const decoder = new FrameDecoder();
  const received: any[] = [];
  let ended!: (v: unknown) => void;
  const endedPromise = new Promise((resolve) => { ended = resolve; });
  let alive = true;
  const daemon: Daemon = {
    received,
    send: (message) => { if (alive) outController.current!.enqueue(encodeFrame(message)); },
    log: (line) => { if (alive) errController.current!.enqueue(new TextEncoder().encode(line + '\n')); },
    exit: () => { if (!alive) return; alive = false; try { outController.current!.close(); errController.current!.close(); } catch { /* 이미 닫힘 */ } ended({ type: 'exit', code: 1 }); },
    transport: undefined as unknown as Transport,
  };
  const stdin = new WritableStream<Uint8Array | string>({
    write(chunk) {
      const bytes = typeof chunk === 'string' ? new TextEncoder().encode(chunk) : chunk;
      for (const message of decoder.push(bytes)) { received.push(message); handler(daemon, message); }
    },
    close() { daemon.exit(); },
  });
  daemon.transport = { stdin, stdout, stderr, ended: endedPromise, kill: () => daemon.exit() };
  if (options.sendHello !== false) daemon.send({ t: 'hello', version: options.version ?? 1, agent: 'test', ops: ['echo'], limits: {} });
  return daemon;
}
type Daemon = { received: any[]; send(m: object): void; log(line: string): void; exit(): void; transport: Transport };

test('요청과 응답, 진행 이벤트, 오류 코드가 맞게 전달된다', async () => {
  const daemon = fakeDaemon((d, m) => {
    if (m.t !== 'req') return;
    if (m.op === 'echo') {
      d.send({ t: 'evt', id: m.id, name: 'tick', data: { n: 1 } });
      d.send({ t: 'evt', id: m.id, name: 'tick', data: { n: 2 } });
      d.send({ t: 'res', id: m.id, ok: true, result: { echoed: m.args } });
    } else d.send({ t: 'res', id: m.id, ok: false, error: { code: 'not_found', message: 'open /x: no such file' } });
  });
  const connection = await AgentConnection.open(daemon.transport);
  const events: number[] = [];
  const result = await connection.request('echo', { 값: '한글' }, { onEvent: (name, data) => events.push(data.n) });
  assert.deepEqual(result, { echoed: { 값: '한글' } });
  assert.deepEqual(events, [1, 2]);
  await assert.rejects(connection.request('files.read', { path: '/x' }), (error: unknown) => error instanceof AgentError && error.code === 'not_found' && /no such file/.test(error.message));
  connection.close();
});

test('판 번호가 다르면 연결을 열지 않는다', async () => {
  const daemon = fakeDaemon(() => {}, { version: 2 });
  await assert.rejects(AgentConnection.open(daemon.transport), (error: unknown) => error instanceof AgentError && error.code === 'protocol');
});

test('hello가 오지 않으면 시간 초과로 끝난다', async () => {
  const daemon = fakeDaemon(() => {}, { sendHello: false });
  await assert.rejects(AgentConnection.open(daemon.transport, { helloTimeoutMs: 50 }), (error: unknown) => error instanceof AgentError && error.code === 'timeout');
});

test('데몬이 죽으면 진행 중이던 요청은 exited 오류로 끝나고 stderr 끝줄이 남는다', async () => {
  const daemon = fakeDaemon(() => {});
  const logs: string[] = [];
  const connection = await AgentConnection.open(daemon.transport, { onLog: (line) => logs.push(line) });
  const pending = connection.request('never', {});
  const second = connection.request('never', {});
  daemon.log('line one');
  daemon.log('ERROR something broke');
  await new Promise((resolve) => setTimeout(resolve, 20));
  daemon.exit();
  for (const request of [pending, second]) await assert.rejects(request, (error: unknown) => error instanceof AgentError && error.code === 'exited');
  const closed = await connection.closed;
  assert.deepEqual(closed.stderrTail, ['line one', 'ERROR something broke']);
  assert.deepEqual(logs, ['line one', 'ERROR something broke']);
  assert.equal(connection.alive, false);
  await assert.rejects(connection.request('after', {}), (error: unknown) => error instanceof AgentError && error.code === 'exited');
});

test('입력은 받은 크레딧만큼만 나가고 크레딧이 오면 이어진다', async () => {
  const daemon = fakeDaemon((d, m) => {
    if (m.t === 'req') d.send({ t: 'evt', id: m.id, name: 'credit', data: { bytes: CHUNK_BYTES } });
  });
  const connection = await AgentConnection.open(daemon.transport);
  const payload = new Uint8Array(CHUNK_BYTES * 3).map((_, i) => i & 0xff);
  const done = connection.request('write', {}, { input: payload });
  const sentBytes = () => daemon.received.filter((m) => m.t === 'in' && m.data).reduce((n, m) => n + fromBase64(m.data).length, 0);
  await new Promise((resolve) => setTimeout(resolve, 50));
  assert.equal(sentBytes(), CHUNK_BYTES, '첫 크레딧만큼만 보낸다');
  const id = daemon.received.find((m) => m.t === 'req').id;
  daemon.send({ t: 'evt', id, name: 'credit', data: { bytes: CHUNK_BYTES * 2 } });
  await new Promise((resolve) => setTimeout(resolve, 50));
  assert.equal(sentBytes(), CHUNK_BYTES * 3);
  assert.ok(daemon.received.some((m) => m.t === 'in' && m.eof === true), '다 보내면 끝을 알린다');
  const data = daemon.received.filter((m) => m.t === 'in' && m.data).map((m) => fromBase64(m.data));
  assert.deepEqual(new Uint8Array(data.flatMap((part) => [...part])), payload);
  daemon.send({ t: 'res', id, ok: true, result: {} });
  await done;
  connection.close();
});

test('스트림 입력이 실패하면 취소를 보내고 요청은 오류로 끝난다', async () => {
  const daemon = fakeDaemon((d, m) => { if (m.t === 'req') d.send({ t: 'evt', id: m.id, name: 'credit', data: { bytes: 1 << 20 } }); });
  const connection = await AgentConnection.open(daemon.transport);
  let pulls = 0;
  const input = new ReadableStream<Uint8Array>({
    pull(controller) { if (pulls++ === 0) controller.enqueue(new Uint8Array(10)); else controller.error(new Error('disk gone')); },
  });
  await assert.rejects(connection.request('write', {}, { input }), (error: unknown) => error instanceof AgentError && /disk gone/.test(error.message));
  await new Promise((resolve) => setTimeout(resolve, 20));
  assert.ok(daemon.received.some((m) => m.t === 'cancel'), '데몬에게 취소를 알린다');
  connection.close();
});

test('중단 신호는 cancel 프레임을 보낸다', async () => {
  const daemon = fakeDaemon((d, m) => {
    if (m.t === 'cancel') d.send({ t: 'res', id: m.id, ok: false, error: { code: 'cancelled', message: 'request cancelled' } });
  });
  const connection = await AgentConnection.open(daemon.transport);
  const controller = new AbortController();
  const pending = connection.request('slow', {}, { signal: controller.signal });
  controller.abort();
  await assert.rejects(pending, (error: unknown) => error instanceof AgentError && error.code === 'cancelled');
  connection.close();
});

test('클라이언트는 데몬이 죽으면 다시 띄우고 연결 때마다 연결 훅을 부른다', async () => {
  const daemons: Daemon[] = [];
  const spawn = async () => {
    const daemon = fakeDaemon((d, m) => { if (m.t === 'req') d.send({ t: 'res', id: m.id, ok: true, result: { n: daemons.length } }); });
    daemons.push(daemon);
    return daemon.transport;
  };
  const connects: number[] = [];
  const exits: boolean[] = [];
  const client = new AgentClient(spawn, {
    onConnect: async () => { connects.push(daemons.length); },
    onExit: ({ willRestart }) => { exits.push(willRestart); },
  });
  assert.deepEqual(await client.request('x'), { n: 1 });
  const inFlight = client.request('never-answered-because-exits');
  daemons[0].exit();
  await assert.rejects(inFlight, (error: unknown) => error instanceof AgentError && error.code === 'exited');
  // 죽은 뒤 다음 요청이 새 데몬을 띄운다. 죽은 요청을 다시 보내지는 않는다.
  assert.deepEqual(await client.request('x'), { n: 2 });
  assert.deepEqual(connects, [1, 2]);
  assert.deepEqual(exits, [true]);
  assert.equal(daemons.length, 2);
  client.close();
  await assert.rejects(client.request('x'), (error: unknown) => error instanceof AgentError && error.code === 'exited');
});

test('restartDelayMs를 주면 요청이 없어도 다시 띄운다', async () => {
  const daemons: Daemon[] = [];
  const connects: number[] = [];
  const client = new AgentClient(async () => { const d = fakeDaemon(() => {}); daemons.push(d); return d.transport; }, {
    restartDelayMs: 10,
    onConnect: async () => { connects.push(daemons.length); },
  });
  await client.start();
  daemons[0].exit();
  for (let i = 0; i < 100 && daemons.length < 2; i++) await new Promise((resolve) => setTimeout(resolve, 10));
  assert.equal(daemons.length, 2);
  await new Promise((resolve) => setTimeout(resolve, 20));
  assert.deepEqual(connects, [1, 2]);
  client.close();
});

test('데몬이 계속 죽으면 정해진 횟수 뒤에는 더 띄우지 않고 이유를 알린다', async () => {
  let spawns = 0;
  const logs: string[] = [];
  const client = new AgentClient(async () => { spawns++; const d = fakeDaemon(() => {}); setTimeout(() => d.exit(), 5); return d.transport; }, {
    maxRestarts: 2, restartWindowMs: 60_000, log: (_level, message) => logs.push(message),
  });
  let failure: unknown;
  for (let i = 0; i < 10 && !failure; i++) {
    try { await client.request('x'); } catch (error) { failure = error; }
    await new Promise((resolve) => setTimeout(resolve, 20));
  }
  for (let i = 0; i < 10; i++) {
    try { await client.request('x'); } catch (error) { failure = error; }
  }
  assert.ok(failure instanceof AgentError && /keeps stopping/.test(failure.message), String(failure));
  assert.ok(spawns <= 4, 'spawns=' + spawns);
  assert.ok(logs.some((line) => /keeps stopping/.test(line)));
  client.close();
});

test('exec 도우미는 stdout 이벤트를 모아 결과와 함께 돌려준다', async () => {
  const daemon = fakeDaemon((d, m) => {
    if (m.t !== 'req' || m.op !== 'exec.start') return;
    d.send({ t: 'evt', id: m.id, name: 'started', data: { pid: 7 } });
    d.send({ t: 'evt', id: m.id, name: 'stdout', data: { data: toBase64(new TextEncoder().encode('hel')) } });
    d.send({ t: 'evt', id: m.id, name: 'stdout', data: { data: toBase64(new TextEncoder().encode('lo 한글')) } });
    d.send({ t: 'evt', id: m.id, name: 'stderr', data: { data: toBase64(new TextEncoder().encode('warn')) } });
    d.send({ t: 'res', id: m.id, ok: true, result: { pid: 7, exitCode: 0, signal: null, timedOut: false, truncated: false, killed: false, durationMs: 3, stdoutBytes: 9, stderrBytes: 4 } });
  });
  const client = new AgentClient(async () => daemon.transport);
  const result = await client.run({ shell: 'echo hello' });
  assert.equal(text(result.stdout), 'hello 한글');
  assert.equal(text(result.stderr), 'warn');
  assert.equal(result.exitCode, 0);
  assert.deepEqual(daemon.received.find((m) => m.op === 'exec.start').args, { shell: 'echo hello' });
  client.close();
});
