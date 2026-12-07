import { localizePath, stripLocale } from './i18n.svelte';
import type { PageKey } from './types';

export const pagePath: Record<PageKey, string> = {
  overview: '/',
  hosts: '/hosts',
  software: '/software',
  network: '/network',
  images: '/images',
  admins: '/admins',
  audit: '/audit',
};

// 링크와 history에는 현재 언어의 접두사를 붙인 주소를 사용합니다.
export function pageHref(page: PageKey): string {
  return localizePath(pagePath[page]);
}

export const newHostSegment = 'new';

export function hostPath(id: string): string {
  return localizePath(`${pagePath.hosts}/${encodeURIComponent(id)}`);
}

export function newHostPath(): string {
  return localizePath(`${pagePath.hosts}/${newHostSegment}`);
}

// /hosts/<id> 꼴이면 id(또는 new)를 돌려줍니다.
export function hostSegmentFromPath(pathname: string): string | null {
  const path = stripLocale(pathname).replace(/\/+$/, '');
  if (!path.startsWith(`${pagePath.hosts}/`)) return null;
  const encoded = path.slice(pagePath.hosts.length + 1);
  if (!encoded || encoded.includes('/')) return null;
  try { return decodeURIComponent(encoded); } catch { return null; }
}

export function pageFromPath(pathname: string): PageKey {
  const path = stripLocale(pathname).replace(/\/+$/, '') || '/';
  if (hostSegmentFromPath(path)) return 'hosts';
  return (Object.keys(pagePath) as PageKey[]).find((page) => pagePath[page] === path) ?? 'overview';
}
