// 게스트 에이전트 데몬과의 연결 하나. 요청 id, 응답, 진행 이벤트, 입력 크레딧을 맡는다.
import { CHUNK_BYTES, FrameDecoder, PROTOCOL_VERSION, encodeFrame, toBase64 } from './frame.ts';

// 데몬이 보내는 오류 코드. protocol/guest-agent.v1.schema.json의 errorCode와 같다. `exited`는 연결이 끝나 클라이언트가 만든 것이다.
export type ErrorCode =
  | 'bad_request' | 'unknown_op' | 'busy' | 'not_found' | 'permission_denied' | 'exists' | 'is_directory' | 'not_directory'
  | 'invalid_path' | 'too_large' | 'io_error' | 'timeout' | 'cancelled' | 'protocol' | 'exec_failed'
  | 'browser_unavailable' | 'browser_error' | 'not_allowed' | 'stale_ref' | 'not_visible' | 'internal' | 'exited';

export class AgentError extends Error {
  readonly code: ErrorCode;
  constructor(code: ErrorCode, message: string) {
    super(message);
    this.name = 'AgentError';
    this.code = code;
  }
}

export type Hello = {
  version: number;
  agent: string;
  ops: string[];
  limits: Record<string, number>;
};

// `sandboxer-guest agent`를 root로 띄운 프로세스의 파이프. SDK의 `Subprocess`와 같은 모양이다.
export type Transport = {
  stdin: WritableStream<Uint8Array | string>;
  stdout: ReadableStream<Uint8Array>;
  stderr: ReadableStream<Uint8Array>;
  ended: Promise<unknown>;
  kill(signal?: string): void;
};

export type EventHandler = (name: string, data: any) => void;

export type RequestOptions = {
  signal?: AbortSignal;
  onEvent?: EventHandler;
  // 스트림 입력(exec stdin, 파일 쓰기 등). 크레딧 창 안에서 조각으로 보낸다.
  input?: Uint8Array | string | ReadableStream<Uint8Array>;
};

type Pending = {
  resolve(value: any): void;
  reject(error: unknown): void;
  onEvent?: EventHandler;
  credit: number;
  creditWaiters: (() => void)[];
};

export class AgentConnection {
  readonly hello: Hello;
  // 연결이 끝나면(정상·비정상 모두) 마지막 stderr 줄과 함께 이행한다.
  readonly closed: Promise<{ reason: string; stderrTail: string[] }>;
  private nextId = 1;
  private pending = new Map<number, Pending>();
  private writer: WritableStreamDefaultWriter<Uint8Array | string>;
  private writeChain: Promise<void> = Promise.resolve();
  private isClosed = false;
  private stderrTail: string[] = [];
  private finish!: (v: { reason: string; stderrTail: string[] }) => void;

  private transport: Transport;
  private onLog: (line: string) => void;

  private constructor(transport: Transport, hello: Hello, onLog: (line: string) => void, writer: WritableStreamDefaultWriter<Uint8Array | string>) {
    this.transport = transport;
    this.onLog = onLog;
    this.hello = hello;
    this.writer = writer;
    this.closed = new Promise((resolve) => { this.finish = resolve; });
  }

