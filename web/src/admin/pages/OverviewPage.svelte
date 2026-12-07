<script lang="ts">
  import { onMount } from 'svelte';
  import * as Alert from '$lib/components/ui/alert/index.js';
  import { Button } from '$lib/components/ui/button/index.js';
  import * as Card from '$lib/components/ui/card/index.js';
  import * as Empty from '$lib/components/ui/empty/index.js';
  import { Skeleton } from '$lib/components/ui/skeleton/index.js';
  import { api, isAbortError } from '../api';
  import { actionLabel, detailText, showFailureBadge, targetText } from '../auditText';
  import PageHead from '../components/PageHead.svelte';
  import StatCard from '../components/StatCard.svelte';
  import StatusBadge from '../components/StatusBadge.svelte';
  import TruncateText from '../components/TruncateText.svelte';
  import { formatAgo, formatBytes, formatDateTime } from '../format';
  import { translations } from '../i18n.svelte';
  import { ArrowRight12, History20, Warning } from '../icons';
  import { explain } from '../messages';
  import { pageHref } from '../nav';
  import type { Overview, PageKey } from '../types';

  let { navigate }: { navigate: (page: PageKey) => void } = $props();

  const t = translations({
    title: 'Overview',
    image: 'Active image',
    imageHint: 'Default guest image used for new sandbox sessions.',
    noImage: 'Not built',
    noImageSub: 'Build an image to start sessions.',
    imageUnreadable: 'Unavailable',
    imageUnreadableSub: 'Could not read image directory. Check server logs.',
    imageSub: (size: string, at: string) => `${size} · Built ${at}`,
    hosts: 'Registered hosts',
    hostsHint: 'Applications authorized to launch sandboxes.',
    hostsSub: (enabled: number) => enabled === 0 ? 'None active' : `${enabled} active`,
    sessions: 'Active network sessions',
    sessionsHint: 'Sandboxes currently connected to the egress proxy.',
    sessionsSub: 'Refreshes every 5s',
    recent: 'Recent activity',
    recentEmpty: 'No activity recorded yet.',
    viewAll: 'View all',
    failed: 'Failed',
    by: (name: string) => name,
  }, {
    title: '개요',
    image: '활성 이미지',
    imageHint: '새 샌드박스 세션 실행 시 사용되는 기본 이미지입니다.',
    noImage: '미생성',
    noImageSub: '세션을 시작하려면 이미지를 빌드해 주세요.',
    imageUnreadable: '확인 불가',
    imageUnreadableSub: '이미지 디렉터리를 읽을 수 없습니다. 서버 로그를 확인해 주세요.',
    imageSub: (size: string, at: string) => `${size} · 빌드 ${at}`,
    hosts: '등록된 호스트',
    hostsHint: '샌드박스 실행이 허용된 호스트 애플리케이션입니다.',
    hostsSub: (enabled: number) => enabled === 0 ? '활성 호스트 없음' : `활성 ${enabled}개`,
    sessions: '활성 네트워크 세션',
    sessionsHint: '현재 네트워크 프록시에 연결된 샌드박스 세션 수입니다.',
    sessionsSub: '5초마다 자동 갱신',
    recent: '최근 활동',
    recentEmpty: '기록된 활동이 없습니다.',
    viewAll: '전체 보기',
    failed: '실패',
    by: (name: string) => name,
  });

  let data = $state<Overview | null>(null);
  let loadError = $state('');
  let loading = false;

  async function load(signal: AbortSignal): Promise<void> {
    if (loading) return;
    loading = true;
    try {
      data = await api<Overview>('GET', '/overview', undefined, { signal });
      loadError = '';
    } catch (cause) {
      if (!isAbortError(cause)) loadError = explain(cause);
    } finally {
      loading = false;
    }
  }

  onMount(() => {
    const controller = new AbortController();
    void load(controller.signal);
    const timer = window.setInterval(() => void load(controller.signal), 5000);
    return () => {
      controller.abort();
      window.clearInterval(timer);
    };
  });

  function follow(event: MouseEvent, page: PageKey): void {
    if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    navigate(page);
  }
