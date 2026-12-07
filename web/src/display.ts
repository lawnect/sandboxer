// 게스트 화면의 크기를 정하고 프레임을 캔버스에 그린다.
import type { WorkerKernel } from 'unkernel/web';

// SDK는 게스트 화면을 100만 화소까지 받는다. 이를 넘으면 정수로 나눠 줄이므로 상한 안에서 가장 크게 잡는다.
// 고정된 SDK의 `CreateKernelOptions.display` 설명과 같은 값이다.
export const MAX_PIXELS = 1_000_000;
// Chromium의 도구 모음이 접히지 않는 최소 크기. 이보다 좁은 창에서는 캔버스를 줄여 보인다.
const MIN_WIDTH = 640;
const MIN_HEIGHT = 400;

export type GuestSize = { width: number; height: number };

// 화면 영역(CSS 화소)과 화면 배율에 맞춰 게스트 화면 크기를 정한다.
// 창의 모양을 따라가되 화소 상한 안에서 가장 크게, 가로·세로는 8의 배수로 맞춘다.
export function chooseGuestSize(cssWidth: number, cssHeight: number, ratio = 1): GuestSize {
  if (!(cssWidth > 0 && cssHeight > 0 && ratio > 0)) return { width: 1200, height: 800 };
  let width = cssWidth * ratio;
  let height = cssHeight * ratio;
  const grow = Math.max(1, MIN_WIDTH / width, MIN_HEIGHT / height);
  width *= grow;
  height *= grow;
  const shrink = Math.min(1, Math.sqrt(MAX_PIXELS / (width * height)));
  width = Math.floor((width * shrink) / 8) * 8;
  height = Math.floor((height * shrink) / 8) * 8;
  return { width: Math.max(8, width), height: Math.max(8, height) };
}

// SDK 프레임 번호가 바뀔 때만 변환해서 그린다. 바뀌지 않았으면 새 프레임을 요청만 한다.
export function startRender(vm: WorkerKernel, canvas: HTMLCanvasElement, signal: AbortSignal) {
  const ctx = canvas.getContext('2d', { alpha: false });
  if (!ctx) throw Error('Canvas unavailable');
  const pixels = ctx.createImageData(canvas.width, canvas.height);
  let lastSequence = -1;
  let request = 0;
  const render = () => {
    if (signal.aborted) return;
    const sequence = vm.frameSeq;
    if (sequence === lastSequence) {
      vm.requestFrame();
      if (!signal.aborted) request = requestAnimationFrame(render);
      return;
    }
    const frame = vm.frame(pixels.data);
    if (frame && frame.width === pixels.width && frame.height === pixels.height) {
      if (frame.data !== pixels.data) pixels.data.set(frame.data);
      ctx.putImageData(pixels, 0, 0);
      lastSequence = sequence;
    }
    if (!signal.aborted) request = requestAnimationFrame(render);
  };
  if (signal.aborted) return () => {};
  render();
  signal.addEventListener('abort', () => cancelAnimationFrame(request), { once: true });
  return () => cancelAnimationFrame(request);
}
