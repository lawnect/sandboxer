<script lang="ts">
  import { onMount } from 'svelte';
  import { toast } from 'svelte-sonner';
  import * as Alert from '$lib/components/ui/alert/index.js';
  import { Button } from '$lib/components/ui/button/index.js';
  import * as Card from '$lib/components/ui/card/index.js';
  import * as Empty from '$lib/components/ui/empty/index.js';
  import { Skeleton } from '$lib/components/ui/skeleton/index.js';
  import { Spinner } from '$lib/components/ui/spinner/index.js';
  import * as Table from '$lib/components/ui/table/index.js';
  import { Textarea } from '$lib/components/ui/textarea/index.js';
  import { api, isAbortError } from '../api';
  import CopyText from '../components/CopyText.svelte';
  import InfoTooltip from '../components/InfoTooltip.svelte';
  import PageHead from '../components/PageHead.svelte';
  import StatusBadge from '../components/StatusBadge.svelte';
  import TruncateText from '../components/TruncateText.svelte';
  import { formatAgo, formatBytes, formatDateTime } from '../format';
  import { intlLocale, translations } from '../i18n.svelte';
  import { Cube20, Info, Play, Warning } from '../icons';
  import { explain } from '../messages';
  import { pageHref } from '../nav';
  import type { BuildInfo, BuildState, BuildStatus, ImageInfo, ImagesResponse, PageKey, SourceStatus } from '../types';

  let { navigate }: { navigate: (page: PageKey) => void } = $props();

  const t = translations({
    title: 'Images',
    listTitle: 'Available images',
    colImage: 'Image',
    colSize: 'Size',
    colBuilt: 'Built',
    colPackages: 'Packages',
    packageCount: (count: number) => `${count.toLocaleString(intlLocale())} packages`,
    colSources: 'Source bundle',
    colChecksum: 'SHA-256',
    current: 'Active',
    unlisted: 'No metadata',
    empty: 'No images built yet',
    emptyBody: 'Build an image to allow sandboxes to start. Saved software lists are included automatically.',
    sources: { none: 'Not collected', stale: 'Outdated', sample: 'Partially verified', complete: 'Verified' } as Record<SourceStatus['state'], string>,
    sourcesDetail: (verified: number, total: number) => `${verified} / ${total}`,
    changedSinceBuild: 'Software lists have changed since the active image was built. Build a new image to apply changes.',
    softwareLink: 'View software lists',
    buildTitle: 'Image build',
    buildDesc: 'Builds a new image with the saved software lists. Replaces the active image on success.',
    build: 'Build image',
    building: 'Building…',
    buildOff: 'Console image builds are disabled on this server. Start the server with --builder docker to build from here, or run sandboxer-image directly on the server.',
    running: (ago: string, by: string) => `Started ${ago} by ${by}`,
    logLabel: 'Build log',
    logEmpty: 'Waiting for build output…',
    history: 'Build history',
    histStarted: 'Started',
    histBy: 'Triggered by',
    histDuration: 'Duration',
    histResult: 'Status',
    states: { running: 'Running', succeeded: 'Succeeded', failed: 'Failed', interrupted: 'Interrupted' } as Record<BuildState, string>,
    seconds: (n: number) => `${n}s`,
    minutes: (m: number, s: number) => `${m}m ${s}s`,
    started: 'Image build started.',
    buildDone: 'Image build completed.',
    buildFailed: 'Image build failed. Check the build log for details.',
    loadFailed: 'Failed to load images.',
  }, {
    title: '이미지',
    listTitle: '빌드된 이미지',
    colImage: '이미지',
    colSize: '크기',
    colBuilt: '빌드 일시',
    colPackages: '패키지',
    packageCount: (count: number) => `${count.toLocaleString(intlLocale())}개`,
    colSources: '소스 번들',
    colChecksum: 'SHA-256',
    current: '사용 중',
    unlisted: '메타데이터 없음',
    empty: '빌드된 이미지가 없습니다',
    emptyBody: '샌드박스를 실행하려면 이미지를 먼저 빌드해 주세요. 저장된 소프트웨어 목록이 함께 포함됩니다.',
    sources: { none: '미수집', stale: '갱신 필요', sample: '일부 검증', complete: '검증 완료' },
    sourcesDetail: (verified: number, total: number) => `${verified} / ${total}`,
    changedSinceBuild: '현재 이미지 빌드 이후 소프트웨어 목록이 변경되었습니다. 변경 사항을 반영하려면 새 이미지를 빌드해 주세요.',
    softwareLink: '소프트웨어 목록 보기',
    buildTitle: '빌드',
    buildDesc: '저장된 소프트웨어 목록으로 새 이미지를 빌드합니다. 성공 시 활성 이미지가 교체됩니다.',
    build: '이미지 빌드',
    building: '빌드 중…',
    buildOff: '이 서버에서는 콘솔 이미지 빌드가 비활성화되어 있습니다. --builder docker 옵션으로 서버를 시작하거나, 서버에서 CLI(sandboxer-image)로 직접 빌드해 주세요.',
    running: (ago: string, by: string) => `${by} · ${ago} 시작`,
    logLabel: '빌드 로그',
    logEmpty: '빌드 출력을 기다리는 중…',
    history: '빌드 기록',
    histStarted: '시작 일시',
    histBy: '실행자',
    histDuration: '소요 시간',
    histResult: '상태',
    states: { running: '진행 중', succeeded: '성공', failed: '실패', interrupted: '중단됨' },
    seconds: (n: number) => `${n}초`,
    minutes: (m: number, s: number) => `${m}분 ${s}초`,
    started: '이미지 빌드를 시작했습니다.',
    buildDone: '이미지 빌드가 완료되었습니다.',
    buildFailed: '이미지 빌드에 실패했습니다. 빌드 로그에서 상세 내용을 확인해 주세요.',
    loadFailed: '이미지 목록을 불러오지 못했습니다.',
  });

  let images = $state<ImageInfo[] | null>(null);
  let build = $state<BuildStatus | null>(null);
  let changedSinceBuild = $state(false);
  let loadError = $state('');
  let startBusy = $state(false);
  let startError = $state('');
  let now = $state(Date.now());
  let logBox = $state<HTMLTextAreaElement | null>(null);

  let polling = false;

  async function loadImages(signal?: AbortSignal): Promise<void> {
    const result = await api<ImagesResponse>('GET', '/images', undefined, { signal });
    images = result.images;
    build = result.builder;
    changedSinceBuild = result.softwareChangedSinceBuild;
  }

  // 빌드가 도는 동안은 1초마다 진행을 다시 읽고, 끝나면 이미지 목록도 새로 읽습니다. 이전 요청이 끝나기 전에는 겹쳐 보내지 않습니다.
  async function poll(signal: AbortSignal): Promise<void> {
    if (polling) return;
    polling = true;
    const wasRunning = build?.running ?? false;
    try {
      build = await api<BuildStatus>('GET', '/images/build', undefined, { signal });
      if (wasRunning && !build.running) {
        await loadImages(signal);
        const last = build.history[0];
        if (last?.state === 'succeeded') toast.success(t().buildDone);
        else toast.error(t().buildFailed);
      }
    } catch {
      // 일시적인 실패나 취소는 무시하고 다음 주기에 다시 시도합니다. 세션이 끝났다면 api가 로그인 화면으로 돌려보냅니다.
    } finally {
      polling = false;
    }
  }

  onMount(() => {
    const controller = new AbortController();
    void (async () => {
      try {
        await loadImages(controller.signal);
      } catch (cause) {
        if (!isAbortError(cause)) loadError = explain(cause);
      }
    })();
    const timer = window.setInterval(() => {
      if (!build?.running) return;
      now = Date.now();
      void poll(controller.signal);
    }, 1000);
    return () => {
      controller.abort();
      window.clearInterval(timer);
    };
  });

  // 진행 중에는 로그의 맨 끝이 보이게 따라갑니다.
  $effect(() => {
    void build?.log.length;
    if (build?.running && logBox) logBox.scrollTop = logBox.scrollHeight;
  });

  async function start(): Promise<void> {
    if (startBusy) return;
    startBusy = true;
    startError = '';
    try {
      await api('POST', '/images/build', {});
      toast.success(t().started);
      build = await api<BuildStatus>('GET', '/images/build');
    } catch (cause) {
      startError = explain(cause);
    } finally {
      startBusy = false;
    }
  }

  function duration(info: BuildInfo): string {
    if (!info.finishedAt) return '';
    const seconds = Math.max(0, Math.round((Date.parse(info.finishedAt) - Date.parse(info.startedAt)) / 1000));
    return seconds < 60 ? t().seconds(seconds) : t().minutes(Math.floor(seconds / 60), seconds % 60);
  }

  const tones: Record<BuildState, 'ok' | 'warn' | 'bad' | 'off'> = { running: 'warn', succeeded: 'ok', failed: 'bad', interrupted: 'off' };
  const sourceTones: Record<SourceStatus['state'], 'ok' | 'warn' | 'bad' | 'off'> = { none: 'off', stale: 'warn', sample: 'warn', complete: 'ok' };

  function follow(event: MouseEvent, page: PageKey): void {
    if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    navigate(page);
  }
