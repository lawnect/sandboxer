import { expect, type Page } from '@playwright/test';
import { clickGuest, inspectGuest, typeURL } from './session.ts';

function guestButton() {
  const button = document.querySelector('button')!;
  const marker = document.querySelector<HTMLElement>('#marker')!;
  let clicks = 0,
    frame = 0;
  button.onclick = (event) => {
    document.title = 'CLICKED ' + ++clicks + ' @ ' + event.clientX + ',' + event.clientY;
    button.classList.toggle('green');
  };
  function animate() {
    marker.style.backgroundColor = 'rgb(' + (++frame % 240) + ',64,32)';
    requestAnimationFrame(animate);
  }
  requestAnimationFrame(animate);
}

export async function measureClicks(page: Page) {
  const guest = await inspectGuest(page);
  try {
    // S0와 같은 단추 색, 계속 바뀌는 프레임 표식, 클릭과 떨어진 관측점을 사용한다.
    for (const [name, body] of [
      [
        'click.html',
        '<!doctype html><html lang="en"><title>Click timing</title><link rel="stylesheet" href="click.css"><button>Click</button><div id="marker"></div><input placeholder="Test input"><script src="click.js"></script></html>',
      ],
      [
        'click.css',
        'html,body{height:100%;margin:0;background:#363b40;font:18px sans-serif}button{position:absolute;inset:15% 6% 15%;background:#ea2589;border:0;font:30px sans-serif}input{position:absolute;bottom:0;left:0;width:75%}button.green{background:#21ce55}#marker{position:absolute;pointer-events:none;left:35%;top:32%;width:30%;height:16%}',
      ],
      ['click.js', '(' + guestButton.toString() + ')();'],
    ])
      await guest.exec('tee', ['/home/browser/' + name], body);
    await clickGuest(page, 240, 62);
    await page.keyboard.press('Control+a');
    await typeURL(page, 'file:///home/browser/click.html');
    const isPink = () => {
      const ctx = document.querySelector('canvas')!.getContext('2d')!;
      return (
        Array.from(ctx.getImageData(210, 370, 1, 1).data)
          .slice(0, 3)
          .join() === '234,37,137'
      );
    };
    await page.waitForFunction(isPink, undefined, { timeout: 30000 });
    // S0처럼 시작 직후의 부하가 가라앉은 뒤 같은 입력 경로로 잰다.
    const activity = await page.locator('canvas').evaluate(
      (c: HTMLCanvasElement) =>
        new Promise<{ draws: number; changes: number; drawMs: number; elapsed: number }>(
          (resolve) => {
            const ctx = c.getContext('2d')!,
              original = ctx.putImageData,
              start = performance.now();
            let draws = 0,
              changes = 0,
              drawMs = 0,
              last = -1;
            ctx.putImageData = function (...args: [ImageData, number, number]) {
              const before = performance.now();
              Reflect.apply(original, this, args);
              drawMs += performance.now() - before;
              draws++;
              const im = args[0],
                i = (Math.floor(im.height * 0.46) * im.width + Math.floor(im.width * 0.5)) * 4;
              if (im.data[i + 1] === 64 && im.data[i + 2] === 32 && im.data[i] !== last) {
                changes++;
                last = im.data[i];
              }
            };
            setTimeout(() => {
              ctx.putImageData = original;
              resolve({ draws, changes, drawMs, elapsed: performance.now() - start });
            }, 5000);
          },
        ),
    );
    expect(activity.changes).toBeGreaterThan(1);
    console.log('guest_marker_activity', JSON.stringify(activity));
    const samples: number[] = [];
    for (let i = 1; i <= 12; i++) {
      const pending = await page.locator('canvas').evaluateHandle(
        (c: HTMLCanvasElement, want: string) => ({
          timing: new Promise<{ ms: number; frames: number }>((resolve, reject) => {
            c.addEventListener(
              'pointerdown',
              () => {
                const begin = performance.now(),
                  ctx = c.getContext('2d')!;
                let frames = 0;
                const original = ctx.putImageData;
                const timer = setTimeout(() => {
                  ctx.putImageData = original;
                  reject(Error('Guest button failed to change color'));
                }, 10000);
                // 원래 그리기를 먼저 수행한다. S0와 같이 방금 그린 원본 픽셀에서 색 변화를 관측한다.
                ctx.putImageData = function (...args: [ImageData, number, number]) {
                  Reflect.apply(original, this, args);
                  frames++;
                  const image = args[0],
                    i = (370 * image.width + 210) * 4;
                  if ([image.data[i], image.data[i + 1], image.data[i + 2]].join() === want) {
                    const ms = performance.now() - begin;
                    ctx.putImageData = original;
                    clearTimeout(timer);
                    resolve({ ms, frames });
                  }
                };
              },
              { once: true, capture: true },
            );
          }),
        }),
        i % 2 ? '33,206,85' : '234,37,137',
      );
      await clickGuest(page, 240, 340);
      const sample = await pending.evaluate((h) => h.timing);
      await pending.dispose();
      let title = '';
      await expect
        .poll(async () => (title = (await guest.title()).trim()))
        .toMatch(new RegExp('^CLICKED ' + i + ' @ [0-9]+,[0-9]+'));
      console.log('guest_button_click', i, JSON.stringify(sample), title);
      samples.push(sample.ms);
      await page.waitForTimeout(350);
    }
    const sorted = samples.toSorted((a, b) => a - b);
    const median = (sorted[5] + sorted[6]) / 2;
    console.log('guest_button_median_ms', median.toFixed(1), 'samples', samples.length);
    return median;
  } finally {
    await guest.close();
  }
}
