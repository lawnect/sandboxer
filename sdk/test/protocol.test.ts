import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import {
  CAPABILITIES, DISK_SIZE_MIB, ERROR_CODES, HOST_MESSAGES, HOST_OPS, MAX_INPUT_BYTES, MAX_MESSAGE_BYTES, PAGE_MESSAGES, PROTOCOL_VERSION, REJECT_REASONS,
  SYNC_INTERVAL_SECONDS, capabilityOf, isSettings, parseHostMessage, parsePageMessage,
} from '../../protocol/host.v1.ts';

const schema = JSON.parse(readFileSync(fileURLToPath(new URL('../../protocol/host.v1.schema.json', import.meta.url)), 'utf8'));
const defs = schema.$defs;

// JSON Schema와 TypeScript의 검증표가 같은 메시지를 같은 칸으로 말하는지 본다(둘 중 하나만 고치면 여기서 걸린다).
test('the schema and the validators describe the same messages', () => {
  assert.equal(schema['x-protocolVersion'], PROTOCOL_VERSION);
  assert.equal(schema['x-maxMessageBytes'], MAX_MESSAGE_BYTES);
  assert.equal(schema['x-maxInputBytes'], MAX_INPUT_BYTES);
  assert.deepEqual([...schema['x-pageMessages']].sort(), Object.keys(PAGE_MESSAGES).sort());
  assert.deepEqual([...schema['x-hostMessages']].sort(), Object.keys(HOST_MESSAGES).sort());
  for (const [type, spec] of [...Object.entries(PAGE_MESSAGES), ...Object.entries(HOST_MESSAGES)]) {
    const def = defs[type];
    assert.ok(def, 'no schema for ' + type);
    assert.equal(def.properties.t.const, type);
    assert.equal(def.additionalProperties, false, type + ' must refuse unknown fields');
    const required = ['t', ...Object.keys(spec.required)].sort();
    const optional = Object.keys(spec.optional ?? {});
    assert.deepEqual([...def.required].sort(), type === 'result' ? ['id', 'ok', 't'] : required, type + ' required fields');
    assert.deepEqual(Object.keys(def.properties).sort(), [...required, ...optional].sort(), type + ' properties');
  }
});

// 저장 설정의 이름과 범위는 스키마와 검증표가 같아야 한다(페이지는 범위를 다시 고치지 않고 그대로 쓴다).
test('the schema and the validators agree on the settings and their ranges', () => {
  const properties = defs.settings.properties;
  assert.deepEqual(Object.keys(properties).sort(), ['diskSizeMiB', 'keepLogins', 'packages', 'syncIntervalSeconds']);
  assert.equal(defs.settings.additionalProperties, false);
  assert.deepEqual([properties.syncIntervalSeconds.minimum, properties.syncIntervalSeconds.maximum], [SYNC_INTERVAL_SECONDS.min, SYNC_INTERVAL_SECONDS.max]);
  assert.deepEqual([properties.diskSizeMiB.minimum, properties.diskSizeMiB.maximum], [DISK_SIZE_MIB.min, DISK_SIZE_MIB.max]);
  assert.equal(properties.keepLogins.type, 'boolean');
  // 기본값은 스키마 설명에 적혀 있다.
  assert.match(properties.syncIntervalSeconds.description, new RegExp('Default ' + SYNC_INTERVAL_SECONDS.default + '\\b'));
  assert.match(properties.diskSizeMiB.description, new RegExp('Default ' + DISK_SIZE_MIB.default + '\\b'));
});

test('the schema lists the same operations, capabilities, reasons and error codes', () => {
  assert.deepEqual(Object.keys(schema['x-ops']).sort(), [...HOST_OPS].sort());
  assert.deepEqual([...defs.request.properties.op.enum].sort(), [...HOST_OPS].sort());
  for (const op of HOST_OPS) assert.equal(schema['x-ops'][op].capability, capabilityOf(op) ?? null, op);
  assert.deepEqual([...defs.capability.enum].sort(), [...CAPABILITIES].sort());
  assert.deepEqual([...defs.rejectReason.enum].sort(), [...REJECT_REASONS].sort());
  assert.deepEqual([...defs.errorCode.enum].sort(), [...ERROR_CODES].sort());
});

// 스키마에 적힌 예시는 모두 검증을 통과해야 한다.
test('every example in the schema passes its validator', () => {
  let count = 0;
  for (const [type, def] of Object.entries<any>(defs)) {
    for (const example of def.examples ?? []) {
      count++;
      const direction = type in PAGE_MESSAGES && !(type === 'closed') ? parsePageMessage : type in HOST_MESSAGES && type !== 'closed' ? parseHostMessage : undefined;
      if (type === 'closed') {
        assert.ok(parsePageMessage(example).ok && parseHostMessage(example).ok, 'closed goes both ways');
      } else {
        assert.ok(direction, type);
        const result = direction(example);
        assert.ok(result.ok, type + ': ' + (result.ok ? '' : result.error));
      }
    }
  }
  assert.ok(count >= 12, 'examples found: ' + count);
});

