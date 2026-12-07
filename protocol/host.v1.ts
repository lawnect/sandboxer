// 공개 호스트 프로토콜 1판: 메시지 형식, 검증, 에이전트 동작의 인자·결과 형식.
// 기계가 읽는 형태는 host.v1.schema.json이고, 이 파일과 어긋나지 않는지 시험이 본다.
// 페이지(web/)와 참고 SDK(sdk/)가 같이 쓴다. 호스트 앱은 SDK를 쓰거나 이 형식을 직접 구현한다.

export const PROTOCOL_VERSION = 1;
// WebSocket 메시지 하나의 최대 크기(바이트). 넘으면 연결을 닫는다.
export const MAX_MESSAGE_BYTES = 8 * 1024 * 1024;
// 요청 하나가 실을 수 있는 입력(파일 쓰기 본문)의 원본 최대 크기. 이보다 큰 파일은 `append`로 나눠 쓴다.
export const MAX_INPUT_BYTES = 4 * 1024 * 1024;
// 진행 이벤트 하나의 데이터 조각 원본 크기. 게스트 에이전트의 조각과 같다.
export const CHUNK_BYTES = 48 * 1024;

export type Control = 'user' | 'agent';
export type Visibility = 'visible' | 'hidden' | 'frozen';
export type Capability = 'exec' | 'files' | 'browser' | 'control';

export const CAPABILITIES: readonly Capability[] = ['exec', 'files', 'browser', 'control'];

// 호스트가 거절하는 이유. 페이지는 이 코드를 사람이 읽는 문장으로 바꿔 보여 준다.
export type RejectReason = 'invalid_code' | 'unsupported_version' | 'invalid_resume' | 'unavailable';
export const REJECT_REASONS: readonly RejectReason[] = ['invalid_code', 'unsupported_version', 'invalid_resume', 'unavailable'];

// 설정 값의 범위와 기본값. 페이지는 호스트가 보낸 값을 그대로 쓰므로 범위는 프로토콜이 정한다(JSON Schema와 같다).
export const SYNC_INTERVAL_SECONDS = { min: 2, max: 600, default: 15 } as const;
export const DISK_SIZE_MIB = { min: 1024, max: 65536, default: 4096 } as const;

export type Settings = {
  // 호스트 관리자가 정한 꾸러미 목록. 이미지에 없는 것만 시작 전에 설치한다. AI는 이 목록을 바꿀 수 없다.
  packages?: { debian?: string[]; pip?: string[]; npm?: string[] };
  // 사이트 로그인 유지. 켜면 브라우저 프로필이 데이터 디스크에 남아 다시 열어도 로그인이 유지된다. 기본 끔(메모리에만 둔다).
  keepLogins?: boolean;
  // 게스트의 쓰기를 브라우저 저장소에 반영하는 주기(초). 탭이 죽을 때 잃을 수 있는 시간의 상한이다.
  syncIntervalSeconds?: number;
  // 데이터 디스크 크기 상한(MiB). 늘릴 수만 있고 줄일 수 없다. 쓴 블록만 저장하므로 크게 잡아도 쓰기 전에는 저장 공간을 쓰지 않는다.
  diskSizeMiB?: number;
};

// 호스트 앱이 보낼 수 있는 에이전트 동작. 게스트 에이전트의 동작 가운데 AI에게 열어 두는 것만이다.
export const HOST_OPS = [
  'session.status',
  'exec.start',
  'files.read', 'files.write', 'files.list', 'files.stat', 'files.mkdir', 'files.remove', 'files.rename',
  'browser.tabs.list', 'browser.tabs.new', 'browser.tabs.close', 'browser.tabs.activate',
  'browser.navigate', 'browser.back', 'browser.forward', 'browser.reload',
  'browser.screenshot', 'browser.read', 'browser.click', 'browser.type', 'browser.fill', 'browser.key', 'browser.scroll',
] as const;
export type HostOp = (typeof HOST_OPS)[number];

