// 호스트의 마우스·키보드·조합 입력·붙여넣기·복사를 게스트로 전달한다.
//
// - 일반 키는 `KeyboardEvent.code`를 evdev 키로 보낸다(keymap.ts).
// - 조합 입력(한글·일본어·중국어)과 키로 만들 수 없는 글자는 게스트 클립보드에 넣고 붙여넣는다(`sandboxer-guest input text`).
//   조합 중의 키는 게스트로 보내지 않는다.
// - 키와 글자는 한 줄로 순서를 지킨다. 글자 붙여넣기가 끝나기 전에 누른 Enter가 앞서 가면 안 된다.
import { KeyTranslator, isMacHost, type KeyAction, type KeyInput } from './keymap';
import type { Guest } from './guest';

export type ClipboardEvent2 = 'toGuest' | 'toHost' | 'blocked' | 'failed';

export type InputUi = {
  // 조합 중인 글자를 보여 준다. 빈 글자면 숨긴다. 좌표는 화면(client) 기준이다.
  preview(text: string, x: number, y: number): void;
  clipboard(event: ClipboardEvent2): void;
  // 이용자가 직접 조작했다(키·클릭·휠·붙여넣기·글자 입력). 제어가 이용자에게 가게 한다. 포인터를 움직이기만 한 것은 세지 않는다.
  activity?(): void;
};

function sleep(ms: number, signal: AbortSignal): Promise<boolean> {
  if (signal.aborted) return Promise.resolve(false);
  return new Promise<boolean>((resolve) => {
    const onAbort = () => { clearTimeout(timer); resolve(false); };
    const timer = setTimeout(() => { signal.removeEventListener('abort', onAbort); resolve(true); }, ms);
    signal.addEventListener('abort', onAbort, { once: true });
  });
}

// 게스트에서 복사한 직후 클립보드를 읽는 간격. 게스트 앱이 선택 영역을 클립보드에 올릴 시간을 준다.
const COPY_READS_MS = [200, 300, 600];

