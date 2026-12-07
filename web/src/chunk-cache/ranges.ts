// 이미지 Range 요청을 조각 번호로 바꾸는 순수 함수 모음. 서비스 워커와 단위 시험이 함께 쓴다.

export type ByteSpan = { start: number; end: number };

// "bytes=시작-끝"과 "bytes=시작-" 두 모양만 다룬다. 끝은 이미지 끝으로 맞추고 못 읽는 모양은 undefined를 돌려준다.
export function parseRange(header: string, size: number): ByteSpan | undefined {
  const match = /^bytes=(\d+)-(\d*)$/.exec(header.trim());
  if (!match || !Number.isSafeInteger(size) || size <= 0) return undefined;
  const start = Number(match[1]);
  const end = match[2] === '' ? size - 1 : Math.min(Number(match[2]), size - 1);
  if (!Number.isSafeInteger(start) || start > end || start >= size) return undefined;
  return { start, end };
}

// 바이트 구간이 걸치는 첫 조각과 마지막 조각 번호.
export function chunkSpan(span: ByteSpan, chunkSize: number): { first: number; last: number } {
  return { first: Math.floor(span.start / chunkSize), last: Math.floor(span.end / chunkSize) };
}

// 조각 하나의 바이트 길이. 마지막 조각은 짧을 수 있다.
export function chunkLength(index: number, chunkSize: number, size: number): number {
  return Math.min(chunkSize, size - index * chunkSize);
}

// 번호 목록에서 서로 이어진 묶음을 만든다. 한 묶음은 최대 `limit`개이며 네트워크 요청 하나가 된다.
export function runsOf(indices: number[], limit: number): { first: number; last: number }[] {
  const runs: { first: number; last: number }[] = [];
  for (const index of [...indices].sort((a, b) => a - b)) {
    const run = runs[runs.length - 1];
    if (run && index === run.last + 1 && run.last - run.first + 1 < limit) run.last = index;
    else if (!run || index !== run.last) runs.push({ first: index, last: index });
  }
  return runs;
}

// 한 조각 안에서 응답에 실을 바이트 범위.
export function sliceOf(index: number, span: ByteSpan, chunkSize: number, length: number): { from: number; to: number } {
  const base = index * chunkSize;
  return { from: Math.max(span.start - base, 0), to: Math.min(span.end + 1 - base, length) };
}

export function toHex(bytes: ArrayBuffer): string {
  let hex = '';
  for (const byte of new Uint8Array(bytes)) hex += byte.toString(16).padStart(2, '0');
  return hex;
}
