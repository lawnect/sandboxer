// 게스트 `browser` 계정의 `~/Downloads`와 파일을 주고받는다. 이름 검사와 쓰기는 게스트 에이전트의 `downloads.*` 동작이 한다.
import { AgentError } from './agent/connection';
import type { Guest } from './guest';

export type RemoteFile = { name: string; size: number; modified: number };
export type Progress = (done: number, total: number) => void;

// 게스트가 올리는 중에 쓰는 임시 이름과 받는 중인 브라우저 파일은 내려받을 수 없다.
export const isPartial = (name: string) => name.endsWith('.crdownload') || name.startsWith('.sandboxer-upload-');

export async function listFiles(guest: Guest): Promise<RemoteFile[]> {
  const list: unknown = await guest.agent.downloads.list();
  if (!Array.isArray(list)) throw Error('Unexpected file list');
  return list.filter((f): f is RemoteFile => typeof f?.name === 'string' && Number.isSafeInteger(f.size) && Number.isSafeInteger(f.modified));
}

// 파일을 게스트로 올리고 게스트가 정한 최종 이름을 돌려준다(같은 이름이 있으면 번호가 붙는다).
export async function uploadFile(guest: Guest, file: File, progress: Progress, signal: AbortSignal): Promise<string> {
  let sent = 0;
  progress(0, file.size);
  // 데몬이 크레딧을 줄 때만 읽히므로 센 값이 곧 게스트로 보낸 양이다.
  const counted = file.stream().pipeThrough(new TransformStream<Uint8Array, Uint8Array>({
    transform(chunk, controller) {
      sent += chunk.length;
      progress(sent, file.size);
      controller.enqueue(chunk);
    },
  }));
  try {
    return (await guest.agent.downloads.put(file.name, counted, file.size, signal)).trim();
  } catch (error) {
    counted.cancel().catch(() => {});
    throw signal.aborted ? new AgentError('exited', 'Upload cancelled') : error;
  }
}

// 게스트의 파일을 받아 브라우저 내려받기로 저장한다.
export async function downloadFile(guest: Guest, name: string, progress: Progress, total: number, signal: AbortSignal): Promise<void> {
  const parts: BlobPart[] = [];
  let received = 0;
  progress(0, total);
  try {
    await guest.agent.downloads.get(name, (chunk) => {
      parts.push(chunk as BlobPart);
      received += chunk.length;
      progress(received, Math.max(total, received));
    }, signal);
  } catch (error) {
    throw signal.aborted ? new AgentError('exited', 'Download cancelled') : error;
  }
  const url = URL.createObjectURL(new Blob(parts, { type: 'application/octet-stream' }));
  const link = document.createElement('a');
  link.href = url;
  link.download = name;
  link.click();
  setTimeout(() => URL.revokeObjectURL(url), 60_000);
}