export function attachInput(guest: Guest, field: HTMLTextAreaElement, ui: InputUi) {
  const { vm, sdk, canvas, signal } = guest;
  const evdev = vm.evdev;
  if (!evdev) throw Error('Guest input unavailable');
  const input = evdev;
  const translator = new KeyTranslator(isMacHost());
  let composing = false;
  // 마지막으로 본 포인터 위치. 조합 미리보기와 IME 후보 창을 그 근처에 둔다.
  let anchor = { x: 0, y: 0, known: false };

  // 글자 붙여넣기가 도는 동안 뒤따르는 키를 줄 세운다. 일이 없으면 곧바로 보내 지연을 더하지 않는다.
  let tail: Promise<void> | null = null;
  function track(job: Promise<void>) {
    const next: Promise<void> = job.catch((error) => console.error('Guest input failed', error)).then(() => { if (tail === next) tail = null; });
    tail = next;
  }
  function enqueue(task: () => void | Promise<void>) {
    if (tail) { track(tail.then(task)); return; }
    const result = task();
    if (result) track(result);
  }

  // 붙여넣기 키(Ctrl+V)를 다른 키와 같은 evdev 키보드로 누른다.
  function pasteKey() {
    for (const action of translator.chord('KeyV', ['ControlLeft'])) {
      const code = sdk.domCodeToLinux(action.type === 'key' ? action.code : '');
      if (action.type === 'key' && code !== undefined) input.key(code, action.down);
    }
  }

  // 글자를 게스트 클립보드에 올리고 Ctrl+V로 붙여넣는다. 클립보드를 올리는 일은 게스트 에이전트의 `input.paste`가 하고,
  // Ctrl+V는 다른 키와 같은 evdev 키보드로 누른다. 에이전트가 소유자 준비(ready 이벤트)를 알리기 전에 누르면 붙여넣을 글자가 없다.
  // 게스트는 앱이 무엇을 요청했는지(형식 질문인지 글자인지) 직접 알아서 끝을 판정하므로 키를 다시 누르지 않는다.
  // 앱이 기한 안에 글자를 가져가지 않으면 요청 대상 목록이 담긴 오류로 끝나고, 그 이유를 콘솔에 남긴다.
  async function sendText(text: string) {
    let presses = 0;
    let failure: unknown;
    try {
      // ready 이벤트는 한 번 온다. 그때 Ctrl+V를 누른다.
      await guest.agent.input.paste(text, () => { pasteKey(); presses += 1; }, signal);
    } catch (error) {
      failure = error;
    }
    const detail = { ready: presses > 0, presses, characters: [...text].length, error: failure === undefined ? undefined : String(failure) };
    if (!detail.ready || failure !== undefined) {
      console.error('Guest text input failed', JSON.stringify(detail));
      ui.clipboard('failed');
    } else {
      console.debug('Guest text input', JSON.stringify(detail));
    }
  }

  // 마지막으로 읽은 게스트 클립보드. 같은 값이 읽히면 게스트가 아직 클립보드를 바꾸지 않은 것일 수 있어 더 기다려 읽는다.
  let lastSeen = '';
  let copying: Promise<void> = Promise.resolve();
  function copyFromGuest() {
    copying = copying.then(async () => {
      let text = '';
      for (const wait of COPY_READS_MS) {
        if (!(await sleep(wait, signal))) return;
        try {
          text = await guest.agent.clipboard.read();
        } catch (error) {
          if (signal.aborted) return;
          console.error('Guest clipboard read failed', String(error).slice(0, 500));
          ui.clipboard('failed');
          return;
        }
        if (text && text !== lastSeen) break;
      }
      if (signal.aborted) return;
      lastSeen = text;
      if (!text) return;
      try {
        await navigator.clipboard.writeText(text);
        ui.clipboard('toHost');
      } catch (error) {
        console.warn('Host clipboard write was refused', error);
        ui.clipboard('blocked');
      }
    }).catch((error) => {
      console.error('Guest clipboard sync failed', error);
      ui.clipboard('failed');
    });
  }

  function apply(actions: KeyAction[]) {
    for (const action of actions) {
      if (action.type === 'key') {
        const code = sdk.domCodeToLinux(action.code);
        if (code !== undefined) enqueue(() => { input.key(code, action.down); });
      } else if (action.type === 'text') {
        enqueue(() => sendText(action.text));
      } else if (action.type === 'copy') {
        // 키를 먼저 보내고 그 뒤에 읽는다.
        enqueue(() => copyFromGuest());
      }
    }
  }

  const keyInput = (e: KeyboardEvent): KeyInput => ({
    code: e.code, key: e.key, repeat: e.repeat,
    shiftKey: e.shiftKey, ctrlKey: e.ctrlKey, altKey: e.altKey, metaKey: e.metaKey,
    altGraph: e.getModifierState('AltGraph'),
  });

  // 조합 중이거나 IME가 처리 중인 키 이벤트인지.
  const imeKey = (e: KeyboardEvent) => composing || e.isComposing || e.keyCode === 229;

  field.addEventListener('keydown', (e) => {
    ui.activity?.();
    if (imeKey(e)) return;
    const result = translator.down(keyInput(e));
    apply(result.actions);
    if (result.prevent) e.preventDefault();
  }, { signal });
  field.addEventListener('keyup', (e) => {
    if (imeKey(e)) return;
    const result = translator.up(keyInput(e));
    apply(result.actions);
    if (result.prevent) e.preventDefault();
  }, { signal });

  // 숨은 입력칸을 클릭한 자리로 옮긴다. 브라우저가 IME 후보 창을 입력칸 위치에 띄우기 때문이다.
  function place(x: number, y: number) {
    const parent = field.offsetParent?.getBoundingClientRect();
    if (!parent) return;
    field.style.setProperty('left', Math.round(x - parent.left) + 'px');
    field.style.setProperty('top', Math.round(y - parent.top) + 'px');
  }

  function previewAt(text: string) {
    if (!text) return ui.preview('', 0, 0);
    if (anchor.known) return ui.preview(text, anchor.x, anchor.y);
    const box = canvas.getBoundingClientRect();
    ui.preview(text, box.left + box.width / 2, box.bottom - 48);
  }
  field.addEventListener('compositionstart', () => { composing = true; ui.activity?.(); }, { signal });
  field.addEventListener('compositionupdate', (e) => previewAt(e.data), { signal });
  field.addEventListener('compositionend', (e) => {
    composing = false;
    previewAt('');
    const text = e.data;
    field.value = '';
    if (text) enqueue(() => sendText(text));
  }, { signal });
  // 조합이 아닌 입력(이모지 선택기, 받아쓰기, 자판 없는 입력기)은 글자로 보낸다. 조합 중 입력은 위 compositionend가 맡는다.
  field.addEventListener('beforeinput', (e) => {
    if (e.isComposing || composing || e.inputType === 'insertCompositionText') return;
    ui.activity?.();
    if (e.cancelable) e.preventDefault();
    if ((e.inputType === 'insertText' || e.inputType === 'insertReplacementText') && e.data) {
      const text = e.data;
      enqueue(() => sendText(text));
    }
  }, { signal });
  field.addEventListener('paste', (e) => {
    e.preventDefault();
    const text = e.clipboardData?.getData('text/plain');
    if (!text) return;
    ui.activity?.();
    enqueue(() => sendText(text));
    ui.clipboard('toGuest');
  }, { signal });

  function release() {
    apply(translator.releaseAll());
    input.releaseAll();
    composing = false;
    previewAt('');
  }
  field.addEventListener('blur', release, { signal });
  window.addEventListener('blur', release, { signal });

  function move(e: PointerEvent) {
    const box = canvas.getBoundingClientRect();
    if (box.width <= 0 || box.height <= 0) return;
    anchor = { x: e.clientX, y: e.clientY, known: true };
    input.moveTo((e.clientX - box.left) / box.width, (e.clientY - box.top) / box.height);
  }
  canvas.addEventListener('pointermove', move, { signal });
  for (const type of ['pointerdown', 'pointerup'] as const) {
    canvas.addEventListener(type, (e) => {
      const code = sdk.domButtonToLinux(e.button);
      if (code === undefined) return;
      e.preventDefault();
      if (type === 'pointerdown') {
        ui.activity?.();
        // 글자 입력은 숨은 입력칸이 받는다. 후보 창이 클릭한 자리 근처에 뜨도록 입력칸도 옮긴다.
        place(e.clientX, e.clientY);
        field.focus({ preventScroll: true });
        try { canvas.setPointerCapture(e.pointerId); } catch { /* 합성 포인터 이벤트 등은 무시 */ }
      }
      move(e);
      input.tabletButton(code, type === 'pointerdown');
    }, { signal });
  }
  canvas.addEventListener('pointercancel', () => input.releaseAll(), { signal });
  canvas.addEventListener('contextmenu', (e) => e.preventDefault(), { signal });
  canvas.addEventListener('wheel', (e) => {
    e.preventDefault();
    if (e.deltaY) { ui.activity?.(); input.tabletWheel(-Math.sign(e.deltaY)); }
  }, { passive: false, signal });

  // 전체 화면에서는 브라우저 단축키(Ctrl/Cmd+W, T, N 등)도 게스트로 보낸다.
  async function lockKeys() {
    const keyboard = (navigator as Navigator & { keyboard?: { lock(codes?: string[]): Promise<void>; unlock(): void } }).keyboard;
    if (!keyboard) return;
    try {
      if (document.fullscreenElement) await keyboard.lock();
      else keyboard.unlock();
    } catch (error) {
      console.warn('Keyboard Lock was refused', error);
    }
  }
  document.addEventListener('fullscreenchange', () => void lockKeys(), { signal });
  if (document.fullscreenElement) void lockKeys();
  signal.addEventListener('abort', () => {
    composing = false;
    previewAt('');
    (navigator as Navigator & { keyboard?: { unlock(): void } }).keyboard?.unlock();
  }, { once: true });

  return { focus: () => field.focus({ preventScroll: true }) };
}
