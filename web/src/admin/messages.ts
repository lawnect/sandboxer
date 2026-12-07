import { ApiError } from './api';
import { translations } from './i18n.svelte';

// 서버가 돌려준 실패를 화면의 사람 말로 바꿉니다. 내부 코드·원인은 보이지 않고, 모르는 실패는 일반 안내로 보냅니다.
const t = translations({
  generic: 'Something went wrong. Please try again.',
  network: 'Unable to reach the server. Check your network connection and try again.',
  server: 'An internal server error occurred. Try again, or check the server logs if the issue persists.',
  unauthenticated: 'Your session has expired. Please sign in again.',
  refused: 'Request rejected. Reload the page and try again.',
  notFound: 'The requested item was not found. It may have been deleted.',
  tooLarge: 'Request payload is too large.',
  badRequest: 'Invalid request. Reload the page and try again.',
  invalidCredentials: 'Invalid username or password.',
  invalidSetupCode: 'Invalid setup code. Check the setup-code file on the server and try again.',
  rateLimited: (seconds: number) => seconds > 90 ? `Too many attempts. Try again in ${Math.ceil(seconds / 60)} minutes.` : 'Too many attempts. Try again in a minute.',
  currentPasswordWrong: 'Current password is incorrect.',
  passwordShort: (min: number) => `Password must be at least ${min} characters.`,
  passwordIsName: 'Password cannot be the same as the username.',
  required: 'This field is required.',
  tooLong: 'Value exceeds the maximum length.',
  badFormat: 'Contains unsupported characters.',
  duplicate: 'Duplicate entry.',
  tooMany: 'Maximum number of entries exceeded.',
  outOfRange: 'Value is out of the allowed range.',
  setupDone: 'An administrator account already exists. Please sign in.',
  nameTaken: 'An administrator with this username already exists.',
  hostIdTaken: 'A host with this ID already exists.',
  kidTaken: 'A key with this ID already exists for this host.',
  keyDuplicate: 'This public key is already registered under another key ID.',
  tooManyKeys: 'A host can have up to 20 keys.',
  selfDelete: 'You cannot delete your own account. Ask another administrator to remove it.',
  lastAdmin: 'Cannot delete the last remaining administrator.',
  lastPasswordAdmin: 'Cannot delete the last administrator with a local password.',
  passwordChangedConflict: 'Password was changed in another session. Reload and try again.',
  buildRunning: 'An image build is already in progress.',
  builderOff: 'Console image builds are disabled on this server.',
  shuttingDown: 'The server is shutting down.',
  originScheme: 'Origin must start with https://.',
  originPath: 'Enter an origin without a path (e.g., https://example.com).',
  originWildcard: 'Wildcards are not allowed. Enter each origin explicitly.',
  originPort: 'Port must be between 1 and 65535.',
  originHost: 'Invalid hostname. Use punycode for internationalized domain names.',
  originFormat: 'Enter a valid origin (e.g., https://example.com).',
  launchUrlFormat: 'Enter a valid URL without credentials or a #fragment.',
  launchUrlAuthorize: 'Authorize URL must start with https://.',
  launchUrlSocket: 'WebSocket URL must start with wss://.',
  launchUrlSite: 'URL origin must match one of the allowed origins above.',
  cidrInvalid: 'Enter a valid CIDR range (e.g., 203.0.113.0/24) or IP address.',
  cidrTooBroad: 'A CIDR range covering all addresses is not allowed.',
  portInvalid: 'Port must be a number between 1 and 65535.',
  portBlocked: 'This port is restricted for security reasons and cannot be allowed.',
  proxyScheme: 'Proxy URL must start with http://.',
  proxyPort: 'Include the proxy port (e.g., http://proxy.example:3128).',
  proxyInvalid: 'Enter a valid proxy URL without a path or credentials (e.g., http://proxy.example:3128).',
  keyFormat: 'Enter a valid public key in JWK or PEM format.',
  keyPrivate: 'Private keys are not allowed. Paste the public key only.',
  keyAlgorithm: 'Only Ed25519 (EdDSA) and P-256 (ES256) keys are supported.',
  keyUse: 'This key is not valid for signature verification.',
  kidMismatch: 'Key ID does not match the kid claim inside the key.',
  packageInvalid: (name: string) => name ? `"${name}" is not a valid package name.` : 'Invalid package name.',
  packageDuplicate: (name: string) => name ? `"${name}" is listed more than once.` : 'Duplicate package name.',
  packageTooLong: 'Package name exceeds the maximum length.',
  levelRange: 'Compression level must be between 1 and 22.',
  idRequired: 'Host ID is required.',
  idFormat: 'Use lowercase letters, digits, and hyphens (up to 63 characters; cannot start or end with a hyphen).',
  nameRequired: 'Name is required.',
  nameFormat: 'Name cannot start or end with spaces or contain control characters.',
  originsRequired: 'Add at least one allowed origin.',
  authorizeRequired: 'Authorize URL is required.',
  websocketRequired: 'WebSocket URL is required.',
  kidRequired: 'Key ID is required.',
  kidFormat: 'Use letters, digits, dots, colons, hyphens, or underscores (up to 128 characters).',
  keyRequired: 'Public key is required.',
  keyTooLong: 'Public key exceeds the maximum length.',
  portsRequired: 'Add at least one allowed port.',
  proxyUserFormat: 'Username cannot contain colons or control characters.',
  proxyPasswordFormat: 'Password cannot contain control characters.',
  ssoFromEnvironment: 'SSO is managed by environment variables and cannot be edited here.',
  invalidSso: 'Turning SSO on requires an https:// issuer URL, a client ID, and at least one allowed user or group.',
  invalidIssuer: 'Enter a valid https:// issuer URL.',
  providerUnreachable: 'Could not reach the OIDC provider.',
  passwordLoginDisabled: 'Password sign-in is disabled. Sign in with SSO.',
  ssoAccount: 'SSO-only accounts do not have a local password.',
}, {
  generic: '오류가 발생했습니다. 잠시 후 다시 시도해 주세요.',
  network: '서버에 연결할 수 없습니다. 네트워크 상태를 확인한 뒤 다시 시도해 주세요.',
  server: '서버 오류가 발생했습니다. 잠시 후 다시 시도하거나 서버 로그를 확인해 주세요.',
  unauthenticated: '세션이 만료되었습니다. 다시 로그인해 주세요.',
  refused: '요청이 거부되었습니다. 페이지를 새로고침한 뒤 다시 시도해 주세요.',
  notFound: '요청한 항목을 찾을 수 없습니다. 이미 삭제되었을 수 있습니다.',
  tooLarge: '요청 크기가 제한을 초과했습니다.',
  badRequest: '잘못된 요청입니다. 페이지를 새로고침한 뒤 다시 시도해 주세요.',
  invalidCredentials: '아이디 또는 비밀번호가 올바르지 않습니다.',
  invalidSetupCode: '설정 코드가 올바르지 않습니다. 서버의 setup-code 파일에서 다시 확인해 주세요.',
  rateLimited: (seconds: number) => seconds > 90 ? `요청이 너무 많습니다. 약 ${Math.ceil(seconds / 60)}분 후 다시 시도해 주세요.` : '요청이 너무 많습니다. 1분 후 다시 시도해 주세요.',
  currentPasswordWrong: '현재 비밀번호가 일치하지 않습니다.',
  passwordShort: (min: number) => `비밀번호는 ${min}자 이상이어야 합니다.`,
  passwordIsName: '비밀번호는 사용자 이름과 같을 수 없습니다.',
  required: '필수 입력 항목입니다.',
  tooLong: '최대 길이를 초과했습니다.',
  badFormat: '허용되지 않는 문자가 포함되어 있습니다.',
  duplicate: '중복된 항목입니다.',
  tooMany: '허용된 최대 항목 수를 초과했습니다.',
  outOfRange: '허용 범위를 벗어난 값입니다.',
  setupDone: '이미 관리자 계정이 존재합니다. 로그인해 주세요.',
  nameTaken: '이미 사용 중인 관리자 이름입니다.',
  hostIdTaken: '이미 존재하는 호스트 ID입니다.',
  kidTaken: '이 호스트에 동일한 키 ID가 이미 존재합니다.',
  keyDuplicate: '동일한 공개 키가 다른 키 ID로 이미 등록되어 있습니다.',
  tooManyKeys: '호스트당 공개 키는 최대 20개까지 등록할 수 있습니다.',
  selfDelete: '현재 로그인한 계정은 직접 삭제할 수 없습니다. 다른 관리자에게 요청해 주세요.',
  lastAdmin: '마지막 남은 관리자 계정은 삭제할 수 없습니다.',
  lastPasswordAdmin: '로컬 비밀번호가 설정된 마지막 관리자는 삭제할 수 없습니다.',
  passwordChangedConflict: '다른 세션에서 비밀번호가 이미 변경되었습니다. 새로고침한 뒤 다시 시도해 주세요.',
  buildRunning: '이미지 빌드가 이미 진행 중입니다.',
  builderOff: '이 서버에서는 콘솔 이미지 빌드가 비활성화되어 있습니다.',
  shuttingDown: '서버가 종료 중입니다.',
  originScheme: '출처는 https://로 시작해야 합니다.',
  originPath: '경로 없이 출처만 입력해 주세요. (예: https://example.com)',
  originWildcard: '와일드카드는 사용할 수 없습니다. 각 출처를 직접 입력해 주세요.',
  originPort: '포트 번호는 1~65535 사이여야 합니다.',
  originHost: '올바른 호스트 이름이 아닙니다. 다국어 도메인은 퓨니코드(Punycode)로 입력해 주세요.',
  originFormat: '올바른 출처 형식으로 입력해 주세요. (예: https://example.com)',
  launchUrlFormat: '올바른 URL 형식이 아닙니다. 인증 정보나 프래그먼트(#) 없이 입력해 주세요.',
  launchUrlAuthorize: '인증 URL은 https://로 시작해야 합니다.',
  launchUrlSocket: 'WebSocket URL은 wss://로 시작해야 합니다.',
  launchUrlSite: '위에서 등록한 허용 출처에 속한 URL이어야 합니다.',
  cidrInvalid: '올바른 CIDR 대역(예: 203.0.113.0/24) 또는 단일 IP 주소를 입력해 주세요.',
  cidrTooBroad: '모든 IP를 포함하는 대역은 지정할 수 없습니다.',
  portInvalid: '포트는 1~65535 사이의 숫자여야 합니다.',
  portBlocked: '보안상 제한된 포트는 허용할 수 없습니다.',
  proxyScheme: '프록시 URL은 http://로 시작해야 합니다.',
  proxyPort: '포트 번호를 포함해 입력해 주세요. (예: http://proxy.example:3128)',
  proxyInvalid: '경로나 인증 정보 없이 프록시 URL만 입력해 주세요. (예: http://proxy.example:3128)',
  keyFormat: 'JWK 또는 PEM 형식의 공개 키를 입력해 주세요.',
  keyPrivate: '개인 키는 등록할 수 없습니다. 공개 키만 붙여넣어 주세요.',
  keyAlgorithm: 'Ed25519(EdDSA) 및 P-256(ES256) 키만 지원합니다.',
  keyUse: '서명 검증용으로 사용할 수 없는 키입니다.',
  kidMismatch: '키 ID가 공개 키 내부의 kid 값과 일치하지 않습니다.',
  packageInvalid: (name: string) => name ? `"${name}"은(는) 유효한 패키지 이름이 아닙니다.` : '유효한 패키지 이름이 아닙니다.',
  packageDuplicate: (name: string) => name ? `"${name}"이(가) 중복되었습니다.` : '중복된 패키지 이름입니다.',
  packageTooLong: '패키지 이름이 너무 깁니다.',
  levelRange: '압축 레벨은 1~22 사이여야 합니다.',
  idRequired: '호스트 ID를 입력해 주세요.',
  idFormat: '영문 소문자, 숫자, 하이픈만 최대 63자까지 사용할 수 있으며, 하이픈으로 시작하거나 끝날 수 없습니다.',
  nameRequired: '이름을 입력해 주세요.',
  nameFormat: '이름 앞뒤에 공백이나 제어 문자를 포함할 수 없습니다.',
  originsRequired: '허용 출처를 하나 이상 추가해 주세요.',
  authorizeRequired: '인증 URL을 입력해 주세요.',
  websocketRequired: 'WebSocket URL을 입력해 주세요.',
  kidRequired: '키 ID를 입력해 주세요.',
  kidFormat: '영문, 숫자, 점(.), 콜론(:), 하이픈(-), 밑줄(_)만 최대 128자까지 사용할 수 있습니다.',
  keyRequired: '공개 키를 입력해 주세요.',
  keyTooLong: '공개 키 길이가 제한을 초과했습니다.',
  portsRequired: '허용 포트를 하나 이상 추가해 주세요.',
  proxyUserFormat: '사용자 이름에 콜론(:)이나 제어 문자를 포함할 수 없습니다.',
  proxyPasswordFormat: '비밀번호에 제어 문자를 포함할 수 없습니다.',
  ssoFromEnvironment: 'SSO 설정은 환경 변수로 관리되어 콘솔에서 수정할 수 없습니다.',
  invalidSso: 'SSO를 활성화하려면 https:// 발급자 URL, 클라이언트 ID, 허용 사용자 또는 허용 그룹이 1개 이상 필요합니다.',
  invalidIssuer: '유효한 https:// 발급자 URL을 입력해 주세요.',
  providerUnreachable: 'OIDC 공급자에 연결할 수 없습니다.',
  passwordLoginDisabled: '비밀번호 로그인이 비활성화되어 있습니다. SSO로 로그인해 주세요.',
  ssoAccount: 'SSO 전용 계정은 로컬 비밀번호를 변경할 수 없습니다.',
});

