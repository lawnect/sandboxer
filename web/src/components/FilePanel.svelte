<script lang="ts">
  import * as Sheet from '$lib/components/ui/sheet/index.js';
  import * as Alert from '$lib/components/ui/alert/index.js';
  import { Button } from '$lib/components/ui/button/index.js';
  import { Progress } from '$lib/components/ui/progress/index.js';
  import IconButton from './IconButton.svelte';
  import { Upload, Download, Refresh, Document, Warning } from '../icons';
  import { labels, formatBytes, formatTime } from '../i18n.svelte';
  import { isPartial } from '../transfer';
  import type { Files } from '../files.svelte';

  let { files, open = $bindable(false), ready }: { files: Files; open: boolean; ready: boolean } = $props();
  let picker: HTMLInputElement;

  // 패널이 열려 있는 동안은 게스트 브라우저가 내려받는 파일도 보이게 주기적으로 읽는다.
  $effect(() => {
    if (!open || !ready) return;
    void files.refresh();
    const timer = setInterval(() => void files.refresh(), 5000);
    return () => clearInterval(timer);
  });

  const stateLabel = (job: Files['jobs'][number]) =>
    job.state === 'running' ? (job.kind === 'upload' ? labels().uploading : labels().downloading) : labels()[job.state];

  function choose() {
    files.upload([...(picker.files ?? [])]);
    picker.value = '';
  }
</script>

<Sheet.Root bind:open>
  <Sheet.Content side="right" class="sm:max-w-md" aria-describedby="files-description">
    <Sheet.Header class="border-b border-border pb-3">
      <Sheet.Title>{labels().filesTitle}</Sheet.Title>
      <Sheet.Description id="files-description">{labels().filesDescription}</Sheet.Description>
    </Sheet.Header>
    <div class="flex items-center justify-between gap-2 border-b border-border bg-muted/30 px-4 py-2.5">
      <input bind:this={picker} type="file" multiple hidden onchange={choose} />
      <Button size="sm" disabled={!ready} onclick={() => picker.click()}><Upload aria-hidden="true" />{labels().upload}</Button>
      <IconButton label={labels().refresh} icon={Refresh} disabled={!ready} onclick={() => void files.refresh()} />
    </div>
    <div class="min-h-0 flex-1 space-y-5 overflow-y-auto px-4 py-4">
      {#if !ready}
        <p class="py-6 text-center text-xs text-muted-foreground" aria-live="polite">{labels().notReady}</p>
      {:else if files.failed}
        <Alert.Root variant="destructive">
          <Warning aria-hidden="true" />
          <Alert.Description>{labels().listFailed}</Alert.Description>
        </Alert.Root>
      {/if}
      {#if files.jobs.length}
        <section class="space-y-2">
          <h3 class="text-xs font-medium text-muted-foreground">{labels().transfers}</h3>
          <ul class="m-0 list-none divide-y divide-border border-y border-border p-0" aria-label={labels().transfers}>
            {#each files.jobs as job (job.id)}
              <li class="flex items-center gap-2.5 py-2.5" data-job={job.kind} data-state={job.state}>
                <div class="min-w-0 flex-1 space-y-1">
                  <div class="truncate text-xs font-medium text-foreground" title={job.name}>{job.name}</div>
                  <div class="meta tabular-nums">
                    {stateLabel(job)}{#if job.state === 'running' || job.state === 'done'}{' · '}{formatBytes(job.done)} / {formatBytes(Math.max(job.size, job.done))}{/if}
                  </div>
                  {#if job.state === 'running' || job.state === 'waiting'}
                    <Progress value={job.size ? Math.min(100, (job.done / job.size) * 100) : 0} aria-label={job.name} />
                  {/if}
                  {#if job.state === 'failed'}<div class="meta text-destructive" role="alert" data-failure={job.failure ?? 'other'}>{labels().fileFailure[job.failure ?? 'other']}</div>{/if}
                </div>
              </li>
            {/each}
          </ul>
        </section>
      {/if}
      <section class="space-y-2">
        {#if files.jobs.length}
          <h3 class="text-xs font-medium text-muted-foreground">{labels().downloads}</h3>
        {/if}
        {#if files.list.length}
          <ul class="m-0 list-none divide-y divide-border border-y border-border p-0" aria-label={labels().files}>
            {#each files.list as file (file.name)}
              <li class="flex items-center gap-2.5 py-2.5" data-file={file.name}>
                <Document class="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
                <div class="min-w-0 flex-1">
                  <div class="truncate text-xs font-medium text-foreground" title={file.name}>{file.name}</div>
                  <div class="meta tabular-nums">{formatBytes(file.size)} · {formatTime(file.modified)}{#if isPartial(file.name)}{' · '}{labels().pending}{/if}</div>
                </div>
                <IconButton label={`${labels().download}: ${file.name}`} tip={labels().download} icon={Download} disabled={!ready || isPartial(file.name)} onclick={() => void files.download(file)} />
              </li>
            {/each}
          </ul>
        {:else if ready && !files.loading && !files.failed}
          <div class="border border-dashed border-border px-4 py-8 text-center text-xs text-muted-foreground">{labels().empty}</div>
        {/if}
      </section>
    </div>
  </Sheet.Content>
</Sheet.Root>
