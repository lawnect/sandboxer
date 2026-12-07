<script lang="ts">
  import { Button } from '$lib/components/ui/button/index.js';
  import { Warning, Info, CheckmarkCircle } from '../icons';
  import { endTitle, hostText, reasonText } from '../host/text';
  import type { HostFlow } from '../host/flow.svelte';

  // 화면 가운데의 호스트 안내 두 가지.
  //   - 요청 확인: 호스트가 연 새 창에서 "<호스트>에서 샌드박스 사용을 요청합니다"와 [취소]·[확인]. 호스트 이름은 서버에 등록된 이름이고 글자로만 그린다.
  //   - 끝남: 세션이 끝났거나 시작하지 못했을 때. 이유는 사전의 문장만 보이고 호스트가 준 글은 싣지 않는다.
  let { flow }: { flow: HostFlow } = $props();
  const ended = $derived(flow.ended);
  let dialogEl = $state<HTMLDivElement | null>(null);

  $effect(() => {
    if (flow.phase === 'confirming') dialogEl?.focus();
  });
</script>

{#if flow.phase === 'confirming'}
  <div class="absolute inset-0 z-20 grid place-items-center bg-muted/85 p-4 dark:bg-background/90">
    <div bind:this={dialogEl} tabindex="-1" class="w-full max-w-md border border-border bg-card p-6 text-card-foreground shadow-sm focus:outline-none" role="dialog" aria-modal="true" aria-labelledby="host-request-title" data-host-request onkeydown={(e) => { if (e.key === 'Escape') { e.preventDefault(); flow.cancel(); } }}>
      <h1 id="host-request-title" class="m-0 text-base leading-relaxed font-medium text-foreground">
        <strong class="font-semibold">{flow.hostName}</strong>{hostText().request}
      </h1>
      <div class="mt-6 flex justify-end gap-2">
        <Button variant="outline" class="min-w-20" data-action="cancel" onclick={() => flow.cancel()}>{hostText().cancel}</Button>
        <Button class="min-w-20" data-action="confirm" onclick={() => flow.confirm()}>{hostText().confirm}</Button>
      </div>
    </div>
  </div>
{:else if ended}
  <div class="absolute inset-0 z-20 grid place-items-center bg-muted/85 p-4 dark:bg-background/90">
    <section class="host-panel w-full max-w-md border border-border bg-card p-6 text-card-foreground shadow-sm" role="alert" data-ended={ended.reason} data-kind={ended.kind} aria-labelledby="host-panel-title">
      <div class="flex items-start gap-3">
        {#if ended.kind === 'failed'}
          <Warning class="mt-0.5 size-4 shrink-0 text-destructive" aria-hidden="true" />
        {:else if ended.kind === 'moved'}
          <CheckmarkCircle class="mt-0.5 size-4 shrink-0 text-emerald-600 dark:text-emerald-400" aria-hidden="true" />
        {:else}
          <Info class="mt-0.5 size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
        {/if}
        <div class="grid min-w-0 flex-1 gap-1.5">
          <h1 id="host-panel-title" class="m-0 text-sm font-semibold leading-snug text-foreground">{endTitle(ended.kind)}</h1>
          <p class="m-0 text-xs leading-relaxed text-muted-foreground">{reasonText(ended.reason)}</p>
        </div>
      </div>
      {#if ended.kind !== 'moved' && flow.hostId}
        <div class="mt-5 flex justify-end">
          <Button size="sm" variant="outline" data-action="reopen" onclick={() => flow.reopen()}>{hostText().reopen}</Button>
        </div>
      {/if}
    </section>
  </div>
{/if}
