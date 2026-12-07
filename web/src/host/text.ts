// 호스트 연결 화면의 문구. 호스트가 준 글(호스트 이름, 이용자 이름)은 여기 넣지 않고 화면에서 글자로만 그린다.
import { translations } from '../i18n.svelte';

export type EndKind = 'failed' | 'ended' | 'moved' | 'declined';

export const hostText = translations(
  {
    sessionBar: 'Sandbox session',
    controlUser: 'You have control',
    controlAgent: 'AI in control',
    giveBack: 'Return to AI',
    giveBackTip: 'Resume AI automation. Queued requests will run immediately.',
    held: (n: number) => (n === 1 ? '1 queued' : `${n} queued`),
    hidden: 'Tab hidden',
    frozen: 'Paused by browser',
    reconnecting: 'Reconnecting…',
    networkEnded: 'Network disconnected',
    // 요청 확인 단계: 호스트 이름 뒤에 붙는 말과 단추
    request: ' is requesting access to your sandbox', confirm: 'Confirm', cancel: 'Cancel',
    starting: 'Starting', confirming: 'Awaiting confirmation', authorizing: 'Signing in', connecting: 'Connecting', handover: 'Checking windows', ended: 'Session ended',
    titleFailed: 'Unable to start sandbox',
    titleEnded: 'Session ended',
    titleMoved: 'Moved to existing window',
    titleDeclined: 'Sandbox request cancelled',
    reopen: 'Reopen',
    reasons: {
      declined: 'You cancelled the request. You can close this window.',
      unknown_host: 'This host is not registered or has been disabled. Launch the sandbox from the host application.',
      invalid_link: 'The launch link is invalid or incomplete. Launch the sandbox again from the host.',
      state_mismatch: 'Sign-in verification failed because the state did not match this window. Launch the sandbox again from the host.',
      unreachable: 'Could not connect to the host. Check your network connection and try again.',
      invalid_code: 'The authorization code has expired or was already used. Launch the sandbox again from the host.',
      unsupported_version: 'This host uses an unsupported protocol version.',
      unavailable: 'The host could not start a session right now. Try again in a moment.',
      protocol: 'Connection closed due to an invalid protocol message from the host.',
      network_refused: 'Network proxy authorization failed. Try again or contact the host administrator.',
      connection_lost: 'Connection to the host was lost and could not be restored.',
      invalid_resume: 'This session has expired or is no longer recognized by the host.',
      superseded: 'This sandbox was opened in another window.',
      stolen: 'This sandbox was opened in another window.',
      moved: 'Your sandbox is already active in another window, which now handles this session. You can close this window.',
      host_ended: 'The host ended this session.',
      time_limit: 'This session reached the host time limit.',
      server_shutdown: 'The host server is shutting down.',
      guest_stopped: 'The sandbox stopped.',
      guest_error: 'The sandbox stopped unexpectedly due to an error.',
      other: 'The host ended this session.',
    },
  },
  {
    sessionBar: '샌드박스 세션',
    controlUser: '직접 조작 중',
    controlAgent: 'AI 작업 중',
    giveBack: 'AI에게 제어 넘기기',
    giveBackTip: 'AI 작업을 재개합니다. 대기 중인 요청이 순서대로 실행됩니다.',
    held: (n: number) => `대기 요청 ${n}건`,
    hidden: '탭 숨겨짐',
    frozen: '브라우저 일시 중지',
    reconnecting: '재연결 중…',
    networkEnded: '네트워크 연결 종료',
    request: '에서 샌드박스 사용을 요청합니다', confirm: '확인', cancel: '취소',
    starting: '시작 중', confirming: '승인 대기', authorizing: '인증 중', connecting: '연결 중', handover: '세션 확인 중', ended: '세션 종료',
    titleFailed: '샌드박스를 시작할 수 없습니다',
    titleEnded: '세션이 종료되었습니다',
    titleMoved: '다른 창으로 전환되었습니다',
    titleDeclined: '샌드박스 실행이 취소되었습니다',
    reopen: '다시 열기',
    reasons: {
      declined: '요청을 취소했습니다. 이 창을 닫으셔도 됩니다.',
      unknown_host: '등록되지 않았거나 비활성화된 호스트입니다. 호스트 앱에서 다시 실행해 주세요.',
      invalid_link: '잘못되거나 불완전한 실행 링크입니다. 호스트 앱에서 다시 실행해 주세요.',
      state_mismatch: '보안 검증(state)이 일치하지 않아 요청이 차단되었습니다. 호스트 앱에서 다시 실행해 주세요.',
      unreachable: '호스트에 연결할 수 없습니다. 네트워크 상태를 확인한 뒤 다시 시도해 주세요.',
      invalid_code: '인증 코드가 만료되었거나 이미 사용되었습니다. 호스트 앱에서 다시 실행해 주세요.',
      unsupported_version: '호스트에서 지원하지 않는 프로토콜 버전을 사용 중입니다.',
      unavailable: '호스트에서 세션을 시작할 수 없습니다. 잠시 후 다시 시도해 주세요.',
      protocol: '호스트와의 통신 프로토콜 오류로 연결이 종료되었습니다.',
      network_refused: '네트워크 프록시 인증에 실패했습니다. 다시 시도하거나 호스트 관리자에게 문의해 주세요.',
      connection_lost: '호스트와의 연결이 끊어져 복구하지 못했습니다.',
      invalid_resume: '세션이 만료되었거나 호스트에서 더 이상 유효하지 않습니다.',
      superseded: '다른 창에서 샌드박스가 열렸습니다.',
      stolen: '다른 창에서 샌드박스가 열렸습니다.',
      moved: '이미 열려 있는 창에서 세션이 이어집니다. 이 창은 닫으셔도 됩니다.',
      host_ended: '호스트에서 세션을 종료했습니다.',
      time_limit: '호스트에서 설정한 세션 시간 제한에 도달했습니다.',
      server_shutdown: '호스트 서버가 종료 중입니다.',
      guest_stopped: '샌드박스가 중지되었습니다.',
      guest_error: '오류가 발생하여 샌드박스가 중지되었습니다.',
      other: '호스트에서 세션을 종료했습니다.',
    },
  },
);

// 끝난 이유를 사람이 읽는 문장으로 바꾼다. 호스트가 준 이유 코드가 낯설면 일반 문장으로 보인다.
export function reasonText(reason: string): string {
  const table = hostText().reasons as Record<string, string>;
  return Object.hasOwn(table, reason) ? table[reason] : table.other;
}

// 끝난 종류별 제목.
export function endTitle(kind: EndKind): string {
  const text = hostText();
  return kind === 'failed' ? text.titleFailed : kind === 'moved' ? text.titleMoved : kind === 'declined' ? text.titleDeclined : text.titleEnded;
}
