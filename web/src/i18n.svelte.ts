const korean = /^\/ko(?:\/|$)/.test(location.pathname);
document.documentElement.lang = korean ? 'ko' : 'en';
export const locale = korean ? 'ko' : 'en';
export function translations<T extends object>(en: T, ko: NoInfer<T>) {
  return () => korean ? ko : en;
}
export const labels = translations(
  {
    boot: 'Starting', display: 'Starting display', packages: 'Installing packages', ready: 'Ready', stopped: 'Stopped', error: 'Error',
    fullscreen: 'Enter full screen', exit: 'Exit full screen', screen: 'Sandbox screen', progress: 'Startup progress',
    close: 'Close', input: 'Sandbox keyboard input',
    files: 'Files', filesTitle: 'Files', filesTip: 'Upload or download files',
    filesDescription: 'Manage files in the sandbox Downloads folder.',
    transfers: 'Transfers', downloads: 'Downloads',
    upload: 'Upload', refresh: 'Refresh', download: 'Download', dropHere: 'Drop files to upload',
    empty: 'No files yet. Drag and drop files here or click Upload.', listFailed: 'Failed to load files.',
    pending: 'Downloading…', waiting: 'Queued', uploading: 'Uploading', downloading: 'Downloading', done: 'Done', failed: 'Failed',
    notReady: 'Sandbox is still starting.',
    fileFailure: {
      name: 'Invalid file name. Rename the file and try again.',
      space: 'Not enough disk space in the sandbox.',
      stopped: 'Transfer interrupted because the sandbox stopped.',
      missing: 'File not found in the Downloads folder.',
      folder: 'Folders are not supported. Upload individual files instead.',
      starting: 'Sandbox is still starting. Try again in a moment.',
      other: 'Transfer failed. Please try again.',
    },
    shortcuts: 'Keyboard shortcuts',
    shortcutLines: (mac: boolean) => [
      mac ? 'Cmd maps to Ctrl inside the sandbox (Cmd+C, V, X, A, Z, T, W, L, R, F).' : 'Ctrl shortcuts are sent directly to the sandbox.',
      'In full screen, all shortcuts—including Ctrl/Cmd+W, T, and N—go to the sandbox. Hold Esc to exit full screen.',
      'In a normal window, the browser reserves certain shortcuts (new tab, close tab, quit).',
    ],
    clipboard: 'Clipboard',
    clipboardIdle: 'Text only. Paste with Ctrl/Cmd+V; text copied in the sandbox syncs automatically.',
    clipboardToGuest: 'Pasted to sandbox', clipboardToHost: 'Copied from sandbox', clipboardBlocked: 'Clipboard access blocked by browser', clipboardFailed: 'Clipboard sync failed',
    cache: 'Image cache', cachePersistent: 'Enabled (persistent)', cacheBestEffort: 'Enabled (may be cleared when storage is low)', cacheOff: 'Disabled. Browser storage or service workers are blocked; the image downloads on every launch.',
    composing: 'Composing',
  },
  {
    boot: '시작 중', display: '화면 준비 중', packages: '패키지 설치 중', ready: '준비됨', stopped: '중지됨', error: '오류',
    fullscreen: '전체 화면', exit: '전체 화면 종료', screen: '샌드박스 화면', progress: '시작 진행 상태',
    close: '닫기', input: '샌드박스 키보드 입력',
    files: '파일', filesTitle: '파일', filesTip: '파일 업로드 및 다운로드',
    filesDescription: '샌드박스 다운로드 폴더의 파일을 업로드하거나 다운로드합니다.',
    transfers: '전송 내역', downloads: '다운로드',
    upload: '업로드', refresh: '새로고침', download: '다운로드', dropHere: '파일을 여기에 놓아 업로드',
    empty: '파일이 없습니다. 파일을 끌어다 놓거나 업로드를 클릭하세요.', listFailed: '파일 목록을 불러오지 못했습니다.',
    pending: '다운로드 중…', waiting: '대기 중', uploading: '업로드 중', downloading: '다운로드 중', done: '완료', failed: '실패',
    notReady: '샌드박스를 시작하는 중입니다.',
    fileFailure: {
      name: '사용할 수 없는 파일 이름입니다. 이름을 변경한 뒤 다시 시도해 주세요.',
      space: '샌드박스의 디스크 공간이 부족합니다.',
      stopped: '샌드박스가 중지되어 전송이 중단되었습니다.',
      missing: '다운로드 폴더에서 파일을 찾을 수 없습니다.',
      folder: '폴더는 업로드할 수 없습니다. 개별 파일을 선택해 주세요.',
      starting: '샌드박스가 아직 시작 중입니다. 잠시 후 다시 시도해 주세요.',
      other: '전송에 실패했습니다. 다시 시도해 주세요.',
    },
    shortcuts: '키보드 단축키',
    shortcutLines: (mac: boolean) => [
      mac ? '샌드박스 내에서는 Cmd 키가 Ctrl로 동작합니다 (Cmd+C, V, X, A, Z, T, W, L, R, F).' : 'Ctrl 단축키는 샌드박스로 바로 전달됩니다.',
      '전체 화면에서는 Ctrl/Cmd+W, T, N 등 모든 단축키가 샌드박스로 전달됩니다. Esc 키를 길게 누르면 전체 화면이 종료됩니다.',
      '일반 창에서는 새 탭, 탭 닫기, 종료 등 일부 단축키가 브라우저에 우선 적용됩니다.',
    ],
    clipboard: '클립보드',
    clipboardIdle: '텍스트만 지원합니다. Ctrl/Cmd+V로 붙여넣고, 샌드박스에서 복사한 텍스트는 자동으로 동기화됩니다.',
    clipboardToGuest: '샌드박스에 붙여넣음', clipboardToHost: '샌드박스에서 복사됨', clipboardBlocked: '브라우저에서 클립보드 접근이 차단됨', clipboardFailed: '클립보드 동기화 실패',
    cache: '이미지 캐시', cachePersistent: '활성화됨 (영구 보관)', cacheBestEffort: '활성화됨 (공간 부족 시 브라우저가 정리할 수 있음)', cacheOff: '비활성화됨. 서비스 워커 또는 저장소가 차단되어 매번 이미지를 다운로드합니다.',
    composing: '입력 중',
  }
);
export function formatBytes(bytes: number): string {
  const units = ['B', 'KB', 'MB', 'GB'];
  let value = bytes;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) { value /= 1024; unit++; }
  return new Intl.NumberFormat(locale, {maximumFractionDigits: value < 10 && unit ? 1 : 0}).format(value) + ' ' + units[unit];
}
export function formatTime(seconds: number): string {
  return new Intl.DateTimeFormat(locale, {dateStyle: 'short', timeStyle: 'short'}).format(seconds * 1000);
}
