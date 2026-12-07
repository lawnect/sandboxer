// 페이지가 호스트에서 시작될 때(#host=…) 받은 값을 한 곳에 모으고, 시작 주소의 조각과 sessionStorage의 state를 다룬다.
//
// ## 목적
//   - `welcome`에서 받은 값(디스크 열쇠, 설정, 호스트 id, subject)을 타입이 있는 하나의 구조 `LaunchContext`로 모은다.
//     디스크 저장소와 부팅 설정은 이 구조만 읽는다.
//   - 개발 모드(`#host=` 없이 열 때)는 `devContext()`가 같은 모양의 개발용 값을 준다. 시험이 다른 사용자·열쇠·설정으로 열 수 있게
//     localStorage 항목(`DEV_OVERRIDE_KEY`)이 `welcome`과 같은 모양의 값을 덮는다. 호스트 모드는 이 항목을 읽지 않는다.
//
// ## 불변식
//   - code는 주소에 남지 않는다: 돌아온 주소를 읽은 즉시 `history.replaceState`로 code와 state를 지운다.
//   - state는 시작 왕복마다 새로 만들고, 돌아왔을 때 한 번 읽고 지운다(재사용 불가). 호스트 id도 같이 맞아야 한다.
//   - diskKey는 메모리에만 있다. 저장하거나 로그에 쓰지 않는다.
//   - 개발용 덮어쓰기 값은 프로토콜과 같은 규칙(subject·열쇠·설정 범위)으로 거르고, 맞지 않는 칸은 개발 기본값으로 둔다.
import { isSettings, type Settings } from '../../../protocol/host.v1.ts';

export const HOST_ID_PATTERN = /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/;
const STATE_PATTERN = /^[A-Za-z0-9_-]{16,128}$/;
const CODE_PATTERN = /^[A-Za-z0-9_-]{8,512}$/;
// 시작 왕복이 오래 걸려도 이만큼이 지나면 저장된 state를 쓰지 않는다.
const STATE_MAX_AGE_MS = 10 * 60 * 1000;
const STATE_KEY = 'sandboxer.launch';
// 이 창에서 이용자가 호스트의 요청을 확인한 호스트 id 목록(창마다, sessionStorage).
const CONSENT_KEY = 'sandboxer.launch.confirmed';

export type LaunchContext = {
  // 'dev'는 호스트 없이 연 개발 모드다.
  mode: 'dev' | 'host';
  hostId: string;
  // 호스트가 정한 불투명한 사용자 식별자. 개발 모드는 'dev'.
  subject: string;
  // 호스트가 준 표시 이름. 글자로만 그린다.
  hostName: string;
  displayName: string;
  // 디스크 암호화 열쇠(32바이트, base64url). 저장하지 않는다. null(암호화 끔)은 개발 모드의 덮어쓰기에서만 나온다 — 프로토콜은 늘 열쇠를 준다.
  diskKey: string | null;
  settings: Settings;
};

// 개발 모드의 디스크 열쇠: 32바이트 0. 운영에서 호스트가 주는 값이 아니며 암호화의 의미가 없다.
export const DEV_DISK_KEY = 'A'.repeat(43);

// 개발 모드에서 값을 바꾸는 localStorage 항목. 값은 JSON `{ hostId?, subject?, displayName?, diskKey?, settings? }`이고
// `diskKey: null`은 암호화를 끈다(시험이 암호화 여부를 대조하는 데 쓴다).
export const DEV_OVERRIDE_KEY = 'sandboxer.development.launch';

const SUBJECT_PATTERN = /^[A-Za-z0-9_-]{1,128}$/;
const DISK_KEY_PATTERN = /^[A-Za-z0-9_-]{43}$/;

// 개발 모드의 실행 맥락. `stored`는 `DEV_OVERRIDE_KEY`에 든 글자다. 맞지 않는 칸은 무시하고 어느 칸인지 콘솔에 남긴다.
export function devContext(stored: string | null = null): LaunchContext {
  const context: LaunchContext = { mode: 'dev', hostId: 'dev', subject: 'dev', hostName: '', displayName: 'dev', diskKey: DEV_DISK_KEY, settings: {} };
  if (stored === null) return context;
  let given: unknown;
  try {
    given = JSON.parse(stored);
  } catch {
    console.warn('The development launch override is not valid JSON and was ignored');
    return context;
  }
  if (typeof given !== 'object' || given === null || Array.isArray(given)) {
    console.warn('The development launch override is not an object and was ignored');
    return context;
  }
  const o = given as Record<string, unknown>;
  const ignored: string[] = [];
  const take = <T>(name: string, ok: (value: unknown) => value is T, apply: (value: T) => void) => {
    if (!(name in o)) return;
    if (ok(o[name])) apply(o[name]);
    else ignored.push(name);
  };
  take('hostId', (v): v is string => typeof v === 'string' && HOST_ID_PATTERN.test(v), (v) => { context.hostId = v; });
  take('subject', (v): v is string => typeof v === 'string' && SUBJECT_PATTERN.test(v), (v) => { context.subject = v; context.displayName = v; });
  take('displayName', (v): v is string => typeof v === 'string' && v.length >= 1 && v.length <= 100, (v) => { context.displayName = v; });
  take('diskKey', (v): v is string | null => v === null || (typeof v === 'string' && DISK_KEY_PATTERN.test(v)), (v) => { context.diskKey = v; });
  take('settings', isSettings, (v) => { context.settings = v; });
  if (ignored.length) console.warn('The development launch override has invalid fields that were ignored', JSON.stringify(ignored));
  return context;
}