</script>

<PageHead title={t().title} />

{#if loadError}
  <Alert.Root variant="destructive"><Warning aria-hidden="true" /><Alert.Description>{t().loadFailed} {loadError}</Alert.Description></Alert.Root>
{:else if !images || !build}
  <div class="grid gap-4"><Skeleton class="h-40 w-full" /><Skeleton class="h-56 w-full" /></div>
{:else}
  <div class="grid gap-4">
    {#if changedSinceBuild}
      <Alert.Root role="status"><Info aria-hidden="true" /><Alert.Description class="flex flex-wrap items-center gap-x-3 gap-y-1">{t().changedSinceBuild}<a class="text-link" href={pageHref('software')} onclick={(event) => follow(event, 'software')}>{t().softwareLink}</a></Alert.Description></Alert.Root>
    {/if}

    <Card.Root size="sm" role="region" aria-labelledby="build-title">
      <Card.Header>
        <Card.Title id="build-title" class="flex items-center gap-1">{t().buildTitle}<InfoTooltip id="build-tip" label={t().buildTitle} description={t().buildDesc} /></Card.Title>
        {#if !build.enabled}<Card.Description>{t().buildOff}</Card.Description>{/if}
        {#if build.enabled}
          <Card.Action>
            <Button disabled={build.running || startBusy} onclick={() => void start()}>{#if build.running || startBusy}<Spinner aria-hidden="true" />{t().building}{:else}<Play aria-hidden="true" />{t().build}{/if}</Button>
          </Card.Action>
        {/if}
      </Card.Header>
      {#if build.enabled && (startError || build.running || build.log.length)}
        <Card.Content class="grid gap-3">
          {#if startError}<Alert.Root variant="destructive" role="alert"><Warning aria-hidden="true" /><Alert.Description>{startError}</Alert.Description></Alert.Root>{/if}
          {#if build.running && build.current}
            <p class="text-xs text-muted-foreground" role="status">{t().running(formatAgo(build.current.startedAt, now), build.current.startedBy)}</p>
          {/if}
          {#if build.running || build.log.length}
            <div class="grid gap-1.5">
              <h3 class="text-xs font-medium text-muted-foreground" id="build-log-label">{t().logLabel}</h3>
              <Textarea bind:ref={logBox} readonly rows={12} spellcheck={false} wrap="off" aria-labelledby="build-log-label" class="field-sizing-fixed max-h-72 resize-none overflow-x-auto bg-muted font-mono text-xs leading-5" value={build.log.length ? build.log.join('\n') : t().logEmpty} />
            </div>
          {/if}
        </Card.Content>
      {/if}
    </Card.Root>

    <Card.Root size="sm" role="region" aria-labelledby="images-title">
      <Card.Header><Card.Title id="images-title">{t().listTitle}</Card.Title></Card.Header>
      <Card.Content>
        {#if images.length === 0}
          <Empty.Root class="border border-dashed">
            <Empty.Header>
              <Empty.Media variant="icon"><Cube20 class="size-5" aria-hidden="true" /></Empty.Media>
              <Empty.Title>{t().empty}</Empty.Title>
              <Empty.Description>{t().emptyBody}</Empty.Description>
            </Empty.Header>
          </Empty.Root>
        {:else}
          <div class="overflow-hidden border">
            <Table.Root aria-label={t().listTitle}>
              <Table.Header class="bg-muted">
                <Table.Row class="hover:bg-transparent">
                  <Table.Head class="first:pl-4">{t().colImage}</Table.Head>
                  <Table.Head class="hidden text-right sm:table-cell">{t().colSize}</Table.Head>
                  <Table.Head class="hidden md:table-cell">{t().colBuilt}</Table.Head>
                  <Table.Head class="hidden text-right md:table-cell">{t().colPackages}</Table.Head>
                  <Table.Head class="hidden lg:table-cell">{t().colSources}</Table.Head>
                  <Table.Head class="hidden xl:table-cell last:pr-4">{t().colChecksum}</Table.Head>
                </Table.Row>
              </Table.Header>
              <Table.Body>
                {#each images as image (image.file)}
                  <Table.Row>
                    <Table.Cell class="first:pl-4">
                      <div class="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
                        <span class="font-medium">{image.version || image.file}</span>
                        {#if image.current}<StatusBadge label={t().current} tone="ok" />{:else if !image.described}<StatusBadge label={t().unlisted} tone="off" />{/if}
                      </div>
                      {#if image.version}<div class="font-mono text-xs break-all text-muted-foreground">{image.file}</div>{/if}
                      <div class="mt-1 text-xs text-muted-foreground sm:hidden">{[formatBytes(image.bytes), formatDateTime(image.builtAt), image.described ? t().packageCount(image.packageCount) : ''].filter(Boolean).join(' · ')}</div>
                    </Table.Cell>
                    <Table.Cell class="hidden text-right tabular-nums sm:table-cell">{formatBytes(image.bytes)}</Table.Cell>
                    <Table.Cell class="hidden text-muted-foreground md:table-cell" title={formatDateTime(image.builtAt)}>{formatDateTime(image.builtAt)}</Table.Cell>
                    <Table.Cell class="hidden text-right tabular-nums md:table-cell">{image.described ? image.packageCount.toLocaleString(intlLocale()) : '—'}</Table.Cell>
                    <Table.Cell class="hidden lg:table-cell">
                      {#if image.sources}
                        <div class="flex flex-wrap items-center gap-2"><StatusBadge label={t().sources[image.sources.state]} tone={sourceTones[image.sources.state]} />{#if image.sources.total > 0}<span class="text-xs text-muted-foreground tabular-nums">{t().sourcesDetail(image.sources.verified, image.sources.total)}</span>{/if}</div>
                      {:else}<span class="text-muted-foreground">—</span>{/if}
                    </Table.Cell>
                    <Table.Cell class="hidden xl:table-cell last:pr-4">{#if image.sha256}<CopyText value={image.sha256} class="block max-w-32 truncate font-mono text-xs" />{:else}<span class="text-muted-foreground">—</span>{/if}</Table.Cell>
                  </Table.Row>
                {/each}
              </Table.Body>
            </Table.Root>
          </div>
        {/if}
      </Card.Content>
    </Card.Root>

    {#if build.enabled && build.history.length}
      <Card.Root size="sm" role="region" aria-labelledby="history-title">
        <Card.Header><Card.Title id="history-title">{t().history}</Card.Title></Card.Header>
        <Card.Content>
          <div class="overflow-hidden border">
            <Table.Root aria-label={t().history}>
              <Table.Header class="bg-muted">
                <Table.Row class="hover:bg-transparent">
                  <Table.Head class="first:pl-4">{t().histStarted}</Table.Head>
                  <Table.Head class="hidden sm:table-cell">{t().histBy}</Table.Head>
                  <Table.Head class="hidden md:table-cell">{t().histDuration}</Table.Head>
                  <Table.Head class="last:pr-4">{t().histResult}</Table.Head>
                </Table.Row>
              </Table.Header>
              <Table.Body>
                {#each build.history as item (item.id)}
                  <Table.Row>
                    <Table.Cell class="first:pl-4">
                      {formatDateTime(item.startedAt)}
                      <div class="mt-1 text-xs text-muted-foreground sm:hidden">{[item.startedBy, duration(item)].filter(Boolean).join(' · ')}</div>
                    </Table.Cell>
                    <Table.Cell class="hidden sm:table-cell"><TruncateText text={item.startedBy} class="max-w-40" /></Table.Cell>
                    <Table.Cell class="hidden text-muted-foreground tabular-nums md:table-cell">{duration(item) || '—'}</Table.Cell>
                    <Table.Cell class="last:pr-4"><StatusBadge label={t().states[item.state]} tone={tones[item.state]} /></Table.Cell>
                  </Table.Row>
                {/each}
              </Table.Body>
            </Table.Root>
          </div>
        </Card.Content>
      </Card.Root>
    {/if}
  </div>
{/if}