const invalidReasons: Record<string, (field: string, values: string[] | undefined) => string> = {
  required: () => t().required,
  too_long: (field) => /^(debian|pip|npm)\[/.test(field) ? t().packageTooLong : t().tooLong,
  bad_format: () => t().badFormat,
  duplicate: () => t().duplicate,
  too_many: () => t().tooMany,
  out_of_range: (field) => field === 'level' ? t().levelRange : t().outOfRange,
  password_short: () => t().passwordShort(12),
  password_is_name: () => t().passwordIsName,
  current_password_wrong: () => t().currentPasswordWrong,
  origin_scheme: () => t().originScheme,
  origin_path: () => t().originPath,
  origin_wildcard: () => t().originWildcard,
  origin_port: () => t().originPort,
  origin_host: () => t().originHost,
  origin_format: () => t().originFormat,
  launch_url_format: () => t().launchUrlFormat,
  launch_url_scheme: (field) => field === 'websocketUrl' ? t().launchUrlSocket : t().launchUrlAuthorize,
  launch_url_origin: () => t().launchUrlSite,
  cidr_invalid: () => t().cidrInvalid,
  cidr_too_broad: () => t().cidrTooBroad,
  port_invalid: () => t().portInvalid,
  port_blocked: () => t().portBlocked,
  proxy_url_scheme: () => t().proxyScheme,
  proxy_url_port: () => t().proxyPort,
  proxy_url_invalid: () => t().proxyInvalid,
  key_format: () => t().keyFormat,
  key_private: () => t().keyPrivate,
  key_algorithm: () => t().keyAlgorithm,
  key_use: () => t().keyUse,
  kid_mismatch: () => t().kidMismatch,
  invalid_sso: () => t().invalidSso,
  invalid_issuer: () => t().invalidIssuer,
};

const conflictReasons: Record<string, () => string> = {
  setup_done: () => t().setupDone,
  name_taken: () => t().nameTaken,
  host_id_taken: () => t().hostIdTaken,
  kid_taken: () => t().kidTaken,
  key_duplicate: () => t().keyDuplicate,
  too_many_keys: () => t().tooManyKeys,
  self_delete: () => t().selfDelete,
  last_admin: () => t().lastAdmin,
  last_password_admin: () => t().lastPasswordAdmin,
  password_changed: () => t().passwordChangedConflict,
  build_running: () => t().buildRunning,
  builder_off: () => t().builderOff,
  shutting_down: () => t().shuttingDown,
  sso_from_environment: () => t().ssoFromEnvironment,
  sso_account: () => t().ssoAccount,
};

/**
 * 실패를 사람 말로 바꿉니다. `values`는 목록 입력(패키지 이름처럼 `debian[3]` 위치를 가리키는 오류)의 값들이며,
 * 서버가 가리킨 위치의 이름을 문구에 넣는 데 씁니다.
 */
export function explain(error: unknown, values?: string[]): string {
  if (!(error instanceof ApiError)) return t().generic;
  switch (error.code) {
    case 'network': return t().network;
    case 'unauthenticated': return t().unauthenticated;
    case 'csrf':
    case 'forbidden_origin': return t().refused;
    case 'not_found': return t().notFound;
    case 'too_large': return t().tooLarge;
    case 'bad_request':
    case 'unsupported_media_type': return t().badRequest;
    case 'invalid_credentials': return t().invalidCredentials;
    case 'invalid_setup_code': return t().invalidSetupCode;
    case 'password_login_disabled': return t().passwordLoginDisabled;
    case 'provider_unreachable': return t().providerUnreachable;
    case 'rate_limited': return t().rateLimited(error.retryAfter);
    case 'conflict': return (conflictReasons[error.reason] ?? (() => t().generic))();
    case 'invalid_value': return invalidValue(error, values);
    case 'internal': return t().server;
    default: return error.status >= 500 ? t().server : t().generic;
  }
}

// 입력칸에 따라 말이 달라지는 경우(ID·이름·키 ID·공개 키)를 먼저 처리합니다.
function specific(field: string, reason: string): string | undefined {
  const name = fieldName(field);
  if (name === 'id') return reason === 'required' ? t().idRequired : reason === 'bad_format' ? t().idFormat : undefined;
  if (name === 'name') return reason === 'required' ? t().nameRequired : reason === 'bad_format' ? t().nameFormat : undefined;
  if (name === 'origins') return reason === 'required' ? t().originsRequired : undefined;
  if (name === 'authorizeUrl') return reason === 'required' ? t().authorizeRequired : undefined;
  if (name === 'websocketUrl') return reason === 'required' ? t().websocketRequired : undefined;
  if (name === 'kid') return reason === 'required' ? t().kidRequired : reason === 'bad_format' ? t().kidFormat : undefined;
  if (name === 'ports') return reason === 'required' ? t().portsRequired : undefined;
  if (name === 'proxyUser') return reason === 'bad_format' ? t().proxyUserFormat : undefined;
  if (name === 'proxyPassword') return reason === 'bad_format' ? t().proxyPasswordFormat : undefined;
  if (name === 'publicKey') return reason === 'required' ? t().keyRequired : reason === 'too_long' ? t().keyTooLong : undefined;
  return undefined;
}

function invalidValue(error: ApiError, values?: string[]): string {
  const message = invalidMessage(error, values);
  // 목록 입력(주소·대역·포트)은 서버가 가리킨 위치의 값을 앞에 붙여 어느 항목인지 알려 줍니다.
  const at = /^(origins|deniedCidrs|allowedPorts)\[(\d+)\]$/.exec(error.field);
  const value = at ? values?.[Number(at[2])] : undefined;
  return value ? `${value}: ${message}` : message;
}

function invalidMessage(error: ApiError, values?: string[]): string {
  const direct = specific(error.field, error.reason);
  if (direct) return direct;
  const match = /^(debian|pip|npm)\[(\d+)\]$/.exec(error.field);
  if (match && (error.reason === 'bad_format' || error.reason === 'duplicate')) {
    const name = values?.[Number(match[2])] ?? '';
    return error.reason === 'duplicate' ? t().packageDuplicate(name) : t().packageInvalid(name);
  }
  return (invalidReasons[error.reason] ?? (() => t().generic))(error.field, values);
}

export type FieldName = 'id' | 'name' | 'origins' | 'authorizeUrl' | 'websocketUrl' | 'kid' | 'publicKey' | 'password' | 'currentPassword' | 'proxyUrl' | 'proxyUser' | 'proxyPassword' | 'cidrs' | 'ports' | 'limits' | 'software' | '';

// 서버가 가리킨 위치(origins[2], keys[0].publicKey 등)를 화면의 입력칸 이름으로 바꿉니다.
export function fieldName(field: string): FieldName {
  if (/^origins(\[\d+\])?$/.test(field)) return 'origins';
  if (field === 'authorizeUrl' || field === 'websocketUrl') return field;
  if (/(^|\.)kid$/.test(field)) return 'kid';
  if (/(^|\.)publicKey$/.test(field)) return 'publicKey';
  if (field === 'id' || field === 'name') return field;
  if (field === 'password' || field === 'newPassword') return 'password';
  if (field === 'currentPassword') return 'currentPassword';
  if (field === 'upstreamProxy.url') return 'proxyUrl';
  if (field === 'upstreamProxy.username') return 'proxyUser';
  if (field === 'upstreamProxy.password') return 'proxyPassword';
  if (/^deniedCidrs/.test(field)) return 'cidrs';
  if (/^allowedPorts/.test(field)) return 'ports';
  if (/^max/.test(field)) return 'limits';
  if (/^(debian|pip|npm)/.test(field)) return 'software';
  return '';
}

// 입력칸 아래에 붙일 수 있는 오류인지(서버가 입력값을 가리켰는지) 알려 줍니다.
export function fieldOf(error: unknown): FieldName {
  return error instanceof ApiError && error.code === 'invalid_value' ? fieldName(error.field) : '';
}