</script>

<PageHead title={t().title} />

{#if loadError && !data}
  <Alert.Root variant="destructive"><Warning aria-hidden="true" /><Alert.Description>{loadError}</Alert.Description></Alert.Root>
{:else if !data}
  <div class="grid gap-4"><div class="grid grid-cols-1 gap-4 md:grid-cols-3"><Skeleton class="h-28" /><Skeleton class="h-28" /><Skeleton class="h-28" /></div><Skeleton class="h-64" /></div>
{:else}
  <div class="grid gap-4">
    {#if loadError}<Alert.Root variant="destructive"><Warning aria-hidden="true" /><Alert.Description>{loadError}</Alert.Description></Alert.Root>{/if}
    <div class="grid grid-cols-1 gap-4 md:grid-cols-3">
      {#if data.image}
        <StatCard label={t().image} hint={t().imageHint} hintId="stat-image-hint" value={data.image.version || data.image.file} sub={t().imageSub(formatBytes(data.image.bytes), formatDateTime(data.image.builtAt))} />
      {:else if data.imageError}
        <StatCard label={t().image} hint={t().imageHint} hintId="stat-image-hint" value={t().imageUnreadable} sub={t().imageUnreadableSub} />
      {:else}
        <StatCard label={t().image} hint={t().imageHint} hintId="stat-image-hint" value={t().noImage} sub={t().noImageSub} />
      {/if}
      <StatCard label={t().hosts} hint={t().hostsHint} hintId="stat-hosts-hint" value={String(data.hosts.total)} sub={t().hostsSub(data.hosts.enabled)} />
      <StatCard label={t().sessions} hint={t().sessionsHint} hintId="stat-sessions-hint" value={String(data.proxySessions)} sub={t().sessionsSub} />
    </div>

    <Card.Root size="sm" role="region" aria-labelledby="recent-title">
      <Card.Header>
        <Card.Title id="recent-title">{t().recent}</Card.Title>
        {#if data.recentChanges.length}
          <Card.Action>
            <Button variant="outline" size="sm" href={pageHref('audit')} onclick={(event: MouseEvent) => follow(event, 'audit')}>{t().viewAll}<ArrowRight12 aria-hidden="true" /></Button>
          </Card.Action>
        {/if}
      </Card.Header>
      <Card.Content>
        {#if data.recentChanges.length === 0}
          <Empty.Root class="border border-dashed">
            <Empty.Header>
              <Empty.Media variant="icon"><History20 class="size-5" aria-hidden="true" /></Empty.Media>
              <Empty.Title>{t().recentEmpty}</Empty.Title>
            </Empty.Header>
          </Empty.Root>
        {:else}
          <ul class="grid divide-y">
            {#each data.recentChanges as entry (entry.id)}
              {@const extra = detailText(entry)}
              <li class="flex flex-wrap items-center justify-between gap-x-4 gap-y-1 py-2.5 first:pt-0 last:pb-0">
                <div class="grid min-w-0 gap-0.5">
                  <span class="flex min-w-0 items-center gap-2 font-medium">{actionLabel(entry.action)}{#if showFailureBadge(entry)}<StatusBadge label={t().failed} tone="bad" />{/if}</span>
                  <span class="min-w-0 text-xs text-muted-foreground"><TruncateText text={[targetText(entry), extra, t().by(entry.actor)].filter(Boolean).join(' · ')} /></span>
                </div>
                <time class="text-xs text-muted-foreground tabular-nums" datetime={entry.at} title={formatDateTime(entry.at)}>{formatAgo(entry.at)}</time>
              </li>
            {/each}
          </ul>
        {/if}
      </Card.Content>
    </Card.Root>
  </div>
{/if}