// 요청이 어느 기능에 속하는지(hello의 capabilities와 맞춘다).
export function capabilityOf(op: string): Capability | undefined {
  if (op === 'exec.start') return 'exec';
  if (op.startsWith('files.')) return 'files';
  if (op.startsWith('browser.')) return 'browser';
  return undefined;
}

// 요청이 실패했을 때의 코드. 앞의 것은 게스트 에이전트가 내는 코드 그대로이고, 뒤의 것은 페이지와 SDK가 만든다.
export const ERROR_CODES = [
  'bad_request', 'unknown_op', 'busy', 'not_found', 'permission_denied', 'exists', 'is_directory', 'not_directory',
  'invalid_path', 'too_large', 'io_error', 'timeout', 'cancelled', 'protocol', 'exec_failed',
  'browser_unavailable', 'browser_error', 'not_allowed', 'stale_ref', 'not_visible', 'internal', 'exited',
  'not_ready', 'connection_lost', 'session_closed',
] as const;
export type ErrorCode = (typeof ERROR_CODES)[number];

export type ErrorBody = { code: ErrorCode; message: string };

// 세션을 끝내는 이유. 짧은 소문자 식별자이며 모르는 값은 일반 문장으로 보인다.
export type ClosedReason = string;
export const CLOSED_REASON_PATTERN = /^[a-z][a-z0-9_]{0,31}$/;

// --- 메시지 ---

export type Hello = { t: 'hello'; protocolVersion: number; code: string; capabilities: Capability[] };
export type Resume = { t: 'resume'; protocolVersion: number; resumeToken: string };
export type Ready = { t: 'ready' };
export type StateMessage = { t: 'state'; control: Control; visibility: Visibility };
export type Progress = { t: 'progress'; id: number; name: string; data?: Record<string, unknown> };
export type ResultOk = { t: 'result'; id: number; ok: true; result: Record<string, unknown> };
export type ResultFail = { t: 'result'; id: number; ok: false; error: ErrorBody };
export type ProxyGrantRequest = { t: 'proxyGrantRequest' };
export type Closed = { t: 'closed'; reason: ClosedReason };

export type PageMessage = Hello | Resume | Ready | StateMessage | Progress | ResultOk | ResultFail | ProxyGrantRequest | Closed;

export type Welcome = {
  t: 'welcome';
  protocolVersion: number;
  sessionId: string;
  subject: string;
  displayName: string;
  proxyGrant: string;
  resumeToken: string;
  diskKey: string;
  settings: Settings;
};
export type Reject = { t: 'reject'; reason: RejectReason };
export type Resumed = { t: 'resumed'; resumeToken: string };
export type Request = { t: 'request'; id: number; op: HostOp; args: Record<string, unknown>; input?: string };
export type Cancel = { t: 'cancel'; id: number };
export type ProxyGrant = { t: 'proxyGrant'; proxyGrant: string };

export type HostMessage = Welcome | Reject | Resumed | Request | Cancel | ProxyGrant | Closed;

export type PageMessageType = PageMessage['t'];
export type HostMessageType = HostMessage['t'];

// --- 검증 ---

type Check = (value: unknown) => boolean;
type Spec = { required: Record<string, Check>; optional?: Record<string, Check> };

