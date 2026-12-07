import { translations } from './i18n.svelte';
import type { AuditEntry } from './types';

// 감사 로그의 작업 이름(host.create 등)을 사람이 읽는 문장으로 바꿉니다. 모르는 작업은 이름을 그대로 보이지 않고 일반 문구를 씁니다.
const t = translations({
  unknown: 'Other event',
  actions: {
    'setup.admin_create': 'Initial administrator created',
    'session.login': 'Signed in',
    'session.login_failed': 'Sign-in failed',
    'session.logout': 'Signed out',
    'admin.create': 'Administrator added',
    'admin.delete': 'Administrator deleted',
    'admin.password_change': 'Password changed',
    'admin.sso_update': 'SSO settings updated',
    'admin.sso_reset': 'SSO settings reset',
    'host.create': 'Host added',
    'host.update': 'Host updated',
    'host.delete': 'Host deleted',
    'host.key_add': 'Host key added',
    'host.key_remove': 'Host key removed',
    'software.update': 'Software lists updated',
    'network.update': 'Network settings updated',
    'image.build_start': 'Image build started',
    'image.build_finish': 'Image build completed',
    'image.build_failed': 'Image build failed',
  } as Record<string, string>,
  categories: { all: 'All events', session: 'Authentication', admin: 'Administrators', host: 'Hosts', software: 'Software', network: 'Network', image: 'Images' },
  fields: { name: 'name', origins: 'allowed origins', authorizeUrl: 'authorize URL', websocketUrl: 'WebSocket URL', enabled: 'status', upstreamProxy: 'upstream proxy', deniedCidrs: 'blocked IP ranges', allowedPorts: 'allowed ports', sessionLimits: 'session limits' } as Record<string, string>,
  changedFields: (names: string[]) => `Updated ${names.join(', ')}`,
  enabledNow: 'Enabled',
  disabledNow: 'Disabled',
  keyKid: (kid: string) => `Key ${kid}`,
  level: (level: number) => `Compression level ${level}`,
  passwordOwn: 'Own password',
  passwordOther: 'Another administrator\'s password',
  passwordChangedToo: 'Password updated',
  keysCount: (count: number) => count === 1 ? '1 key' : `${count} keys`,
  ssoMethod: 'SSO',
  sessionsRevoked: (count: number) => count === 1 ? '1 session ended' : `${count} sessions ended`,
  lists: { debian: 'Debian', pip: 'pip', npm: 'npm' } as Record<string, string>,
}, {
  unknown: '기타 이벤트',
  actions: {
    'setup.admin_create': '초기 관리자 생성',
    'session.login': '로그인',
    'session.login_failed': '로그인 실패',
    'session.logout': '로그아웃',
    'admin.create': '관리자 추가',
    'admin.delete': '관리자 삭제',
    'admin.password_change': '비밀번호 변경',
    'admin.sso_update': 'SSO 설정 수정',
    'admin.sso_reset': 'SSO 설정 초기화',
    'host.create': '호스트 추가',
    'host.update': '호스트 수정',
    'host.delete': '호스트 삭제',
    'host.key_add': '호스트 키 추가',
    'host.key_remove': '호스트 키 삭제',
    'software.update': '소프트웨어 목록 수정',
    'network.update': '네트워크 설정 수정',
    'image.build_start': '이미지 빌드 시작',
    'image.build_finish': '이미지 빌드 완료',
    'image.build_failed': '이미지 빌드 실패',
  },
  categories: { all: '전체 이벤트', session: '인증', admin: '관리자', host: '호스트', software: '소프트웨어', network: '네트워크', image: '이미지' },
  fields: { name: '이름', origins: '허용 출처', authorizeUrl: '인증 URL', websocketUrl: 'WebSocket URL', enabled: '상태', upstreamProxy: '업스트림 프록시', deniedCidrs: '차단 IP 대역', allowedPorts: '허용 포트', sessionLimits: '세션 제한' },
  changedFields: (names: string[]) => `${names.join(', ')} 변경`,
  enabledNow: '활성화됨',
  disabledNow: '비활성화됨',
  keyKid: (kid: string) => `키 ${kid}`,
  level: (level: number) => `압축 레벨 ${level}`,
  passwordOwn: '본인 비밀번호',
  passwordOther: '다른 관리자 비밀번호',
  passwordChangedToo: '비밀번호 변경됨',
  keysCount: (count: number) => `키 ${count}개`,
  ssoMethod: 'SSO',
  sessionsRevoked: (count: number) => `세션 ${count}개 종료`,
  lists: { debian: 'Debian', pip: 'pip', npm: 'npm' },
});

