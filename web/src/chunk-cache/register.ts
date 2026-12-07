// 서비스 워커(이미지 조각 캐시)를 등록하고 저장 공간을 요청한다. 부팅 전에 끝내야 이미지 읽기가 캐시를 지난다.

export type CacheState = 'persistent' | 'best-effort' | 'off';

const script = '/chunk-cache.js';

// 등록은 이 한 가지 주소만 만든다. Trusted Types 정책이 다른 주소를 거절한다.
type ScriptURLPolicy = { createScriptURL(value: string): string };
const trusted = (globalThis as { trustedTypes?: { createPolicy(name: string, rules: ScriptURLPolicy): ScriptURLPolicy } }).trustedTypes;
const policy = trusted?.createPolicy('sandboxer-chunk-cache', {
  createScriptURL(path: string) {
    if (path !== script) throw Error('Invalid service worker URL');
    return path;
  },
});

// 서비스 워커가 켜져 컨트롤러가 될 때까지 기다린다. 막혀 있거나 오래 걸리면 캐시 없이 이어 간다.
async function activate(): Promise<boolean> {
  if (!('serviceWorker' in navigator)) return false;
  try {
    await navigator.serviceWorker.register(policy?.createScriptURL(script) ?? script, { scope: '/' });
    const registration = await navigator.serviceWorker.ready;
    if (registration.active && !navigator.serviceWorker.controller) {
      // 처음 방문이면 워커가 켜진 직후에 페이지를 맡는다(clients.claim).
      await new Promise<void>((resolve) => {
        const done = () => {
          clearTimeout(timer);
          navigator.serviceWorker.removeEventListener('controllerchange', done);
          resolve();
        };
        const timer = setTimeout(done, 3000);
        navigator.serviceWorker.addEventListener('controllerchange', done, { once: true });
      });
    }
    return Boolean(navigator.serviceWorker.controller);
  } catch (error) {
    console.warn('Image cache unavailable: service worker registration failed', error);
    return false;
  }
}

// 이미지 조각 캐시를 켠다. 돌려주는 값은 화면에 보여 줄 저장 상태다.
export async function registerChunkCache(): Promise<CacheState> {
  if (!(await activate())) return 'off';
  const storage = navigator.storage;
  if (!storage?.getDirectory) return 'off';
  try {
    // 영구 보관을 요청한다. 브라우저가 거절해도 캐시는 쓰되 정리될 수 있다고 알린다.
    if (await storage.persisted()) return 'persistent';
    return (await storage.persist()) ? 'persistent' : 'best-effort';
  } catch (error) {
    console.warn('Persistent storage request failed', error);
    return 'best-effort';
  }
}