const isObject = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null && !Array.isArray(v);
const text = (max: number): Check => (v) => typeof v === 'string' && v.length > 0 && v.length <= max;
const integer = (min: number, max: number): Check => (v) => Number.isInteger(v) && (v as number) >= min && (v as number) <= max;
const oneOf = (...values: readonly string[]): Check => (v) => typeof v === 'string' && values.includes(v);
const listOf = (item: Check, max: number): Check => (v) => Array.isArray(v) && v.length <= max && v.every(item);
const BASE64 = /^[A-Za-z0-9+/]*={0,2}$/;
const base64 = (maxBytes: number): Check => (v) => typeof v === 'string' && v.length <= Math.ceil(maxBytes / 3) * 4 && v.length % 4 === 0 && BASE64.test(v);
const token = (v: unknown) => typeof v === 'string' && /^[A-Za-z0-9_-]{16,512}$/.test(v);
const jwt = (v: unknown) => typeof v === 'string' && v.length <= 8192 && /^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$/.test(v);
const opaque = (v: unknown) => typeof v === 'string' && /^[A-Za-z0-9_-]{1,128}$/.test(v);
const requestId = integer(1, Number.MAX_SAFE_INTEGER);
const plain: Check = isObject;
const reason: Check = (v) => typeof v === 'string' && CLOSED_REASON_PATTERN.test(v);
const packageNames: Check = (v) => listOf(text(128), 500)(v);
const packageLists: Check = (v) => isObject(v) && Object.entries(v).every(([list, names]) => ['debian', 'pip', 'npm'].includes(list) && packageNames(names));
const settingFields: Record<keyof Settings, Check> = {
  packages: packageLists,
  keepLogins: (v) => typeof v === 'boolean',
  syncIntervalSeconds: integer(SYNC_INTERVAL_SECONDS.min, SYNC_INTERVAL_SECONDS.max),
  diskSizeMiB: integer(DISK_SIZE_MIB.min, DISK_SIZE_MIB.max),
};
const settings: Check = (v) => isObject(v) && Object.entries(v).every(([key, value]) => Object.hasOwn(settingFields, key) && settingFields[key as keyof Settings](value));

// 값이 `Settings`의 모양과 범위에 맞는지 본다. 개발 모드의 덮어쓰기 값처럼 프로토콜 밖에서 온 설정도 같은 규칙으로 거른다.
export function isSettings(value: unknown): value is Settings {
  return settings(value);
}
const errorBody: Check = (v) => isObject(v) && oneOf(...ERROR_CODES)(v.code) && typeof v.message === 'string' && v.message.length <= 4096 && Object.keys(v).length === 2;

// 페이지가 호스트로 보내는 메시지의 필드 표. `t`는 모든 메시지에 있다.
export const PAGE_MESSAGES: Record<PageMessageType, Spec> = {
  hello: { required: { protocolVersion: integer(1, 1000), code: text(512), capabilities: listOf(oneOf(...CAPABILITIES), 16) } },
  resume: { required: { protocolVersion: integer(1, 1000), resumeToken: token } },
  ready: { required: {} },
  state: { required: { control: oneOf('user', 'agent'), visibility: oneOf('visible', 'hidden', 'frozen') } },
  progress: { required: { id: requestId, name: text(32) }, optional: { data: plain } },
  result: { required: { id: requestId, ok: (v) => typeof v === 'boolean' }, optional: { result: plain, error: errorBody } },
  proxyGrantRequest: { required: {} },
  closed: { required: { reason } },
};

// 호스트가 페이지로 보내는 메시지의 필드 표.
export const HOST_MESSAGES: Record<HostMessageType, Spec> = {
  welcome: {
    required: {
      protocolVersion: integer(1, 1000), sessionId: opaque, subject: opaque, displayName: (v) => typeof v === 'string' && v.length >= 1 && v.length <= 100,
      proxyGrant: jwt, resumeToken: token, diskKey: (v) => typeof v === 'string' && /^[A-Za-z0-9_-]{43}$/.test(v), settings,
    },
  },
  reject: { required: { reason: oneOf(...REJECT_REASONS) } },
  resumed: { required: { resumeToken: token } },
  request: { required: { id: requestId, op: oneOf(...HOST_OPS), args: plain }, optional: { input: base64(MAX_INPUT_BYTES) } },
  cancel: { required: { id: requestId } },
  proxyGrant: { required: { proxyGrant: jwt } },
  closed: { required: { reason } },
};