export const auditCategories = ['', 'session.', 'admin.', 'host.', 'software.', 'network.', 'image.'] as const;
export type AuditCategory = (typeof auditCategories)[number];

export function categoryLabel(category: AuditCategory): string {
  const names = t().categories;
  return category === '' ? names.all : names[category.slice(0, -1) as keyof typeof names];
}

export function actionLabel(action: string): string {
  return t().actions[action] ?? t().unknown;
}

const asList = (value: unknown): string[] => (Array.isArray(value) ? value.filter((item): item is string => typeof item === 'string') : []);

// 기록 하나의 부가 설명(바뀐 칸, 늘거나 준 패키지 개수 등). 비밀 값은 기록에 없으므로 있는 그대로 보여도 됩니다.
export function detailText(entry: AuditEntry): string {
  const detail = entry.detail ?? {};
  const parts: string[] = [];
  switch (entry.action) {
    case 'session.login':
    case 'session.login_failed':
      if (detail.method === 'sso') parts.push(t().ssoMethod);
      break;
    case 'admin.sso_update':
      if (typeof detail.enabled === 'boolean') parts.push(detail.enabled ? t().enabledNow : t().disabledNow);
      if (typeof detail.sessionsRevoked === 'number' && detail.sessionsRevoked > 0) parts.push(t().sessionsRevoked(detail.sessionsRevoked));
      break;
    case 'admin.sso_reset':
      if (typeof detail.sessionsRevoked === 'number' && detail.sessionsRevoked > 0) parts.push(t().sessionsRevoked(detail.sessionsRevoked));
      break;
    case 'host.create':
      if (typeof detail.keys === 'number') parts.push(t().keysCount(detail.keys));
      break;
    case 'host.update':
    case 'network.update': {
      const names = asList(detail.changed).map((name) => t().fields[name] ?? name);
      if (names.length) parts.push(t().changedFields(names));
      if (entry.action === 'host.update' && typeof detail.enabled === 'boolean') parts.push(detail.enabled ? t().enabledNow : t().disabledNow);
      if (detail.passwordChanged === true) parts.push(t().passwordChangedToo);
      break;
    }
    case 'host.key_add':
    case 'host.key_remove':
      if (typeof detail.kid === 'string') parts.push(t().keyKid(detail.kid));
      break;
    case 'software.update':
      for (const list of ['debian', 'pip', 'npm']) {
        const change = detail[list] as { added?: unknown; removed?: unknown } | undefined;
        if (!change) continue;
        const added = asList(change.added).length;
        const removed = asList(change.removed).length;
        parts.push(`${t().lists[list]} ${added ? `+${added}` : ''}${added && removed ? ' ' : ''}${removed ? `−${removed}` : ''}`);
      }
      break;
    case 'admin.password_change':
      parts.push(detail.self === true ? t().passwordOwn : t().passwordOther);
      break;
    case 'image.build_start':
      if (typeof detail.level === 'number') parts.push(t().level(detail.level));
      break;
  }
  return parts.join(' · ');
}

// 대상 칸: 작업에 따라 호스트 ID, 관리자 이름, 빌드 번호 등이 들어 있고 설정 저장은 비어 있습니다.
// 로그인·로그아웃·로그인 실패는 대상이 곧 수행한 사람이라 따로 보이지 않습니다.
export function targetText(entry: AuditEntry): string {
  if (entry.action.startsWith('session.')) return '';
  if (entry.action.startsWith('image.build_') && entry.target) return `#${entry.target}`;
  return entry.target;
}

// 실패 배지는 작업 이름이 이미 실패를 말하지 않을 때만 붙입니다("로그인 실패" 옆에 또 "실패"를 달지 않습니다).
export function showFailureBadge(entry: AuditEntry): boolean {
  return entry.outcome === 'failed' && !entry.action.endsWith('_failed');
}
