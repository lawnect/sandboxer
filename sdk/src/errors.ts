import type { ErrorCode } from '../../protocol/host.v1.ts';

// 요청이 실패했을 때 던진다. code는 프로토콜의 오류 코드(게스트 에이전트의 코드 + not_ready, connection_lost, session_closed)다.
export class SandboxError extends Error {
  readonly code: ErrorCode;
  constructor(code: ErrorCode, message: string) {
    super(message);
    this.name = 'SandboxError';
    this.code = code;
  }
}

// `host.authorize()`가 로그인 왕복의 요청을 받아 줄 수 없을 때 던진다. 호스트는 400으로 답하면 된다.
export class AuthorizeError extends Error {
  readonly reason: 'invalid_state' | 'invalid_redirect';
  constructor(reason: 'invalid_state' | 'invalid_redirect', message: string) {
    super(message);
    this.name = 'AuthorizeError';
    this.reason = reason;
  }
}
