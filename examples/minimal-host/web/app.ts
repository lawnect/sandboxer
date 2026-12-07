// 최소 호스트의 화면 두 개.
//   - 이용자 화면(`/`): 로그인, 가운데 큰 [샌드박스 시작]과 켜져 있을 때의 상태 한 줄. 이용자가 할 일만 둔다.
//   - 개발자 도구(`/developer`): AI 에이전트가 호스트 서버에서 보낼 요청(명령·파일·브라우저)을 손으로 보내 보는 시험 화면.
// 서버가 받은 글(명령 출력, 파일 이름, 오류)은 모두 textContent로만 넣는다.
type Config = { hostId: string; hostName: string; sandboxUrl: string };
type ApiError = { error?: { code?: string; message?: string } };
type State = 'none' | 'agent' | 'user' | 'offline';

const korean = navigator.language.startsWith('ko');
const text = korean
  ? {
      signIn: '로그인', name: '사용자 이름', hint: '데모 환경이므로 비밀번호 없이 이름만으로 로그인합니다.', signOut: '로그아웃',
      open: '샌드박스 시작',
      state: { none: '꺼짐', agent: 'AI 사용 중', user: '직접 조작 중', offline: '연결 끊김' },
      note: {
        none: '', agent: '다른 창에서 실행 중입니다.',
        user: '샌드박스 창에서 [AI에게 제어 넘기기]를 누르면 AI 작업이 재개됩니다.',
        offline: '샌드박스 창과의 연결이 끊어졌습니다.',
      },
      console: '개발자 도구', consoleHint: '호스트 서버에서 활성 샌드박스 세션으로 에이전트 요청을 직접 테스트합니다.',
      back: '샌드박스 화면으로',
      execTitle: '명령 실행', filesTitle: '파일 조회', browserTitle: '브라우저 제어',
      command: '명령어', run: '실행', folder: '경로', list: '조회', address: 'URL', go: 'URL 열기', shot: '스크린샷',
      exit: '종료 코드', failed: '요청에 실패했습니다.', working: '샌드박스 응답 대기 중…',
    }
  : {
      signIn: 'Sign in', name: 'Username', hint: 'Demo mode: sign in with any username, no password required.', signOut: 'Sign out',
      open: 'Start sandbox',
      state: { none: 'Off', agent: 'AI active', user: 'You have control', offline: 'Disconnected' },
      note: {
        none: '', agent: 'Running in another window.',
        user: 'Click Return to AI in the sandbox window to resume automation.',
        offline: 'Connection to the sandbox window was lost.',
      },
      console: 'Developer tools', consoleHint: 'Send host-side agent requests directly to the active sandbox session.',
      back: 'Back to sandbox',
      execTitle: 'Execute command', filesTitle: 'List files', browserTitle: 'Control browser',
      command: 'Command', run: 'Run', folder: 'Path', list: 'List files', address: 'URL', go: 'Open URL', shot: 'Take screenshot',
      exit: 'Exit code', failed: 'Request failed.', working: 'Waiting for sandbox…',
    };

const view = document.body.dataset.view === 'developer' ? 'developer' : 'home';
const $ = <T extends HTMLElement>(id: string) => document.getElementById(id) as T;
const find = <T extends HTMLElement>(id: string) => document.getElementById(id) as T | null;
document.documentElement.lang = korean ? 'ko' : 'en';

// 두 화면에 있는 요소만 글을 바꾼다(없는 id는 건너뛴다).
const label: Record<string, string> = {
  'signin-title': text.signIn, 'signin-hint': text.hint, 'username-label': text.name, 'signin-button': text.signIn, 'signin-link': text.signIn, 'sign-out': text.signOut,
  open: text.open,
  'console-title': text.console, 'console-hint': text.consoleHint, 'back-link': text.back,
  'exec-title': text.execTitle, 'files-title': text.filesTitle, 'browser-title': text.browserTitle,
  'command-label': text.command, 'exec-button': text.run, 'path-label': text.folder, 'files-button': text.list,
  'address-label': text.address, 'go-button': text.go, 'shot-button': text.shot,
};
for (const [id, value] of Object.entries(label)) { const element = find(id); if (element) element.textContent = value; }

async function call<T>(path: string, init?: { method: string; body?: unknown }): Promise<{ ok: true; body: T } | { ok: false; status: number; message: string }> {
  let response: Response;
  try {
    response = await fetch(path, {
      method: init?.method ?? 'GET',
      headers: init?.body === undefined ? undefined : { 'Content-Type': 'application/json' },
      body: init?.body === undefined ? undefined : JSON.stringify(init.body),
    });
  } catch {
    return { ok: false, status: 0, message: text.failed };
  }
  if (response.ok) return { ok: true, body: (await response.json()) as T };
  let message = text.failed;
  try { message = ((await response.json()) as ApiError).error?.message ?? message; } catch { /* 본문이 없다. */ }
  return { ok: false, status: response.status, message };
}

const show = (id: string, visible: boolean) => { const element = find(id); if (element) element.hidden = !visible; };
const fail = (message: string) => { $('error').textContent = message; };

let config: Config;
let timer: ReturnType<typeof setInterval> | undefined;