export type Parsed<T> = { ok: true; message: T } | { ok: false; error: string };

function parse<T>(raw: unknown, table: Record<string, Spec>, label: string): Parsed<T> {
  let value = raw;
  if (typeof raw === 'string') {
    if (raw.length > MAX_MESSAGE_BYTES) return { ok: false, error: label + ' message is larger than ' + MAX_MESSAGE_BYTES + ' bytes' };
    try { value = JSON.parse(raw); } catch { return { ok: false, error: label + ' message is not valid JSON' }; }
  }
  if (!isObject(value)) return { ok: false, error: label + ' message is not a JSON object' };
  const type = value.t;
  if (typeof type !== 'string' || !Object.hasOwn(table, type)) return { ok: false, error: 'unknown ' + label + ' message type' };
  const spec = table[type];
  const known = new Set(['t', ...Object.keys(spec.required), ...Object.keys(spec.optional ?? {})]);
  for (const key of Object.keys(value)) {
    if (!known.has(key)) return { ok: false, error: type + ' has an unknown field "' + key.slice(0, 40) + '"' };
  }
  for (const [key, check] of Object.entries(spec.required)) {
    if (!(key in value) || !check(value[key])) return { ok: false, error: type + ' has a missing or invalid "' + key + '"' };
  }
  for (const [key, check] of Object.entries(spec.optional ?? {})) {
    if (key in value && !check(value[key])) return { ok: false, error: type + ' has an invalid "' + key + '"' };
  }
  // result는 ok에 따라 result와 error 가운데 하나만 있어야 한다.
  if (type === 'result') {
    if (value.ok === true && !('result' in value && !('error' in value))) return { ok: false, error: 'result needs "result" and no "error" when ok' };
    if (value.ok === false && !('error' in value && !('result' in value))) return { ok: false, error: 'result needs "error" and no "result" when not ok' };
  }
  return { ok: true, message: value as T };
}

// 페이지가 보낸 것(호스트가 받는 것)을 검증한다. 문자열이면 JSON으로 읽는다.
export function parsePageMessage(raw: unknown): Parsed<PageMessage> {
  return parse<PageMessage>(raw, PAGE_MESSAGES, 'page');
}

// 호스트가 보낸 것(페이지가 받는 것)을 검증한다.
export function parseHostMessage(raw: unknown): Parsed<HostMessage> {
  return parse<HostMessage>(raw, HOST_MESSAGES, 'host');
}

// --- 에이전트 동작의 인자와 결과(게스트 에이전트의 형식과 같다) ---

export type ExecArgs = {
  argv?: string[];
  shell?: string;
  cwd?: string;
  env?: Record<string, string>;
  input?: string;
  inputBase64?: string;
  timeoutSeconds?: number;
  maxOutputBytes?: number;
};

export type ExecResult = {
  pid: number;
  exitCode: number | null;
  signal: string | null;
  timedOut: boolean;
  truncated: boolean;
  killed: boolean;
  durationMs: number;
  stdoutBytes: number;
  stderrBytes: number;
};

export type FileInfo = { name?: string; path?: string; type: 'file' | 'dir' | 'symlink' | 'other'; size: number; mode: number; modified: number; target?: string };

export type Tab = { id: string; url: string; title: string; active: boolean };

export type ReadNode = {
  ref?: string; role: string; name?: string; value?: string; url?: string; level?: number;
  focused?: boolean; checked?: boolean; disabled?: boolean; expanded?: boolean; selected?: boolean; required?: boolean; readonly?: boolean;
};

export type PageRead = { tab: string; url: string; title: string; nodes: ReadNode[]; truncated: boolean };
export type PageState = { tab: string; url: string; title: string; loaded: boolean; download?: boolean };
export type WaitOptions = { tab?: string; waitUntil?: 'load' | 'domcontentloaded' | 'networkidle' | 'none'; timeoutSeconds?: number };
