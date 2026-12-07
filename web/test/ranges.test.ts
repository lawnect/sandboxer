import assert from 'node:assert/strict';
import { test } from 'node:test';
import { chunkLength, chunkSpan, parseRange, runsOf, sliceOf, toHex } from '../src/chunk-cache/ranges.ts';

const cs = 262144;
const size = cs * 4 + 100; // 마지막 조각이 100바이트인 이미지

test('parses closed and open ranges and clamps the end to the image', () => {
  assert.deepEqual(parseRange('bytes=0-262143', size), { start: 0, end: 262143 });
  assert.deepEqual(parseRange('bytes=262144-', size), { start: 262144, end: size - 1 });
  assert.deepEqual(parseRange('bytes=1048576-9999999', size), { start: 1048576, end: size - 1 });
});

test('refuses ranges it cannot serve from chunks', () => {
  for (const header of ['bytes=-100', 'bytes=0-1,5-9', 'items=0-1', 'bytes=5-1', `bytes=${size}-`, 'bytes=a-b', '']) {
    assert.equal(parseRange(header, size), undefined, header);
  }
  assert.equal(parseRange('bytes=0-1', 0), undefined);
});

test('maps a range spanning several chunks and a short last chunk', () => {
  const span = { start: cs - 10, end: cs * 3 + 5 };
  assert.deepEqual(chunkSpan(span, cs), { first: 0, last: 3 });
  assert.equal(chunkLength(0, cs, size), cs);
  assert.equal(chunkLength(4, cs, size), 100);
  assert.deepEqual(sliceOf(0, span, cs, cs), { from: cs - 10, to: cs });
  assert.deepEqual(sliceOf(1, span, cs, cs), { from: 0, to: cs });
  assert.deepEqual(sliceOf(3, span, cs, cs), { from: 0, to: 6 });
  const tail = { start: cs * 4, end: size - 1 };
  assert.deepEqual(sliceOf(4, tail, cs, chunkLength(4, cs, size)), { from: 0, to: 100 });
});

test('slices of a spanning range add up to the requested bytes', () => {
  const span = { start: 12345, end: cs * 2 + 777 };
  const { first, last } = chunkSpan(span, cs);
  let total = 0;
  for (let i = first; i <= last; i++) {
    const { from, to } = sliceOf(i, span, cs, chunkLength(i, cs, size));
    total += to - from;
  }
  assert.equal(total, span.end - span.start + 1);
});

test('groups missing chunks into runs of at most the limit', () => {
  assert.deepEqual(runsOf([5, 3, 4, 9, 10, 4], 16), [{ first: 3, last: 5 }, { first: 9, last: 10 }]);
  assert.deepEqual(runsOf([0, 1, 2, 3, 4], 2), [{ first: 0, last: 1 }, { first: 2, last: 3 }, { first: 4, last: 4 }]);
  assert.deepEqual(runsOf([], 4), []);
});

test('hex encoding', () => {
  assert.equal(toHex(new Uint8Array([0, 15, 255]).buffer), '000fff');
});
