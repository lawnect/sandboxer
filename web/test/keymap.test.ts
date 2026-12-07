import assert from 'node:assert/strict';
import { test } from 'node:test';
import { isMacHost, KeyTranslator, type KeyAction, type KeyInput } from '../src/keymap.ts';

function event(code: string, key: string, extra: Partial<KeyInput> = {}): KeyInput {
  return { code, key, repeat: false, shiftKey: false, ctrlKey: false, altKey: false, metaKey: false, altGraph: false, ...extra };
}

const keys = (actions: KeyAction[]) => actions.map((a) => (a.type === 'key' ? `${a.code}${a.down ? '+' : '-'}` : a.type === 'text' ? `text:${a.text}` : a.type));

test('Cmd+C on macOS becomes Ctrl+C and asks for the clipboard sync', () => {
  const t = new KeyTranslator(true);
  assert.deepEqual(keys(t.down(event('MetaLeft', 'Meta', { metaKey: true })).actions), ['ControlLeft+']);
  const copy = t.down(event('KeyC', 'c', { metaKey: true }));
  // 누른 즉시 뗀다. macOS는 Cmd를 쥔 동안 keyup을 보내지 않는다.
  assert.deepEqual(keys(copy.actions), ['KeyC+', 'KeyC-', 'copy']);
  assert.equal(copy.prevent, true);
  assert.deepEqual(keys(t.up(event('MetaLeft', 'Meta')).actions), ['ControlLeft-']);
});

test('every listed macOS shortcut maps Cmd to Ctrl', () => {
  for (const [code, key] of [['KeyC', 'c'], ['KeyX', 'x'], ['KeyA', 'a'], ['KeyZ', 'z'], ['KeyT', 't'], ['KeyW', 'w'], ['KeyL', 'l'], ['KeyR', 'r'], ['KeyF', 'f']]) {
    const t = new KeyTranslator(true);
    t.down(event('MetaLeft', 'Meta', { metaKey: true }));
    const result = keys(t.down(event(code, key, { metaKey: true })).actions);
    assert.deepEqual(result.slice(0, 2), [`${code}+`, `${code}-`], code);
  }
});

test('Cmd+Shift+Z keeps Shift and sends Ctrl+Shift+Z', () => {
  const t = new KeyTranslator(true);
  const out = [
    ...t.down(event('MetaLeft', 'Meta', { metaKey: true })).actions,
    ...t.down(event('ShiftLeft', 'Shift', { metaKey: true, shiftKey: true })).actions,
    ...t.down(event('KeyZ', 'Z', { metaKey: true, shiftKey: true })).actions,
  ];
  assert.deepEqual(keys(out), ['ControlLeft+', 'ShiftLeft+', 'KeyZ+', 'KeyZ-']);
});

test('Cmd+V and Ctrl+V paste from the host clipboard instead of sending the key', () => {
  const mac = new KeyTranslator(true).down(event('KeyV', 'v', { metaKey: true }));
  assert.deepEqual(mac.actions, [{ type: 'paste' }]);
  assert.equal(mac.prevent, false);
  const other = new KeyTranslator(false).down(event('KeyV', 'v', { ctrlKey: true }));
  assert.deepEqual(other.actions, [{ type: 'paste' }]);
  assert.equal(other.prevent, false);
  assert.deepEqual(new KeyTranslator(false).down(event('Insert', 'Insert', { shiftKey: true })).actions, [{ type: 'paste' }]);
  // macOS의 물리 Ctrl+V는 브라우저 붙여넣기가 아니므로 게스트의 Ctrl+V로 간다.
  const control = new KeyTranslator(true).down(event('KeyV', 'v', { ctrlKey: true }));
  assert.deepEqual(keys(control.actions), ['KeyV+', 'KeyV-']);
});

test('Ctrl+C and Ctrl+X on other hosts also sync the guest clipboard', () => {
  const t = new KeyTranslator(false);
  t.down(event('ControlLeft', 'Control', { ctrlKey: true }));
  assert.deepEqual(keys(t.down(event('KeyC', 'c', { ctrlKey: true })).actions), ['KeyC+', 'KeyC-', 'copy']);
  assert.deepEqual(keys(t.down(event('KeyX', 'x', { ctrlKey: true })).actions), ['KeyX+', 'KeyX-', 'copy']);
});

test('plain US keys are held until released and repeats are ignored', () => {
  const t = new KeyTranslator(true);
  assert.deepEqual(keys(t.down(event('KeyA', 'a')).actions), ['KeyA+']);
  assert.deepEqual(keys(t.down(event('KeyA', 'a', { repeat: true })).actions), []);
  assert.deepEqual(keys(t.up(event('KeyA', 'a')).actions), ['KeyA-']);
  assert.deepEqual(keys(t.up(event('KeyA', 'a')).actions), []);
  assert.deepEqual(keys(t.down(event('Enter', 'Enter')).actions), ['Enter+']);
  assert.deepEqual(keys(t.down(event('Digit2', '@', { shiftKey: true })).actions), ['Digit2+']);
});

test('Caps Lock does not turn letters into translated characters', () => {
  const t = new KeyTranslator(false);
  assert.deepEqual(keys(t.down(event('KeyA', 'A')).actions), ['KeyA+']);
});

test('a key held before Cmd is released with Cmd', () => {
  const t = new KeyTranslator(true);
  t.down(event('KeyJ', 'j'));
  t.down(event('MetaLeft', 'Meta', { metaKey: true }));
  assert.deepEqual(keys(t.up(event('MetaLeft', 'Meta')).actions), ['KeyJ-', 'ControlLeft-']);
});

