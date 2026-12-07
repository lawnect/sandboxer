<script lang="ts">
  import { Badge } from '$lib/components/ui/badge/index.js';
  import { cn } from '$lib/utils.js';

  // 상태 배지. 정상은 초록, 대기·주의는 노랑, 문제는 빨강, 꺼짐은 회색으로 표시합니다.
  let { label, tone, class: className = '' }: { label: string; tone: 'ok' | 'warn' | 'bad' | 'off'; class?: string } = $props();

  const tones = {
    ok: 'bg-emerald-500/10 text-emerald-700 dark:bg-emerald-400/15 dark:text-emerald-300',
    warn: 'bg-amber-500/15 text-amber-800 dark:bg-amber-400/15 dark:text-amber-300',
    bad: 'bg-destructive/10 text-destructive dark:bg-destructive/20',
    off: 'bg-muted text-muted-foreground',
  } as const;
</script>

<Badge variant="secondary" class={cn('cursor-default select-none', tones[tone], className)}>{label}</Badge>
