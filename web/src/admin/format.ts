import { i18n, intlLocale } from './i18n.svelte';

export function formatBytes(bytes: number): string {
  const locale = intlLocale();
  const fixed = (value: number, digits: number) => value.toLocaleString(locale, { minimumFractionDigits: digits, maximumFractionDigits: digits });
  if (bytes < 1024) return `${bytes.toLocaleString(locale)} B`;
  if (bytes < 1024 * 1024) return `${fixed(bytes / 1024, 1)} KB`;
  if (bytes < 1024 * 1024 * 1024) return `${fixed(bytes / 1024 / 1024, 1)} MB`;
  return `${fixed(bytes / 1024 / 1024 / 1024, 2)} GB`;
}

export function formatClock(at: string): string {
  return new Date(at).toLocaleTimeString(intlLocale(), { hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23' });
}

export function formatDay(at: string): string {
  return new Date(at).toLocaleDateString(intlLocale(), { dateStyle: 'medium' });
}

export function formatDateTime(at: string): string {
  return new Date(at).toLocaleString(intlLocale(), { dateStyle: 'medium', timeStyle: 'short', hourCycle: 'h23' });
}

// 방금 전·몇 분 전처럼 가까운 시각은 상대 표현으로, 오래된 시각은 날짜로 보여 줍니다.
export function formatAgo(at: string, now = Date.now()): string {
  const seconds = Math.round((Date.parse(at) - now) / 1000);
  const abs = Math.abs(seconds);
  if (abs < 60) return i18n.locale === 'ko' ? '방금 전' : 'Just now';
  const rtf = new Intl.RelativeTimeFormat(intlLocale(), { numeric: 'auto' });
  if (abs < 3600) return rtf.format(Math.round(seconds / 60), 'minute');
  if (abs < 86400) return rtf.format(Math.round(seconds / 3600), 'hour');
  if (abs < 86400 * 7) return rtf.format(Math.round(seconds / 86400), 'day');
  return formatDay(at);
}
