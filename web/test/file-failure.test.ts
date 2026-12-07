import assert from 'node:assert/strict';
import { test } from 'node:test';
import { AgentError } from '../src/agent/connection.ts';
import { failureOf } from '../src/file-failure.ts';

test('guest agent error codes become file panel failures', () => {
  assert.equal(failureOf(new AgentError('invalid_path', 'file name contains a path separator')), 'name');
  assert.equal(failureOf(new AgentError('too_large', 'not enough free space')), 'space');
  assert.equal(failureOf(new AgentError('exited', 'The guest agent is not running')), 'stopped');
  assert.equal(failureOf(new AgentError('not_found', 'no such file')), 'missing');
});

test('unknown codes and plain errors fall back to the general failure', () => {
  assert.equal(failureOf(new AgentError('io_error', 'received 3 bytes, expected 10')), 'other');
  assert.equal(failureOf(Error('network')), 'other');
  assert.equal(failureOf('text'), 'other');
});
