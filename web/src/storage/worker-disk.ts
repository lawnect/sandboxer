// VM 워커 안에서 게스트 디스크 하나(암호화된 IndexedDB 디스크)를 여는 자리.
//
// ## 목적
// - SDK의 워커 모드는 디스크를 객체로 받지 못하고 `kind`가 있는 명세만 받는다. 이 모듈이 `kind: "sandboxer"` 명세를 디스크로 바꾼다.
// - 빌드가 VM 워커의 디스크 등록부에 이 함수를 이어 붙인다(sdk-assets.ts). 열쇠(CryptoKey)는 명세에 실려 워커로 복사된다.
//
// ## 파이프라인
// 페이지의 createKernel(disks: [명세…]) → VM 워커 등록부 → [openSandboxerDisk]
//   → IdbSlotDisk 열기 → openEncryptedDisk(열쇠 확인, 새 디스크면 틀 채우기) → 게스트에 디스크로 넘김
// 사건(열림·변조·저장소 오류)과 명령(flush·통계)은 BroadcastChannel로 페이지와 주고받는다.
//
// ## 불변식
// - 열쇠가 틀리거나 형식을 알 수 없으면 디스크를 열지 않고 실패한다. 아래 저장소에는 아무것도 쓰지 않는다.
// - 시스템 디스크의 틀(서식이 든 빈 ext4)은 새 디스크를 만들 때만, 머리를 쓰기 전에 채운다.
// - 채널 이름은 부팅마다 새로 만든 무작위 값이다. 다른 탭의 같은 역할 디스크와 섞이지 않는다.

import { BLOCK_SIZE, StorageDiskError, openEncryptedDisk, type EncryptedDisk } from './block-crypto.ts';
import { IdbSlotDisk } from './idb-disk.ts';

export type DiskRole = 'system' | 'home';

export type SandboxerDiskSpec = {
  kind: 'sandboxer';
  role: DiskRole;
  // IndexedDB 데이터베이스 이름.
  database: string;
  // 게스트에 보일 디스크 크기(바이트). 저장된 크기가 더 크면 그 크기를 쓴다.
  sizeBytes: number;
  // 호스트 열쇠로 만든 HKDF 열쇠. null이면 봉인하지 않는다.
  key: CryptoKey | null;
  channel: string;
  // 새 디스크를 만들 때 SDK에 내장된 데이터 디스크 틀로 채울지 여부(시스템 디스크).
  template?: 'bundled';
};

export type DiskContext = {
  log: (message: string) => void;
  onDiskError: (index: number, error: Error) => void;
  index: number;
  module: WebAssembly.Module;
};

// 채널로 오가는 메시지. 페이지가 사람이 읽을 문장으로 바꾼다.
export type DiskEventMessage =
  | { type: 'opened'; role: DiskRole; created: boolean; encrypted: boolean; openMs: number; sizeBytes: number }
  | { type: 'corrupt'; role: DiskRole; block: number; reason: string }
  | { type: 'fault'; role: DiskRole; code: 'quota' | 'io'; message: string }
  | { type: 'open-failed'; role: DiskRole; code: string; message: string }
  | { type: 'flushed'; role: DiskRole; id: number; ok: boolean; message?: string }
  | { type: 'stats'; role: DiskRole; id: number; stats: EncryptedDisk['stats'] };

export type DiskCommandMessage = { type: 'flush' | 'stats'; id: number; role?: DiskRole };

// kwsparse 틀(SDK가 모듈에 넣어 둔 gzip 파일)을 풀어 4 KiB 블록 목록으로 읽는다.
async function readTemplate(module: WebAssembly.Module): Promise<{ size: number; blocks: Array<[number, Uint8Array]> }> {
  const [section] = WebAssembly.Module.customSections(module, 'unkernel.datadisk');
  if (!section) throw new Error('The kernel has no data disk template');
  let bytes = new Uint8Array(section);
  if (bytes[0] === 31 && bytes[1] === 139) {
    const stream = new Blob([bytes]).stream().pipeThrough(new DecompressionStream('gzip'));
    bytes = new Uint8Array(await new Response(stream).arrayBuffer());
  }
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
  if (new TextDecoder().decode(bytes.subarray(0, 8)) !== 'KWSPARS1') throw new Error('The data disk template is not a sparse image');
  const size = Number(view.getBigUint64(8, true));
  const blockSize = view.getUint32(16, true);
  const count = view.getUint32(20, true);
  const header = 24;
  const dataAt = header + 8 * count;
  if (blockSize !== 4096 || bytes.length !== dataAt + count * blockSize) throw new Error('The data disk template is damaged');
  const blocks: Array<[number, Uint8Array]> = [];
  for (let i = 0; i < count; i++) {
    const index = Number(view.getBigUint64(header + 8 * i, true));
    blocks.push([index, bytes.subarray(dataAt + i * blockSize, dataAt + (i + 1) * blockSize)]);
  }
  return { size, blocks };
}

