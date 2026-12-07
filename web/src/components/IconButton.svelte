<script lang="ts">
  import { mergeProps } from 'bits-ui';
  import { Button, type ButtonProps } from '$lib/components/ui/button/index.js';
  import * as Tooltip from '$lib/components/ui/tooltip/index.js';
  import type { IconComponent } from '../icons';

  // 아이콘만 있는 단추. label은 접근성 이름이자 툴팁이고, 더 긴 설명이 필요하면 tip을 넘긴다(접근성 이름은 label 그대로).
  let { label, tip, icon: Icon, variant = 'ghost', size = 'icon-sm', side = 'bottom', align = 'center', ...rest }: Omit<ButtonProps, 'children'> & {
    label: string;
    tip?: string;
    icon: IconComponent;
    side?: 'top' | 'bottom' | 'left' | 'right';
    // 화면 가장자리의 단추는 툴팁이 잘리지 않게 start·end로 맞춘다.
    align?: 'start' | 'center' | 'end';
  } = $props();
</script>

<Tooltip.Root>
  <Tooltip.Trigger>
    {#snippet child({ props })}
      <Button {...mergeProps(props, rest)} {variant} {size} aria-label={label}><Icon aria-hidden="true" /></Button>
    {/snippet}
  </Tooltip.Trigger>
  <Tooltip.Content {side} {align} class="whitespace-pre-line">{tip ?? label}</Tooltip.Content>
</Tooltip.Root>
