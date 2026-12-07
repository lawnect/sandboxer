// 호스트의 키 이벤트를 게스트 키보드 동작으로 바꾼다.
// DOM과 SDK에 기대지 않는 순수 코드라서 Node에서 단위 시험을 돌릴 수 있다.

// DOM `KeyboardEvent`에서 쓰는 값만 뽑은 모양.
export type KeyInput = {
  code: string;
  key: string;
  repeat: boolean;
  shiftKey: boolean;
  ctrlKey: boolean;
  altKey: boolean;
  metaKey: boolean;
  // 오른쪽 Alt가 AltGr로 동작 중인 배열(독일어·프랑스어 등)에서 참이다.
  altGraph: boolean;
};

export type KeyAction =
  // DOM code로 적은 키 누름·뗌. 호출부가 SDK로 evdev 코드로 바꾼다.
  | { type: 'key'; code: string; down: boolean }
  // 키로 만들 수 없는 글자. 게스트 클립보드에 넣고 붙여넣는다.
  | { type: 'text'; text: string }
  // 호스트 클립보드의 글자를 붙여넣는 단축키. 키는 게스트로 보내지 않고 브라우저의 paste 이벤트를 기다린다.
  | { type: 'paste' }
  // 게스트에서 복사·잘라내기를 눌렀다. 키는 게스트로 가고, 끝난 뒤 게스트 클립보드를 호스트로 가져온다.
  | { type: 'copy' };

export type KeyResult = {
  actions: KeyAction[];
  // 브라우저의 기본 동작(글자 입력, 단축키)을 막을지. paste는 막지 않는다.
  prevent: boolean;
};

// US 자판에서 코드마다 나오는 [기본, Shift] 글자. 게스트의 자판은 US로 고정이다.
const US: Record<string, [string, string]> = {
  Backquote: ['`', '~'],
  Minus: ['-', '_'],
  Equal: ['=', '+'],
  BracketLeft: ['[', '{'],
  BracketRight: [']', '}'],
  Backslash: ['\\', '|'],
  Semicolon: [';', ':'],
  Quote: ["'", '"'],
  Comma: [',', '<'],
  Period: ['.', '>'],
  Slash: ['/', '?'],
  Space: [' ', ' '],
};
for (let i = 0; i < 26; i++) {
  const letter = String.fromCharCode(97 + i);
  US['Key' + letter.toUpperCase()] = [letter, letter.toUpperCase()];
}
const shiftedDigits = ')!@#$%^&*(';
for (let i = 0; i <= 9; i++) US['Digit' + i] = [String(i), shiftedDigits[i]];

// 글자 → 그 글자를 US 자판에서 내는 키와 Shift 여부. 같은 글자가 둘이면(공백) 기본 쪽을 쓴다.
const FROM_CHAR = new Map<string, { code: string; shift: boolean }>();
for (const [code, [plain, shifted]] of Object.entries(US)) {
  if (!FROM_CHAR.has(plain)) FROM_CHAR.set(plain, { code, shift: false });
  if (!FROM_CHAR.has(shifted)) FROM_CHAR.set(shifted, { code, shift: true });
}

// 왼쪽·오른쪽 수식키를 같은 종류로 본다.
const family = (code: string) => code.replace(/(Left|Right)$/, '');
const MODIFIERS = new Set(['ShiftLeft', 'ShiftRight', 'ControlLeft', 'ControlRight', 'AltLeft', 'AltRight', 'MetaLeft', 'MetaRight']);

// 한 글자(코드 포인트 하나)인 키 값인지 본다. "Enter", "Dead" 같은 이름은 아니다.
function isCharacter(key: string): boolean {
  return [...key].length === 1;
}

function sameCharacter(a: string, b: string): boolean {
  return a === b || (a.length === 1 && b.length === 1 && a.toLowerCase() === b.toLowerCase() && a.toLowerCase() !== a.toUpperCase());
}

export class KeyTranslator {
  readonly mac: boolean;
  // 게스트에 눌러 둔 키. 키를 뗄 때와 포커스를 잃을 때 이 목록으로 정리한다.
  private held = new Set<string>();

  constructor(mac: boolean) {
    this.mac = mac;
  }

  private tap(code: string): KeyAction[] {
    return [
      { type: 'key', code, down: true },
      { type: 'key', code, down: false },
    ];
  }

  // 지정한 수식키만 쥔 채로 키 하나를 눌렀다 뗀다. 그 밖에 눌려 있던 수식키는 잠시 떼었다가 되돌린다.
  // 호스트와 게스트의 자판이 달라 글자를 키로 옮길 때와 글자 붙여넣기의 Ctrl+V에 쓴다.
  // 눌려 있는 키 목록은 이벤트가 온 시점의 것이라 게스트에 이미 간 키와 어긋날 수 있다. 같은 키를 거듭 누르거나 떼는 것은 해가 없다.
  chord(code: string, modifiers: string[]): KeyAction[] {
    const need = new Set(modifiers.map(family));
    const actions: KeyAction[] = [];
    const released: string[] = [];
    for (const held of this.held) {
      if (MODIFIERS.has(held) && !need.has(family(held))) {
        actions.push({ type: 'key', code: held, down: false });
        released.push(held);
      }
    }
    const have = new Set([...this.held].map(family));
    const pressed = modifiers.filter((m) => !have.has(family(m)));
    for (const m of pressed) actions.push({ type: 'key', code: m, down: true });
    actions.push(...this.tap(code));
    for (const m of pressed) actions.push({ type: 'key', code: m, down: false });
    for (const held of released) actions.push({ type: 'key', code: held, down: true });
    return actions;
  }