test('a German keyboard types its characters through the US keys', () => {
  const t = new KeyTranslator(false);
  // 독일어 자판의 Z 위치(KeyY)에서는 'z'가 나온다.
  assert.deepEqual(keys(t.down(event('KeyY', 'z')).actions), ['KeyZ+', 'KeyZ-']);
  // Shift+7은 '/'. US에서 '/'는 Shift 없이 Slash 키다.
  const slash = t.down(event('Digit7', '/', { shiftKey: true }));
  assert.deepEqual(keys(slash.actions), ['Slash+', 'Slash-']);
  // Shift를 쥐고 있다면 잠시 떼었다가 되돌린다.
  const held = new KeyTranslator(false);
  held.down(event('ShiftLeft', 'Shift', { shiftKey: true }));
  assert.deepEqual(keys(held.down(event('Digit7', '/', { shiftKey: true })).actions), ['ShiftLeft-', 'Slash+', 'Slash-', 'ShiftLeft+']);
  // 독일어 Shift+2는 '"'. US에서는 Shift+Quote다.
  const quote = new KeyTranslator(false);
  assert.deepEqual(keys(quote.down(event('Digit2', '"', { shiftKey: true })).actions), ['ShiftLeft+', 'Quote+', 'Quote-', 'ShiftLeft-']);
});

test('AltGr characters release Ctrl and Alt around the translated key', () => {
  const t = new KeyTranslator(false);
  // Windows는 AltGr 앞에 가짜 Ctrl을 보낸다.
  t.down(event('ControlLeft', 'Control', { ctrlKey: true }));
  assert.deepEqual(keys(t.down(event('AltRight', 'AltGraph', { ctrlKey: true, altKey: true, altGraph: true })).actions), []);
  const at = t.down(event('KeyQ', '@', { ctrlKey: true, altKey: true, altGraph: true }));
  assert.deepEqual(keys(at.actions), ['ControlLeft-', 'ShiftLeft+', 'Digit2+', 'Digit2-', 'ShiftLeft-', 'ControlLeft+']);
});

test('characters without a US key are sent as text', () => {
  const t = new KeyTranslator(false);
  assert.deepEqual(keys(t.down(event('BracketLeft', 'ü')).actions), ['text:ü']);
  assert.deepEqual(keys(new KeyTranslator(true).down(event('KeyA', 'å', { altKey: true })).actions), ['text:å']);
});

test('shortcuts follow the printed letter on an AZERTY keyboard', () => {
  const t = new KeyTranslator(true);
  t.down(event('MetaLeft', 'Meta', { metaKey: true }));
  // AZERTY의 A 키는 물리 위치가 KeyQ다. Cmd+A는 전체 선택이다.
  assert.deepEqual(keys(t.down(event('KeyQ', 'a', { metaKey: true })).actions), ['KeyA+', 'KeyA-']);
});

test('dead keys, composition placeholders and numpad keys', () => {
  const t = new KeyTranslator(true);
  for (const key of ['Dead', 'Process', 'Unidentified']) {
    const r = t.down(event('KeyA', key));
    assert.deepEqual(r.actions, []);
    assert.equal(r.prevent, false);
  }
  assert.deepEqual(keys(t.down(event('Numpad1', '1')).actions), ['Numpad1+']);
});

test('losing focus releases every key that is down', () => {
  const t = new KeyTranslator(false);
  t.down(event('ShiftLeft', 'Shift', { shiftKey: true }));
  t.down(event('KeyA', 'A', { shiftKey: true }));
  assert.deepEqual(keys(t.releaseAll()), ['ShiftLeft-', 'KeyA-']);
  assert.deepEqual(t.releaseAll(), []);
});

test('chord holds exactly the wanted modifiers and restores the rest', () => {
  const t = new KeyTranslator(true);
  // 아무것도 안 쥔 상태: Ctrl을 누르고 V를 누른 뒤 뗀다.
  assert.deepEqual(keys(t.chord('KeyV', ['ControlLeft'])), ['ControlLeft+', 'KeyV+', 'KeyV-', 'ControlLeft-']);
  // Cmd(게스트의 Ctrl)를 쥐고 있으면 그대로 쓰고 떼지 않는다.
  t.down(event('MetaLeft', 'Meta', { metaKey: true }));
  assert.deepEqual(keys(t.chord('KeyV', ['ControlLeft'])), ['KeyV+', 'KeyV-']);
  // Shift와 Alt를 쥐고 있으면 잠시 떼었다가 되돌린다.
  t.down(event('ShiftLeft', 'Shift', { metaKey: true, shiftKey: true }));
  t.down(event('AltLeft', 'Alt', { metaKey: true, shiftKey: true, altKey: true }));
  assert.deepEqual(keys(t.chord('KeyV', ['ControlLeft'])), ['ShiftLeft-', 'AltLeft-', 'KeyV+', 'KeyV-', 'ShiftLeft+', 'AltLeft+']);
  // 오른쪽 Ctrl도 Ctrl로 본다.
  const right = new KeyTranslator(false);
  right.down(event('ControlRight', 'Control', { ctrlKey: true }));
  assert.deepEqual(keys(right.chord('KeyV', ['ControlLeft'])), ['KeyV+', 'KeyV-']);
});

test('macOS detection', () => {
  assert.equal(isMacHost({ platform: 'MacIntel' }), true);
  assert.equal(isMacHost({ userAgentData: { platform: 'macOS' } }), true);
  assert.equal(isMacHost({ platform: 'Win32' }), false);
  assert.equal(isMacHost({ platform: 'Linux x86_64' }), false);
  assert.equal(isMacHost({}), false);
});