  // 전송을 받아 hello를 기다린다. 판 번호가 다르면 연결을 닫고 던진다.
  static async open(transport: Transport, options: { onLog?: (line: string) => void; helloTimeoutMs?: number } = {}): Promise<AgentConnection> {
    const onLog = options.onLog ?? (() => {});
    const reader = transport.stdout.getReader();
    const decoder = new FrameDecoder();
    const queued: any[] = [];
    let hello: Hello | undefined;
    const timeout = options.helloTimeoutMs ?? 30_000;
    // 타이머는 hello를 기다리는 동안 하나만 둔다. 끝나면 반드시 지워 페이지(과 Node)가 붙잡히지 않게 한다.
    let timer: ReturnType<typeof setTimeout> | undefined;
    const expired = new Promise<never>((_, reject) => {
      timer = setTimeout(() => reject(new AgentError('timeout', 'The guest agent did not send hello within ' + timeout + ' ms')), timeout);
    });
    expired.catch(() => {});
    try {
      while (!hello) {
        const read = await Promise.race([reader.read(), expired]);
        if (read.done) throw new AgentError('exited', 'The guest agent exited before hello');
        for (const message of decoder.push(read.value)) {
          if (!hello && (message as any)?.t === 'hello') hello = message as Hello;
          else queued.push(message);
        }
      }
    } catch (error) {
      transport.kill();
      reader.cancel().catch(() => {});
      throw error;
    } finally {
      clearTimeout(timer);
    }
    if (hello.version !== PROTOCOL_VERSION) {
      transport.kill();
      reader.cancel().catch(() => {});
      throw new AgentError('protocol', 'Guest agent speaks protocol ' + hello.version + ', this page speaks ' + PROTOCOL_VERSION);
    }
    const connection = new AgentConnection(transport, hello, onLog, transport.stdin.getWriter());
    connection.pump(reader, decoder, queued);
    connection.watchStderr();
    return connection;
  }