  // 키를 눌렀다. 게스트로 보낼 동작과 브라우저 기본 동작을 막을지 돌려준다.
  down(e: KeyInput): KeyResult {
    // 조합 입력의 첫 키(Dead)는 브라우저가 composition 이벤트로 이어 준다.
    if (e.key === 'Dead' || e.key === 'Unidentified' || e.key === 'Process') return { actions: [], prevent: false };
    // AltGr은 Alt와 Ctrl이 함께 눌린 것처럼 보이지만 글자를 내는 키다. 글자 쪽에서 처리한다.
    if (e.key === 'AltGraph') return { actions: [], prevent: true };

    // 게스트가 보는 Ctrl: 호스트의 Ctrl, macOS에서는 Cmd도 Ctrl로 바뀐다.
    const guestCtrl = e.ctrlKey || (this.mac && e.metaKey);
    const chord = !e.altGraph && guestCtrl && !MODIFIERS.has(e.code);
    // 호스트 브라우저가 복사·붙여넣기에 쓰는 가속 키: macOS는 Cmd, 그 밖에는 Ctrl.
    const accel = this.mac ? e.metaKey : e.ctrlKey;

    if (this.mac && (e.code === 'MetaLeft' || e.code === 'MetaRight')) {
      // Cmd는 게스트의 Ctrl이 된다.
      return this.press(e.code === 'MetaLeft' ? 'ControlLeft' : 'ControlRight');
    }
    if (MODIFIERS.has(e.code)) return this.press(e.code);

    if (!e.altGraph && ((accel && e.code === 'KeyV') || (!this.mac && e.shiftKey && e.code === 'Insert'))) {
      // 브라우저가 paste 이벤트로 호스트 클립보드의 글자를 준다. 키는 게스트로 보내지 않는다.
      return { actions: [{ type: 'paste' }], prevent: false };
    }

    if (chord) {
      // 단축키는 이용자가 키캡에서 읽은 글자가 기준이다. US가 아닌 배열이면 글자에 맞는 US 키로 옮긴다.
      let code = e.code;
      if (/^[\x21-\x7e]$/.test(e.key) && /^[a-z0-9]$/i.test(e.key)) {
        const mapped = FROM_CHAR.get(e.key.toLowerCase());
        if (mapped && !mapped.shift) code = mapped.code;
      }
      const actions = this.tap(code);
      if (code === 'KeyC' || code === 'KeyX') actions.push({ type: 'copy' });
      // macOS는 Cmd를 누른 동안 다른 키의 keyup을 보내지 않으므로 누르자마자 뗀다.
      return { actions, prevent: true };
    }

    if (isCharacter(e.key) && !e.code.startsWith('Numpad')) {
      const expected = US[e.code]?.[e.shiftKey ? 1 : 0];
      if (expected !== undefined && sameCharacter(expected, e.key)) return this.press(e.code, e.repeat);
      // 호스트 자판이 US가 아니라 같은 키에서 다른 글자가 나온다. 글자를 US에서 내는 키로 옮긴다.
      const mapped = FROM_CHAR.get(e.key);
      if (mapped) return { actions: this.chord(mapped.code, mapped.shift ? ['ShiftLeft'] : []), prevent: true };
      return { actions: [{ type: 'text', text: e.key }], prevent: true };
    }
    return this.press(e.code, e.repeat);
  }

  private press(code: string, repeat = false): KeyResult {
    // 게스트의 자동 반복에 맡기므로 호스트의 반복 이벤트는 보내지 않는다.
    if (repeat && this.held.has(code)) return { actions: [], prevent: true };
    this.held.add(code);
    return { actions: [{ type: 'key', code, down: true }], prevent: true };
  }

  // 키를 뗐다.
  up(e: KeyInput): KeyResult {
    let code = e.code;
    if (this.mac && (code === 'MetaLeft' || code === 'MetaRight')) {
      code = code === 'MetaLeft' ? 'ControlLeft' : 'ControlRight';
      // Cmd를 떼면 그동안 keyup이 오지 않은 키가 남아 있을 수 있어 일반 키를 모두 뗀다.
      const actions: KeyAction[] = [];
      for (const held of this.held) if (!MODIFIERS.has(held)) actions.push({ type: 'key', code: held, down: false });
      for (const a of actions) if (a.type === 'key') this.held.delete(a.code);
      if (this.held.delete(code)) actions.push({ type: 'key', code, down: false });
      return { actions, prevent: true };
    }
    if (!this.held.delete(code)) return { actions: [], prevent: e.key !== 'Process' && e.key !== 'Dead' };
    return { actions: [{ type: 'key', code, down: false }], prevent: true };
  }

  // 포커스를 잃었을 때 눌려 있던 키를 모두 뗀다.
  releaseAll(): KeyAction[] {
    const actions: KeyAction[] = [...this.held].map((code) => ({ type: 'key', code, down: false }));
    this.held.clear();
    return actions;
  }
}

// macOS(iPadOS의 데스크톱 모드 포함) 호스트인지 본다.
export function isMacHost(nav: { platform?: string; userAgentData?: { platform?: string } } = navigator): boolean {
  return /mac/i.test(nav.userAgentData?.platform ?? nav.platform ?? '');
}