// 호스트 서버가 아는 세션 상태를 배지와 안내에 옮긴다. 열기 단추는 늘 둔다: 창이 멈췄거나 잃어버렸을 때 다시 열어야 한다
// (응답하는 창이 있으면 새 창은 그 창에 세션을 넘기고 닫히고, 응답이 없으면 새 창이 넘겨받는다).
async function refreshState() {
  const result = await call<{ state: 'none' | 'ready'; control?: 'user' | 'agent'; connected?: boolean }>('/api/sandbox');
  if (!result.ok) {
    if (result.status === 401) {
      if (timer !== undefined) { clearInterval(timer); timer = undefined; }
      show('signin', true); show('workspace', false); show('account', false);
    }
    return;
  }
  const body = result.body;
  const state: State = body.state === 'none' ? 'none' : !body.connected ? 'offline' : body.control === 'user' ? 'user' : 'agent';
  $('sandbox-state').dataset.state = state;
  $('state-label').textContent = text.state[state];
  const note = find('state-note');
  if (note) { note.textContent = text.note[state]; note.hidden = !text.note[state]; }
}

async function start() {
  const me = await call<{ user: { name: string } | null }>('/api/me');
  const known = await call<Config>('/api/config');
  if (!known.ok) return;
  config = known.body;
  $('host-name').textContent = config.hostName;
  document.title = view === 'developer' ? text.console + ' · ' + config.hostName : config.hostName;
  if (!me.ok || !me.body.user) {
    show('signin', true); show('workspace', false); show('account', false);
    return;
  }
  // 로그인 왕복에서 돌아온 사용자는 하던 로그인 요청으로 간다(같은 사이트의 로그인 요청 주소만 받는다).
  const next = new URLSearchParams(location.search).get('next');
  if (next?.startsWith('/sandbox/authorize?')) { location.replace(next); return; }
  $('user-name').textContent = me.body.user.name;
  show('signin', false); show('workspace', true); show('account', true);
  void refreshState();
  timer ??= setInterval(() => void refreshState(), 1000);
}

find('login-form')?.addEventListener('submit', async (event) => {
  event.preventDefault();
  $('login-error').textContent = '';
  const result = await call('/api/login', { method: 'POST', body: { username: ($('username') as HTMLInputElement).value } });
  if (!result.ok) { $('login-error').textContent = result.message; return; }
  const next = new URLSearchParams(location.search).get('next');
  if (next?.startsWith('/sandbox/authorize?')) { location.replace(next); return; }
  await start();
});

$('sign-out').addEventListener('click', async () => {
  await call('/api/logout', { method: 'POST' });
  location.replace('/');
});

// 새 창으로 샌드박스를 연다. 로그인 왕복은 샌드박스 페이지가 시작한다. 한국어 이용자에게는 샌드박스 페이지도 한국어판(/ko/)을 연다.
find('open')?.addEventListener('click', () => {
  window.open(config.sandboxUrl + (korean ? '/ko/' : '/') + '#host=' + encodeURIComponent(config.hostId), '_blank');
});

find('exec-form')?.addEventListener('submit', async (event) => {
  event.preventDefault();
  fail('');
  $('exec-out').textContent = text.working;
  const result = await call<{ exitCode: number | null; timedOut: boolean; stdout: string; stderr: string }>('/api/sandbox/exec', { method: 'POST', body: { command: ($('command') as HTMLInputElement).value } });
  if (!result.ok) { $('exec-out').textContent = ''; fail(result.message); return; }
  $('exec-out').textContent = result.body.stdout + result.body.stderr + '\n' + text.exit + ': ' + result.body.exitCode;
  $('exec-out').dataset.exit = String(result.body.exitCode);
});

find('files-form')?.addEventListener('submit', async (event) => {
  event.preventDefault();
  fail('');
  const result = await call<{ entries: { name?: string; type: string; size: number }[] }>('/api/sandbox/files?path=' + encodeURIComponent(($('path') as HTMLInputElement).value));
  const list = $('files-out');
  list.replaceChildren();
  if (!result.ok) { fail(result.message); return; }
  for (const entry of result.body.entries) {
    const item = document.createElement('li');
    const name = document.createElement('span');
    name.textContent = (entry.name ?? '') + (entry.type === 'dir' ? '/' : '');
    const size = document.createElement('span');
    size.textContent = entry.type === 'dir' ? '' : String(entry.size);
    item.append(name, size);
    list.append(item);
  }
});

find('browser-form')?.addEventListener('submit', async (event) => {
  event.preventDefault();
  fail('');
  $('browser-out').textContent = text.working;
  const result = await call<{ url: string; title: string }>('/api/sandbox/browser/navigate', { method: 'POST', body: { url: ($('address') as HTMLInputElement).value } });
  if (!result.ok) { $('browser-out').textContent = ''; fail(result.message); return; }
  $('browser-out').textContent = result.body.title + ' · ' + result.body.url;
});

find('shot-button')?.addEventListener('click', () => {
  fail('');
  const image = $('shot') as HTMLImageElement;
  image.onerror = () => { image.hidden = true; fail(text.failed); };
  image.onload = () => { image.hidden = false; };
  image.alt = text.shot;
  image.src = '/api/sandbox/browser/screenshot?t=' + Date.now();
});

void start();