  private async pump(reader: ReadableStreamDefaultReader<Uint8Array>, decoder: FrameDecoder, queued: any[]) {
    let reason = 'The guest agent closed its output';
    try {
      for (const message of queued) this.dispatch(message);
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        for (const message of decoder.push(value)) this.dispatch(message);
      }
      if (decoder.pending) reason = 'The guest agent output ended in the middle of a frame';
    } catch (error) {
      reason = 'Invalid data from the guest agent: ' + (error instanceof Error ? error.message : String(error));
      this.transport.kill();
    }
    this.shutdown(reason);
  }

  private async watchStderr() {
    const reader = this.transport.stderr.getReader();
    const decoder = new TextDecoder();
    let partial = '';
    try {
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        partial += decoder.decode(value, { stream: true });
        for (let at = partial.indexOf('\n'); at >= 0; at = partial.indexOf('\n')) {
          const line = partial.slice(0, at);
          partial = partial.slice(at + 1);
          this.stderrTail.push(line);
          if (this.stderrTail.length > 50) this.stderrTail.shift();
          this.onLog(line);
        }
      }
      partial += decoder.decode();
      if (partial) {
        this.stderrTail.push(partial);
        if (this.stderrTail.length > 50) this.stderrTail.shift();
        this.onLog(partial);
      }
    } catch { /* 연결이 끝나면 읽기가 실패한다 */ }
  }

  private dispatch(message: any) {
    if (!message || typeof message !== 'object') return;
    const entry = this.pending.get(message.id);
    switch (message.t) {
      case 'res': {
        if (!entry) return;
        this.pending.delete(message.id);
        if (message.ok) entry.resolve(message.result ?? {});
        else entry.reject(new AgentError(message.error?.code ?? 'internal', message.error?.message ?? 'Request failed'));
        // 크레딧을 기다리던 쓰기는 요청이 끝났다는 것을 알아야 한다.
        for (const wake of entry.creditWaiters.splice(0)) wake();
        return;
      }
      case 'evt': {
        if (!entry || typeof message.name !== 'string') return;
        if (message.name === 'credit') {
          const bytes = message.data?.bytes;
          if (typeof bytes === 'number' && Number.isSafeInteger(bytes) && bytes > 0) {
            entry.credit += bytes;
            for (const wake of entry.creditWaiters.splice(0)) wake();
          }
          return;
        }
        try { entry.onEvent?.(message.name, message.data); } catch (error) { this.onLog('event handler failed: ' + String(error)); }
        return;
      }
    }
  }

  private shutdown(reason: string) {
    if (this.isClosed) return;
    this.isClosed = true;
    const error = new AgentError('exited', reason);
    for (const [, entry] of this.pending) {
      entry.reject(error);
      for (const wake of entry.creditWaiters.splice(0)) wake();
    }
    this.pending.clear();
    this.finish({ reason, stderrTail: [...this.stderrTail] });
  }

  get alive() { return !this.isClosed; }

  // 프레임을 순서대로 쓴다. 다른 요청의 프레임과 섞이지 않게 한 줄로 세운다.
  private send(message: object): Promise<void> {
    const frame = encodeFrame(message);
    const next = this.writeChain.then(() => this.writer.write(frame));
    this.writeChain = next.catch(() => {});
    return next;
  }

  // 요청 하나를 보내고 응답을 기다린다. 응답 오류는 AgentError로 던진다.
  request<R = any>(op: string, args: object = {}, options: RequestOptions = {}): Promise<R> {
    return this.requestWithId<R>(op, args, options).done;
  }

  // 요청 id가 필요할 때(exec처럼 id로 죽이는 경우) 쓴다.
  requestWithId<R = any>(op: string, args: object = {}, options: RequestOptions = {}): { id: number; done: Promise<R> } {
    const id = this.nextId++;
    if (this.isClosed) return { id, done: Promise.reject(new AgentError('exited', 'The guest agent is not running')) };
    if (options.signal?.aborted) return { id, done: Promise.reject(new AgentError('cancelled', 'Request was cancelled')) };
    const entry: Pending = { resolve: () => {}, reject: () => {}, onEvent: options.onEvent, credit: 0, creditWaiters: [] };
    const done = new Promise<R>((resolve, reject) => { entry.resolve = resolve; entry.reject = reject; });
    this.pending.set(id, entry);
    const abort = () => { void this.send({ t: 'cancel', id }).catch(() => {}); };
    options.signal?.addEventListener('abort', abort, { once: true });
    this.send({ t: 'req', id, op, args }).then(() => {
      if (options.input !== undefined) return this.sendInput(id, entry, options.input);
    }).catch((error) => {
      // 입력을 읽거나 보내다 실패했다. 데몬이 끝없이 입력을 기다리지 않게 요청을 취소한다.
      void this.send({ t: 'cancel', id }).catch(() => {});
      if (this.pending.delete(id)) entry.reject(new AgentError('io_error', 'Could not send to the guest agent: ' + String(error)));
    });
    return { id, done: done.finally(() => options.signal?.removeEventListener('abort', abort)) };
  }

  // 크레딧 창 안에서 입력을 조각으로 보낸다. 데몬이 소비한 만큼만 다시 크레딧을 준다.
  private async sendInput(id: number, entry: Pending, input: Uint8Array | string | ReadableStream<Uint8Array>) {
    const source: AsyncIterable<Uint8Array> = input instanceof ReadableStream
      ? (async function* () {
          const reader = input.getReader();
          let finished = false;
          try {
            for (;;) {
              const { done, value } = await reader.read();
              if (done) { finished = true; return; }
              yield value;
            }
          } finally {
            if (!finished) await reader.cancel().catch(() => {});
            reader.releaseLock();
          }
        })()
      : (async function* () { yield typeof input === 'string' ? new TextEncoder().encode(input) : input; })();
    for await (const block of source) {
      for (let at = 0; at < block.length; at += CHUNK_BYTES) {
        const part = block.subarray(at, at + CHUNK_BYTES);
        while (entry.credit < part.length) {
          if (!this.pending.has(id)) return;
          await new Promise<void>((wake) => entry.creditWaiters.push(wake));
        }
        entry.credit -= part.length;
        await this.send({ t: 'in', id, data: toBase64(part) });
      }
    }
    if (this.pending.has(id)) await this.send({ t: 'in', id, eof: true });
  }

  // 데몬을 끝낸다. 진행 중인 요청은 `exited` 오류로 끝난다.
  close() {
    this.transport.kill();
    void this.writer.close().catch(() => {});
    this.shutdown('The guest agent connection was closed');
  }
}
