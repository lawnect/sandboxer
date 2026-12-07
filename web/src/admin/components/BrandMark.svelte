<script lang="ts">
  import { cn } from '$lib/utils.js';
  import { Cube24 } from '../icons';

  // 제품 표시: 강조색 사각형 안의 상자 아이콘. 별도 이미지 파일 없이 테마 색을 따릅니다.
  let { class: className = 'size-8' }: { class?: string } = $props();
</script>

<span class={cn('inline-grid place-items-center bg-primary text-primary-foreground', className)} aria-hidden="true"><Cube24 class="size-3/5" /></span>