test('page messages are checked field by field', () => {
  const bad: unknown[] = [
    '{', '[]', '"x"', { t: 'nope' }, { t: 'hello' },
    { t: 'hello', protocolVersion: 1, code: '', capabilities: [] },
    { t: 'hello', protocolVersion: 1, code: 'c', capabilities: ['root'] },
    { t: 'hello', protocolVersion: 1, code: 'c', capabilities: [], extra: 1 },
    { t: 'resume', protocolVersion: 1, resumeToken: 'short' },
    { t: 'state', control: 'ai', visibility: 'visible' },
    { t: 'state', control: 'user', visibility: 'gone' },
    { t: 'progress', id: 0, name: 'x' },
    { t: 'progress', id: 1.5, name: 'x' },
    { t: 'result', id: 1, ok: true },
    { t: 'result', id: 1, ok: true, result: {}, error: { code: 'internal', message: 'x' } },
    { t: 'result', id: 1, ok: false, error: { code: 'made_up', message: 'x' } },
    { t: 'result', id: 1, ok: false, result: {} },
    { t: 'closed', reason: 'Has Spaces' },
    { t: 'ready', extra: true },
  ];
  for (const message of bad) assert.equal(parsePageMessage(message).ok, false, JSON.stringify(message));
  assert.equal(parsePageMessage(JSON.stringify({ t: 'ready' })).ok, true);
  assert.equal(parsePageMessage('x'.repeat(MAX_MESSAGE_BYTES + 1)).ok, false);
});

test('host messages are checked field by field', () => {
  const jwt = 'aaa.bbb.ccc';
  const welcome = {
    t: 'welcome', protocolVersion: 1, sessionId: 's-1', subject: 'abc_DEF-123', displayName: 'Ada', proxyGrant: jwt,
    resumeToken: 'cT8mA5vN2xK0qZ7wL4yH1e', diskKey: 'A'.repeat(43), settings: { packages: { debian: ['curl'] } },
  };
  assert.ok(parseHostMessage(welcome).ok);
  // 저장 설정은 모양과 범위가 맞아야 한다(경계값은 통과, 한 칸 벗어나면 거절).
  for (const settings of [{}, { keepLogins: true, syncIntervalSeconds: 2, diskSizeMiB: 1024 }, { keepLogins: false, syncIntervalSeconds: 600, diskSizeMiB: 65536, packages: { pip: ['pandas'] } }]) {
    assert.ok(parseHostMessage({ ...welcome, settings }).ok, JSON.stringify(settings));
    assert.ok(isSettings(settings), JSON.stringify(settings));
  }
  for (const settings of [{ keepLogins: 'yes' }, { syncIntervalSeconds: 1 }, { syncIntervalSeconds: 601 }, { syncIntervalSeconds: 2.5 }, { diskSizeMiB: 1023 }, { diskSizeMiB: 65537 }, { diskSizeMiB: '4096' }, { packages: 'curl' }, { packages: null }, { keepLogin: true }]) {
    assert.equal(parseHostMessage({ ...welcome, settings }).ok, false, JSON.stringify(settings));
    assert.equal(isSettings(settings), false, JSON.stringify(settings));
  }
  assert.equal(isSettings(null), false);
  assert.equal(isSettings([]), false);
  for (const change of [
    { diskKey: 'A'.repeat(42) }, { displayName: '' }, { displayName: 'x'.repeat(101) }, { proxyGrant: 'not-a-jwt' }, { settings: { packages: { rpm: [] } } },
    { settings: { color: 'red' } }, { settings: { packages: { debian: [1] } } }, { sessionId: 'has space' },
  ]) assert.equal(parseHostMessage({ ...welcome, ...change }).ok, false, JSON.stringify(change));
  assert.equal(parseHostMessage({ t: 'request', id: 1, op: 'exec.start', args: {} }).ok, true);
  // 게스트 에이전트의 다른 동작(클립보드, 내려받기 폴더, 붙여넣기, 세션 시작)은 호스트가 보낼 수 없다.
  for (const op of ['clipboard.read', 'downloads.list', 'input.paste', 'session.start', 'exec.kill', 'files.nope']) {
    assert.equal(parseHostMessage({ t: 'request', id: 1, op, args: {} }).ok, false, op);
  }
  assert.equal(parseHostMessage({ t: 'request', id: 1, op: 'files.write', args: {}, input: 'aGk=' }).ok, true);
  assert.equal(parseHostMessage({ t: 'request', id: 1, op: 'files.write', args: {}, input: 'not base64!' }).ok, false);
  assert.equal(parseHostMessage({ t: 'request', id: 1, op: 'files.write', args: {}, input: 'AAAA'.repeat(Math.ceil(MAX_INPUT_BYTES / 3) + 1) }).ok, false);
  assert.equal(parseHostMessage({ t: 'reject', reason: 'invalid_code' }).ok, true);
  assert.equal(parseHostMessage({ t: 'reject', reason: 'because' }).ok, false);
});
