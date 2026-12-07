<script lang="ts">
  import { Badge } from '$lib/components/ui/badge';
  import { Button } from '$lib/components/ui/button/index.js';
  import * as Tooltip from '$lib/components/ui/tooltip/index.js';
  import { Person, Bot, ArrowReply, EyeOff, Pause, PlugDisconnected, WifiOff } from '../icons';
  import { hostText } from '../host/text';
  import type { HostFlow } from '../host/flow.svelte';

  // 호스트에서 연 세션의 줄: "호스트 이름 · 이용자 이름", 누가 제어하는지, AI에게 돌려주기, 숨김·정지·끊김 표시.
  // 호스트가 준 글(이름)은 글자로만 그린다.
  let { flow }: { flow: HostFlow } = $props();
</script>

<!-- 상단 막대 한 줄 안에 들어간다: 상태 배지 오른쪽의 세로줄 뒤에 이름, 그 오른쪽 끝에 제어 상태와 단추. 좁은 창(sm 미만)에서는 둘째 줄을 통째로 쓴다. -->
<div class="order-last flex w-full min-w-0 flex-wrap items-center justify-between gap-x-3 gap-y-1.5 border-t border-border/60 pt-1.5 sm:order-none sm:w-auto sm:flex-1 sm:border-t-0 sm:border-l sm:border-border sm:pt-0 sm:pl-3" role="group" aria-label={hostText().sessionBar} data-host-bar data-control={flow.control} data-visibility={flow.visibility}>
  <span class="min-w-0 flex-1 basis-24 truncate text-xs" data-host-label title={flow.hostName + ' · ' + flow.displayName}>
    <span class="font-semibold text-foreground">{flow.hostName}</span><span class="text-muted-foreground"><span class="px-1.5 opacity-60" aria-hidden="true">·</span>{flow.displayName}</span>
  </span>
  <div class="flex flex-wrap items-center gap-1.5">
    {#if flow.reconnecting}
      <Badge variant="outline" class="h-6 gap-1 border-amber-500/40 bg-amber-500/10 px-2 text-amber-800 dark:text-amber-300" data-badge="reconnecting" role="status"><PlugDisconnected class="size-3.5" aria-hidden="true" />{hostText().reconnecting}</Badge>
    {/if}
    {#if flow.networkEnded}
      <Badge variant="outline" class="h-6 gap-1 border-amber-500/40 bg-amber-500/10 px-2 text-amber-800 dark:text-amber-300" data-badge="network"><WifiOff class="size-3.5" aria-hidden="true" />{hostText().networkEnded}</Badge>
    {/if}
    {#if flow.visibility !== 'visible'}
      <Badge variant="outline" class="h-6 gap-1 px-2 text-muted-foreground" data-badge="visibility">
        {#if flow.visibility === 'hidden'}<EyeOff class="size-3.5" aria-hidden="true" />{hostText().hidden}{:else}<Pause class="size-3.5" aria-hidden="true" />{hostText().frozen}{/if}
      </Badge>
    {/if}
    {#if flow.control === 'user' && flow.held > 0}
      <span class="meta px-1" data-held>{hostText().held(flow.held)}</span>
    {/if}
    <!-- AI 제어는 윤곽선 배지, 이용자 제어는 채운 배지로 구분한다. -->
    <Badge variant={flow.control === 'user' ? 'default' : 'outline'} class={`h-6 gap-1.5 px-2 ${flow.control === 'agent' ? 'text-muted-foreground' : ''}`} data-badge="control" role="status">
      {#if flow.control === 'user'}<Person class="size-3.5" aria-hidden="true" />{hostText().controlUser}{:else}<Bot class="size-3.5" aria-hidden="true" />{hostText().controlAgent}{/if}
    </Badge>
    {#if flow.control === 'user'}
      <Tooltip.Root>
        <Tooltip.Trigger>
          {#snippet child({ props })}
            <Button {...props} size="xs" variant="outline" class="h-6 gap-1 px-2" data-action="give-back" onclick={() => flow.giveBack()}><ArrowReply class="size-3.5" aria-hidden="true" />{hostText().giveBack}</Button>
          {/snippet}
        </Tooltip.Trigger>
        <Tooltip.Content side="bottom" align="end" class="max-w-xs whitespace-pre-line">{hostText().giveBackTip}</Tooltip.Content>
      </Tooltip.Root>
    {/if}
  </div>
</div>
