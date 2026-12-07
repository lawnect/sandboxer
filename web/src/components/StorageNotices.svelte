<script lang="ts">
  import * as Alert from '$lib/components/ui/alert/index.js';
  import { Button } from '$lib/components/ui/button/index.js';
  import { Warning, Info, Dismiss } from '../icons';
  import IconButton from './IconButton.svelte';
  import { storageText } from '../storage/text';
  import type { Notice, SandboxStorage } from '../storage/manager.svelte';

  // 저장소 알림. 화면 위쪽에 쌓이고, 해결 동작(초기화·새로고침)이 있는 것은 단추를 단다.
  let { storage, onReset }: { storage: SandboxStorage; onReset: () => void } = $props();

  const serious = new Set(['cannot-open', 'busy', 'full', 'quota', 'storage-error', 'unsupported']);
  const closable = new Set(['low', 'packages-failed']);
  const reloads = new Set(['busy', 'newer-image', 'packages-failed']);

  const title = (notice: Notice) => storageText().notices[notice.kind]?.[0] ?? notice.kind;
  const text = (notice: Notice) => storageText().notices[notice.kind]?.[1] ?? '';
  const hasActions = (notice: Notice) => notice.kind === 'cannot-open' || reloads.has(notice.kind);
</script>

{#if storage.notices.length}
  <div role="region" class="grid gap-2" aria-label={storageText().title}>
    {#each storage.notices as notice (notice.kind)}
      <Alert.Root variant={serious.has(notice.kind) ? 'destructive' : 'default'} class="bg-card shadow-md" data-notice={notice.kind}>
        {#if serious.has(notice.kind)}<Warning aria-hidden="true" />{:else}<Info aria-hidden="true" />{/if}
        <Alert.Title>{title(notice)}</Alert.Title>
        <Alert.Description>
          <span>{text(notice)}</span>
          {#if hasActions(notice)}
            <span class="mt-2 flex gap-2">
              {#if notice.kind === 'cannot-open'}<Button size="xs" variant="outline" onclick={onReset} data-action="reset-from-notice">{storageText().resetOpen}</Button>{/if}
              {#if reloads.has(notice.kind)}<Button size="xs" variant="outline" onclick={() => location.reload()}>{storageText().reload}</Button>{/if}
            </span>
          {/if}
        </Alert.Description>
        {#if closable.has(notice.kind)}
          <Alert.Action><IconButton label={storageText().dismiss} icon={Dismiss} size="icon-xs" onclick={() => storage.dismiss(notice.kind)} /></Alert.Action>
        {/if}
      </Alert.Root>
    {/each}
  </div>
{/if}
