<script lang="ts">
  import * as Sheet from '$lib/components/ui/sheet/index.js';
  import * as Alert from '$lib/components/ui/alert/index.js';
  import { Button } from '$lib/components/ui/button/index.js';
  import { Badge } from '$lib/components/ui/badge';
  import { Progress } from '$lib/components/ui/progress/index.js';
  import { Spinner } from '$lib/components/ui/spinner/index.js';
  import { ArrowReset, Info } from '../icons';
  import { formatBytes, formatTime } from '../i18n.svelte';
  import { storageText } from '../storage/text';
  import type { SandboxStorage } from '../storage/manager.svelte';

  let { storage, open = $bindable(false), ready, onReset }: { storage: SandboxStorage; open: boolean; ready: boolean; onReset: () => void } = $props();

  // 패널이 열려 있는 동안은 사용량을 주기적으로 다시 읽는다.
  $effect(() => {
    if (!open) return;
    void storage.refresh();
    const timer = setInterval(() => void storage.refresh(), 5000);
    return () => clearInterval(timer);
  });

  const disk = $derived(storage.diskUsage ? storageText().used(formatBytes(storage.diskUsage.usedBytes), formatBytes(storage.diskUsage.totalBytes)) : '…');
  const diskPct = $derived(storage.diskUsage && storage.diskUsage.totalBytes > 0 ? Math.min(100, (storage.diskUsage.usedBytes / storage.diskUsage.totalBytes) * 100) : 0);
  const browser = $derived(storage.browserUsage ? storageText().used(formatBytes(storage.browserUsage.usage), formatBytes(storage.browserUsage.quota)) : '…');
  const browserPct = $derived(storage.browserUsage && storage.browserUsage.quota > 0 ? Math.min(100, (storage.browserUsage.usage / storage.browserUsage.quota) * 100) : 0);
  const keep = $derived(({ granted: storageText().keepYes, refused: storageText().keepNo, unsupported: storageText().keepUnknown, unknown: storageText().keepUnknown } as const)[storage.persistence]);
</script>

<Sheet.Root bind:open>
  <Sheet.Content side="right" class="sm:max-w-md" aria-describedby="storage-description">
    <Sheet.Header class="border-b border-border pb-3">
      <Sheet.Title>{storageText().title}</Sheet.Title>
      <Sheet.Description id="storage-description">{storage.encrypted ? storageText().descriptionEncrypted : storageText().description}</Sheet.Description>
    </Sheet.Header>
    <div class="min-h-0 flex-1 space-y-4 overflow-y-auto px-4 py-4" data-panel="storage">
      <div class="space-y-3 border border-border bg-muted/30 p-3">
        <div class="space-y-1.5">
          <div class="flex items-baseline justify-between gap-2 text-xs">
            <span class="font-medium text-foreground">{storageText().disk}</span>
            <span class="tabular-nums text-muted-foreground" data-fact="disk">{disk}</span>
          </div>
          <Progress value={diskPct} aria-label={storageText().disk} />
        </div>
        <div class="space-y-1.5">
          <div class="flex items-baseline justify-between gap-2 text-xs">
            <span class="font-medium text-foreground">{storageText().browser}</span>
            <span class="tabular-nums text-muted-foreground" data-fact="browser">{browser}</span>
          </div>
          <Progress value={browserPct} aria-label={storageText().browser} />
        </div>
      </div>

      <dl class="m-0 divide-y divide-border border-y border-border text-xs">
        <div class="flex items-center justify-between gap-4 py-2.5">
          <dt class="shrink-0 text-muted-foreground">{storageText().keep}</dt>
          <dd class="m-0 text-right font-medium text-foreground" data-fact="persistence" data-state={storage.persistence}>{keep}</dd>
        </div>
        <div class="flex items-center justify-between gap-4 py-2.5">
          <dt class="shrink-0 text-muted-foreground">{storageText().encryption}</dt>
          <dd class="m-0 text-right font-medium text-foreground" data-fact="encryption">{storage.encrypted ? storageText().encryptionOn : storageText().encryptionOff}</dd>
        </div>
        <div class="flex items-center justify-between gap-4 py-2.5">
          <dt class="shrink-0 text-muted-foreground">{storageText().lastSaved}</dt>
          <dd class="m-0 text-right tabular-nums text-foreground" data-fact="saved" data-time={storage.lastSync ?? ""}>{storage.lastSync ? formatTime(storage.lastSync / 1000) : storageText().notSaved}</dd>
        </div>
      </dl>

      {#if storage.persistence === 'refused'}
        <Alert.Root>
          <Info aria-hidden="true" />
          <Alert.Description>{storageText().keepRefusedNote}</Alert.Description>
        </Alert.Root>
      {/if}

      {#if storage.development}
        <Alert.Root data-fact="development">
          <Info aria-hidden="true" />
          <Alert.Description class="flex flex-wrap items-center gap-1.5">
            <Badge variant="secondary">{storageText().devBadge}</Badge>
            <span>{storageText().developmentKey}</span>
          </Alert.Description>
        </Alert.Root>
      {/if}
    </div>
    <div class="flex flex-wrap items-center justify-between gap-2 border-t border-border px-4 py-3">
      <Button size="sm" variant="outline" disabled={!ready || storage.syncing} onclick={() => void storage.syncNow('manual')} data-action="save-now">
        {#if storage.syncing}<Spinner aria-hidden="true" />{storageText().saving}{:else}{storageText().saveNow}{/if}
      </Button>
      <Button size="sm" variant="outline" class="text-destructive hover:text-destructive" disabled={!storage.displayName} onclick={onReset} data-action="reset">
        <ArrowReset aria-hidden="true" />{storageText().resetOpen}
      </Button>
    </div>
  </Sheet.Content>
</Sheet.Root>
