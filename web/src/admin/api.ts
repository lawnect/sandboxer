import { session, sessionEnded } from './session.svelte';

const prefix = '/admin/api/v1';

// 서버가 돌려주는 실패. 화면에는 code·reason을 그대로 보이지 않고 messages.ts가 사람 말로 바꿉니다.
export class ApiError extends Error {
  status: number;
  code: string;
  reason: string;
  field: string;
  retryAfter: number;

  constructor(status: number, body: { code?: string; reason?: string; field?: string; message?: string; retryAfterSeconds?: number } = {}) {
    super(body.message ?? `request failed (${status})`);
    this.status = status;
    this.code = body.code ?? (status === 0 ? 'network' : 'request_failed');
    this.reason = body.reason ?? '';
    this.field = body.field ?? '';
    this.retryAfter = body.retryAfterSeconds ?? 0;
  }
}

export function isAbortError(error: unknown): boolean {
  return error instanceof DOMException && error.name === 'AbortError';
}

export async function api<T = Record<string, never>>(method: 'GET' | 'POST' | 'PUT' | 'DELETE', path: string, body?: unknown, options: { signal?: AbortSignal } = {}): Promise<T> {
  const headers: Record<string, string> = {};
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  if (method !== 'GET' && session.csrf) headers['X-CSRF-Token'] = session.csrf;
  let response: Response;
  try {
    response = await fetch(prefix + path, {
      method,
      headers,
      body: body === undefined ? undefined : JSON.stringify(body),
      credentials: 'same-origin',
      signal: options.signal,
    });
  } catch (cause) {
    if (cause instanceof DOMException && cause.name === 'AbortError') throw cause;
    throw new ApiError(0);
  }
  const payload: unknown = response.status === 204 ? {} : await response.json().catch(() => ({}));
  if (!response.ok) {
    const failure = (typeof payload === 'object' && payload !== null && 'error' in payload ? payload.error : {}) as ConstructorParameters<typeof ApiError>[1];
    const error = new ApiError(response.status, failure);
    // 세션이 끝났으면(다른 곳에서 로그아웃, 시간 초과) 로그인 화면으로 돌려보냅니다. 로그인 요청 자체의 401은 제외합니다.
    if (error.status === 401 && error.code === 'unauthenticated' && path !== '/login') sessionEnded();
    throw error;
  }
  return payload as T;
}
