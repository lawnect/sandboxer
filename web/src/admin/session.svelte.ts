import type { Admin } from './types';

// 화면 전체가 공유하는 로그인 상태입니다. phase가 ready일 때만 관리 화면을 그립니다.
export const session = $state<{ phase: 'loading' | 'unavailable' | 'setup' | 'login' | 'ready'; admin: Admin | null; csrf: string; expired: boolean }>({
  phase: 'loading',
  admin: null,
  csrf: '',
  expired: false,
});

export function signedIn(admin: Admin, csrf: string): void {
  session.admin = admin;
  session.csrf = csrf;
  session.expired = false;
  session.phase = 'ready';
}

export function signingOut(): void {
  session.admin = null;
  session.csrf = '';
  session.expired = false;
  session.phase = 'loading';
}

export function signedOut(): void {
  session.admin = null;
  session.csrf = '';
  session.expired = false;
  session.phase = 'login';
}

// 서버가 세션을 거절했을 때: 로그인 화면으로 가되 이유를 알립니다.
export function sessionEnded(): void {
  if (session.phase !== 'ready') return;
  signedOut();
  session.expired = true;
}
