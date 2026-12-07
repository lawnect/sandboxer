// 파일 패널의 실패 종류. 게스트 에이전트 오류 코드를 화면 문장 하나로 좁힌다.
import { AgentError } from './agent/connection.ts';

// 화면 문장을 고르는 실패 종류. 게스트 에이전트 오류 코드에서 정하고, 모르는 것은 other로 둔다.
export type FileFailure = 'name' | 'space' | 'stopped' | 'missing' | 'folder' | 'starting' | 'other';

export function failureOf(error: unknown): FileFailure {
  if (!(error instanceof AgentError)) return 'other';
  switch (error.code) {
    case 'invalid_path': return 'name';
    case 'too_large': return 'space';
    case 'exited': return 'stopped';
    case 'not_found': return 'missing';
    default: return 'other';
  }
}
