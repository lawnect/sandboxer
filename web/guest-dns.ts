// Wisp 주소(`/wisp/<세션 id>/`)에서 프록시 세션 id를 꺼낸다. 개발 서버의 `/wisp/`에는 세션이 없다.
// 운영 서버는 게스트 이름 풀이도 열린 프록시 세션이 있어야 받는다.
export function proxySessionOf(servers: unknown, base = 'http://localhost'): string | undefined {
  const first = Array.isArray(servers) ? servers[0] : servers;
  if (typeof first !== 'string') return undefined;
  try {
    return /^\/wisp\/([A-Za-z0-9_-]{20,64})\/?$/.exec(new URL(first, base).pathname)?.[1];
  } catch {
    return undefined;
  }
}

// 게스트 이름 풀이. 서버가 이름을 풀면 그 주소를 쓰고, 서버가 null을 돌려주면(상위 프록시 모드) SDK의 가상 주소를 쓴다.
// 가상 주소로 오는 연결은 Wisp가 이름으로 받아 상위 프록시가 이름을 풀게 한다.
export async function resolveGuestName(
  name: string,
  virtualLookup?: (name: string) => Promise<string[]>,
  servers?: unknown,
): Promise<string[]> {
  const endpoint = new URL('/dns', self.location.origin);
  endpoint.searchParams.set('name', name);
  const session = proxySessionOf(servers, self.location.origin);
  const headers: Record<string, string> = { 'X-Guest-DNS': '1' };
  if (session) headers['X-Sandboxer-Session'] = session;
  const response = await fetch(endpoint, { headers, cache: 'no-store' });
  if (!response.ok) throw Error('Guest DNS resolver unavailable');
  const answers: string[] | null = await response.json();
  if (answers === null) {
    if (!virtualLookup) throw Error('Guest DNS resolver unavailable');
    return virtualLookup(name);
  }
  return answers;
}