// 틀의 블록을 64 KiB 단위로 모아 쓴다. 틀의 4 KiB 블록은 번호순이라 같은 64 KiB 블록에 든 것이 이어진다.
async function seedFromTemplate(disk: EncryptedDisk, module: WebAssembly.Module) {
  const template = await readTemplate(module);
  if (template.size > disk.size) throw new Error('The data disk is smaller than its template');
  let current = -1;
  let buffer = new Uint8Array(BLOCK_SIZE);
  const emit = async () => {
    if (current >= 0) await disk.write(current * BLOCK_SIZE, [buffer]);
  };
  for (const [index, data] of template.blocks) {
    const block = Math.floor((index * 4096) / BLOCK_SIZE);
    if (block !== current) {
      await emit();
      current = block;
      buffer = new Uint8Array(BLOCK_SIZE);
    }
    buffer.set(data, (index * 4096) % BLOCK_SIZE);
  }
  await emit();
}

export async function openSandboxerDisk(spec: SandboxerDiskSpec, ctx: DiskContext): Promise<EncryptedDisk> {
  const channel = new BroadcastChannel(spec.channel);
  const send = (message: DiskEventMessage) => channel.postMessage(message);
  const started = performance.now();
  let raw: IdbSlotDisk | undefined;
  try {
    // VM이 쓰는 연결이므로 소유자로 연다. 같은 디스크를 쓰던 앞선 창의 게스트는 이 순간부터 저장하지 못한다.
    raw = await IdbSlotDisk.open(spec.database, spec.sizeBytes, { claim: true });
    raw.onFault = (fault) => send({ type: 'fault', role: spec.role, ...fault });
    const { disk, created } = await openEncryptedDisk(raw, {
      base: spec.key,
      role: spec.role,
      onEvent: (event) => {
        send({ type: 'corrupt', role: spec.role, block: event.block, reason: event.reason });
        ctx.onDiskError(ctx.index, new Error(`Data block ${event.block} cannot be opened`));
      },
      seed: spec.template === 'bundled' ? (d) => seedFromTemplate(d, ctx.module) : undefined,
    });
    const openMs = performance.now() - started;
    ctx.log(`[sandboxer] ${spec.role} disk ${created ? 'created' : 'opened'} in ${openMs.toFixed(0)} ms (${disk.encrypted ? 'encrypted' : 'not encrypted'})`);
    send({ type: 'opened', role: spec.role, created, encrypted: disk.encrypted, openMs, sizeBytes: disk.size });
    channel.onmessage = async (event: MessageEvent<DiskCommandMessage>) => {
      const command = event.data;
      if (!command || (command.role && command.role !== spec.role)) return;
      if (command.type === 'stats') send({ type: 'stats', role: spec.role, id: command.id, stats: { ...disk.stats } });
      else if (command.type === 'flush') {
        try {
          await disk.flush();
          send({ type: 'flushed', role: spec.role, id: command.id, ok: true });
        } catch (cause) {
          send({ type: 'flushed', role: spec.role, id: command.id, ok: false, message: cause instanceof Error ? cause.message : String(cause) });
        }
      }
    };
    return disk;
  } catch (cause) {
    raw?.close();
    const code = cause instanceof StorageDiskError ? cause.code : 'io';
    const message = cause instanceof Error ? cause.message : String(cause);
    send({ type: 'open-failed', role: spec.role, code, message });
    channel.close();
    throw cause;
  }
}
