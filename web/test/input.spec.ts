import { expect } from '@playwright/test';
import { accelerator, bootGuest, clickGuest, inspectGuest, openLocalPage, test } from './session';

const page = `<!doctype html><meta charset="utf-8"><title>IME loading</title>
<style>html,body{margin:0;height:100%}textarea{position:fixed;inset:0;width:100%;height:100%;box-sizing:border-box;font:32px sans-serif}</style>
<textarea id="t"></textarea>
<script>t.addEventListener('focus',()=>{document.title='IME focused'});t.addEventListener('input',()=>{document.title='V:'+t.value.replace(/\\\\/g,'\\\\\\\\').replace(/\\n/g,'\\\\n').replace(/\\t/g,'\\\\t').replace(/ /g,'\u2423')});requestAnimationFrame(()=>requestAnimationFrame(()=>{document.title='IME ready'}))</script>`;

// 게스트 제목은 공백을 접어 보이므로 페이지가 공백과 줄바꿈을 눈에 보이는 글자로 바꿔 싣는다. 같은 변환을 기대값에도 쓴다.
const visible = (value: string) => 'V:' + value.replace(/\\/g, '\\\\').replace(/\n/g, '\\n').replace(/\t/g, '\\t').replace(/ /g, '\u2423');

// 한글 "홍길동 변호사"를 음절마다 조합 단계(자모 → 음절)를 거쳐 입력한다. 마지막 단계가 확정이다.
const syllables = [['ㅎ', '호', '홍'], ['ㄱ', '기', '길'], ['ㄷ', '도', '동'], [' '], ['ㅂ', '벼', '변'], ['ㅎ', '호'], ['ㅅ', '사']];

async function typeKorean(browser: import('@playwright/test').Page) {
  const cdp = await browser.context().newCDPSession(browser);
  for (const steps of syllables) {
    for (const text of steps.slice(0, -1)) await cdp.send('Input.imeSetComposition', { text, selectionStart: text.length, selectionEnd: text.length });
    await cdp.send('Input.insertText', { text: steps.at(-1)! });
  }
  await cdp.detach();
}

const text = async (guest: Awaited<ReturnType<typeof inspectGuest>>) => (await guest.title()).trim().replace(/ - Chromium$/, '');

test('korean composition reaches a guest text field and the address bar', async ({ guestPage }) => {
  const guest = await bootGuest(guestPage);
  try {
    await openLocalPage(guestPage, guest, 'ime.html', page);
    await expect.poll(() => text(guest), { timeout: 30_000 }).toBe('IME ready');
    await clickGuest(guestPage, 300, 400);
    await expect.poll(() => text(guest), { timeout: 30_000 }).toBe('IME focused');
    await typeKorean(guestPage);
    await expect.poll(() => text(guest), { timeout: 30_000 }).toBe(visible('홍길동 변호사'));
    // 조합 중 키가 evdev로 새지 않았으므로 자모가 따로 들어가지 않았다.
    console.log('guest_text_field', await text(guest));

    await clickGuest(guestPage, 240, 62);
    await guestPage.keyboard.press('Control+a');
    await typeKorean(guestPage);
    // 주소창 글자는 게스트 복사로 읽는다.
    await guestPage.waitForTimeout(1500);
    await guestPage.screenshot({ path: (process.env.TEST_OUTPUT_DIR ?? '.') + '/kr-omnibox.png' });
    await guestPage.keyboard.press('Control+a');
    await guestPage.keyboard.press('Control+c');
    await expect.poll(async () => (await guest.clipboard().catch(() => '')).trim(), { timeout: 15_000 }).toBe('홍길동 변호사');
    console.log('guest_address_bar', (await guest.clipboard()).trim());
  } finally {
    await guest.close();
  }
});

test('clipboard text moves both ways', async ({ guestPage }) => {
  const guest = await bootGuest(guestPage);
  try {
    await openLocalPage(guestPage, guest, 'ime.html', page);
    await expect.poll(() => text(guest), { timeout: 30_000 }).toBe('IME ready');
    await clickGuest(guestPage, 300, 400);
    await expect.poll(() => text(guest), { timeout: 30_000 }).toBe('IME focused');
    const accel = await accelerator(guestPage);

    // 호스트 → 게스트
    const sent = '호스트에서 붙여넣기 😀 line2\n\tIndented  two spaces';
    await guestPage.evaluate((value) => navigator.clipboard.writeText(value), sent);
    await guestPage.keyboard.press(accel + '+v');
    await expect.poll(() => text(guest), { timeout: 30_000 }).toBe(visible(sent));
    console.log('host_to_guest_paste', JSON.stringify(sent));

    // 게스트 → 호스트: 호스트 클립보드에 다른 값을 둔 뒤 게스트에서 글을 복사하면 호스트 값이 바뀐다.
    const copied = '게스트에서 복사한 글 ✓';
    await guestPage.keyboard.press(accel + '+a');
    await guestPage.keyboard.press('Delete');
    await guestPage.evaluate(() => navigator.clipboard.writeText('stale host value'));
    await guestPage.keyboard.insertText(copied);
    await expect.poll(() => text(guest), { timeout: 30_000 }).toBe(visible(copied));
    await guestPage.keyboard.press(accel + '+a');
    await guestPage.keyboard.press(accel + '+c');
    await expect.poll(() => guestPage.evaluate(() => navigator.clipboard.readText()), { timeout: 15_000 }).toBe(copied);
    console.log('guest_to_host_copy', copied);
  } finally {
    await guest.close();
  }
});
