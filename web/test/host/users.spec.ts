import { expect, test } from '@playwright/test';
import type { Development } from '../../../examples/minimal-host/src/dev.ts';
import { openBrowser, openSandbox, signIn, startEnvironment, waitReady } from './session.ts';

let dev: Development;
test.beforeAll(async () => { dev = await startEnvironment('users', { portBase: 18128 }); });
test.afterAll(async () => { await dev?.stop(); });

test('two users on one host get two windows, two storage slots and separate sandboxes', async () => {
  const [a, b] = [await openBrowser(), await openBrowser()];
  try {
    const hostA = await a.open();
    const hostB = await b.open();
    await signIn(hostA, dev.host.url, 'alice');
    await signIn(hostB, dev.host.url, 'bob');
    const [sandboxA, sandboxB] = [await openSandbox(hostA), await openSandbox(hostB)];
    await Promise.all([waitReady(sandboxA), waitReady(sandboxB)]);
    await expect(sandboxA.locator('[data-host-label]')).toContainText('alice');
    await expect(sandboxB.locator('[data-host-label]')).toContainText('bob');
    await expect(sandboxA.locator('[data-host-label]')).not.toContainText('bob');
    const slots = [await sandboxA.locator('main').getAttribute('data-slot'), await sandboxB.locator('main').getAttribute('data-slot')];
    expect(slots[0]).toMatch(/^[0-9a-f]{32}$/);
    expect(slots[1]).toMatch(/^[0-9a-f]{32}$/);
    expect(slots[0], 'one slot per user').not.toBe(slots[1]);

    const hostSessions = dev.host.host.sessions().filter((s) => s.isReady);
    expect(hostSessions).toHaveLength(2);
    expect(new Set(hostSessions.map((s) => s.subject)).size).toBe(2);
    for (const session of hostSessions) expect(session.subject, 'no raw user id in the subject').not.toMatch(/alice|bob/);

    // 서로의 샌드박스가 아니다: 한쪽에 만든 파일이 다른 쪽에 없다.
    const [sessionA, sessionB] = [dev.host.host.sessionForUser('user:alice')!, dev.host.host.sessionForUser('user:bob')!];
    await sessionA.files.write('/home/agent/only-alice.txt', 'a');
    expect((await sessionA.files.list('/home/agent')).entries.map((e) => e.name)).toContain('only-alice.txt');
    expect((await sessionB.files.list('/home/agent')).entries.map((e) => e.name)).not.toContain('only-alice.txt');

    // 한 사람의 제어가 다른 사람의 샌드박스를 붙잡지 않는다.
    await sandboxA.locator('canvas').click({ position: { x: 100, y: 100 } });
    await expect.poll(() => sessionA.control).toBe('user');
    expect(sessionB.control).toBe('agent');
    expect((await sessionB.exec({ shell: 'echo bob-still-works' })).stdout.toString()).toBe('bob-still-works\n');
    expect(a.problems).toEqual([]);
    expect(b.problems).toEqual([]);
  } finally {
    await a.close();
    await b.close();
  }
});
