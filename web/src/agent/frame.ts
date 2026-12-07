// 게스트 에이전트 프레임: 4바이트 빅엔디언 길이 + UTF-8 JSON 한 개. 형식은 protocol/guest-agent.v1.schema.json.
export const PROTOCOL_VERSION = 1;
// 한 프레임 페이로드의 상한(바이트). 데몬과 같은 값이다.
export const MAX_FRAME_BYTES = 4 << 20;
// 데이터 조각 하나의 원본 크기.
export const CHUNK_BYTES = 48 << 10;

const encoder = new TextEncoder();
const decoder = new TextDecoder('utf-8', { fatal: true });

export function encodeFrame(message: object): Uint8Array {
  const payload = encoder.encode(JSON.stringify(message));
  if (payload.length === 0 || payload.length > MAX_FRAME_BYTES) throw new RangeError('Frame size ' + payload.length + ' is outside 1..' + MAX_FRAME_BYTES);
  const frame = new Uint8Array(4 + payload.length);
  new DataView(frame.buffer).setUint32(0, payload.length);
  frame.set(payload, 4);
  return frame;
}

// 스트림에서 온 바이트를 프레임으로 나눈다. 조각이 프레임 경계와 무관하게 와도 된다.
export class FrameDecoder {
  private buffer: Uint8Array<ArrayBufferLike> = new Uint8Array(0);

  // 새 바이트를 넣고 완성된 메시지를 모두 돌려준다. 길이가 상한을 넘거나 JSON이 깨지면 던진다(스트림은 더는 믿을 수 없다).
  push(chunk: Uint8Array): unknown[] {
    if (chunk.length) {
      if (this.buffer.length === 0) this.buffer = chunk;
      else {
        const joined = new Uint8Array(this.buffer.length + chunk.length);
        joined.set(this.buffer);
        joined.set(chunk, this.buffer.length);
        this.buffer = joined;
      }
    }
    const messages: unknown[] = [];
    for (;;) {
      if (this.buffer.length < 4) break;
      const length = new DataView(this.buffer.buffer, this.buffer.byteOffset, 4).getUint32(0);
      if (length === 0 || length > MAX_FRAME_BYTES) throw new RangeError('Invalid frame length ' + length);
      if (this.buffer.length < 4 + length) break;
      messages.push(JSON.parse(decoder.decode(this.buffer.subarray(4, 4 + length))));
      this.buffer = this.buffer.subarray(4 + length);
    }
    // 남은 바이트가 큰 버퍼의 일부를 붙잡고 있지 않게 복사한다.
    if (this.buffer.length === 0) this.buffer = new Uint8Array(0);
    else if (this.buffer.byteOffset > 0) this.buffer = this.buffer.slice();
    return messages;
  }

  // 프레임 중간에서 스트림이 끝났는지.
  get pending() { return this.buffer.length; }
}

export function toBase64(bytes: Uint8Array): string {
  let text = '';
  for (let at = 0; at < bytes.length; at += 0x8000) text += String.fromCharCode(...bytes.subarray(at, at + 0x8000));
  return btoa(text);
}

export function fromBase64(text: string): Uint8Array {
  const binary = atob(text);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
  return bytes;
}
