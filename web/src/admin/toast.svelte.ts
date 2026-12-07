import { toast } from 'svelte-sonner';
import { translations } from './i18n.svelte';

const t = translations(
  { copied: 'Copied to clipboard', copyFailed: 'Failed to copy. Select the text and copy it manually.' },
  { copied: '클립보드에 복사되었습니다', copyFailed: '복사에 실패했습니다. 텍스트를 직접 선택해 복사해 주세요.' },
);

export async function copyToClipboard(value: string): Promise<void> {
  try {
    await navigator.clipboard.writeText(value);
    toast.success(t().copied);
  } catch {
    toast.error(t().copyFailed);
  }
}