export type LaunchHash =
  | { kind: 'dev' }
  | { kind: 'start'; hostId: string }
  | { kind: 'return'; hostId: string; code: string; state: string }
  | { kind: 'invalid' };

// 주소 조각을 읽는다. 알 수 없는 조각은 `invalid`다(개발 모드로 넘기지 않는다).
export function parseLaunchHash(hash: string): LaunchHash {
  const raw = hash.startsWith('#') ? hash.slice(1) : hash;
  if (raw === '') return { kind: 'dev' };
  const params = new URLSearchParams(raw);
  const hostId = params.get('host');
  if (hostId === null) return { kind: 'dev' };
  if (!HOST_ID_PATTERN.test(hostId)) return { kind: 'invalid' };
  const code = params.get('code');
  const state = params.get('state');
  if (code === null && state === null) return { kind: 'start', hostId };
  if (code === null || state === null || !CODE_PATTERN.test(code) || !STATE_PATTERN.test(state)) return { kind: 'invalid' };
  return { kind: 'return', hostId, code, state };
}

export function randomState(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(32));
  return btoa(String.fromCharCode(...bytes)).replaceAll('+', '-').replaceAll('/', '_').replaceAll('=', '');
}

export type StateStore = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>;

export function saveState(store: StateStore, hostId: string, state: string, now = Date.now()) {
  store.setItem(STATE_KEY, JSON.stringify({ hostId, state, at: now }));
}

// 이 창에서 이 호스트의 요청을 이미 확인했는지. 새로고침·다시 열기는 같은 창이라 다시 묻지 않는다.
export function hasConsent(store: StateStore, hostId: string): boolean {
  return readConsent(store).includes(hostId);
}

// 이용자가 이 창에서 이 호스트의 요청을 확인했다고 남긴다.
export function saveConsent(store: StateStore, hostId: string) {
  const known = readConsent(store);
  if (!known.includes(hostId)) store.setItem(CONSENT_KEY, JSON.stringify([...known, hostId]));
}

function readConsent(store: StateStore): string[] {
  try {
    const value: unknown = JSON.parse(store.getItem(CONSENT_KEY) ?? '[]');
    return Array.isArray(value) ? value.filter((id): id is string => typeof id === 'string') : [];
  } catch {
    return [];
  }
}

// 저장한 state를 꺼내 지운다. 호스트 id와 state가 같고 너무 오래되지 않았을 때만 참이다.
export function takeState(store: StateStore, hostId: string, state: string, now = Date.now()): boolean {
  const raw = store.getItem(STATE_KEY);
  store.removeItem(STATE_KEY);
  if (raw === null) return false;
  try {
    const saved = JSON.parse(raw) as { hostId?: unknown; state?: unknown; at?: unknown };
    return saved.hostId === hostId && saved.state === state && typeof saved.at === 'number' && now - saved.at >= 0 && now - saved.at < STATE_MAX_AGE_MS;
  } catch {
    return false;
  }
}

// 호스트의 로그인 주소로 보낼 주소. 돌아올 곳은 이 페이지의 출처와 언어 경로뿐이다.
export function authorizeTarget(authorizeUrl: string, state: string, page: { origin: string; korean: boolean }): string {
  const url = new URL(authorizeUrl);
  url.searchParams.set('state', state);
  url.searchParams.set('redirect', page.origin + (page.korean ? '/ko/' : '/'));
  return url.href;
}

// 호스트 공개 정보(`GET /hosts/<id>`)의 모양을 확인한다.
export type PublicHost = { id: string; name: string; authorizeUrl: string; websocketUrl: string; proxySessions: boolean };

export function parsePublicHost(value: unknown, hostId: string): PublicHost | undefined {
  if (typeof value !== 'object' || value === null) return undefined;
  const v = value as Record<string, unknown>;
  if (v.id !== hostId || typeof v.name !== 'string' || v.name.length === 0 || v.name.length > 100) return undefined;
  if (typeof v.authorizeUrl !== 'string' || typeof v.websocketUrl !== 'string' || typeof v.proxySessions !== 'boolean') return undefined;
  try {
    const authorize = new URL(v.authorizeUrl);
    const socket = new URL(v.websocketUrl);
    if (!['https:', 'http:'].includes(authorize.protocol) || !['wss:', 'ws:'].includes(socket.protocol)) return undefined;
  } catch {
    return undefined;
  }
  return { id: hostId, name: v.name, authorizeUrl: v.authorizeUrl, websocketUrl: v.websocketUrl, proxySessions: v.proxySessions };
}
