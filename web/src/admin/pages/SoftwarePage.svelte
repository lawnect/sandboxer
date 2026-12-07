<script lang="ts">
  import { onMount } from 'svelte';
  import { toast } from 'svelte-sonner';
  import * as Alert from '$lib/components/ui/alert/index.js';
  import * as Card from '$lib/components/ui/card/index.js';
  import * as Field from '$lib/components/ui/field/index.js';
  import { Skeleton } from '$lib/components/ui/skeleton/index.js';
  import { ApiError, api, isAbortError } from '../api';
  import InfoTooltip from '../components/InfoTooltip.svelte';
  import PageHead from '../components/PageHead.svelte';
  import SaveActions from '../components/SaveActions.svelte';
  import TagInput from '../components/TagInput.svelte';
  import { formatAgo } from '../format';
  import { translations } from '../i18n.svelte';
  import { Warning } from '../icons';
  import { explain } from '../messages';
  import type { SoftwareLists } from '../types';

  const t = translations({
    title: 'Software',
    intro: 'Preinstalled into newly built images. Build a new image to apply changes.',
    savedAt: (ago: string) => `Last updated: ${ago}`,
    neverSaved: 'Not saved yet',
    debian: 'Debian packages',
    debianTip: 'Installed via apt during image build.',
    debianPlaceholder: 'e.g., ffmpeg',
    pip: 'Python packages',
    pipTip: 'Installed via pip during image build.',
    pipPlaceholder: 'e.g., numpy',
    npm: 'Node.js packages',
    npmTip: 'Installed globally via npm during image build.',
    npmPlaceholder: 'e.g., typescript',
    hint: 'Enter to add · Paste supported',
    count: (n: number) => n === 1 ? '1 package' : `${n} packages`,
    saved: 'Software lists saved. Build a new image to apply changes.',
    loadFailed: 'Failed to load software lists.',
  }, {
    title: '소프트웨어',
    intro: '이미지 빌드 시 사전 설치됩니다. 새 이미지를 빌드해야 적용됩니다.',
    savedAt: (ago: string) => `마지막 수정: ${ago}`,
    neverSaved: '저장 기록 없음',
    debian: 'Debian 패키지',
    debianTip: '이미지 빌드 시 apt로 설치됩니다.',
    debianPlaceholder: '예: ffmpeg',
    pip: 'Python 패키지',
    pipTip: '이미지 빌드 시 pip로 설치됩니다.',
    pipPlaceholder: '예: numpy',
    npm: 'Node.js 패키지',
    npmTip: '이미지 빌드 시 npm으로 전역 설치됩니다.',
    npmPlaceholder: '예: typescript',
    hint: 'Enter로 추가 · 목록 붙여넣기 지원',
    count: (n: number) => `${n}개`,
    saved: '소프트웨어 목록이 저장되었습니다. 새 이미지를 빌드하면 적용됩니다.',
    loadFailed: '소프트웨어 목록을 불러오지 못했습니다.',
  });

  type ListName = 'debian' | 'pip' | 'npm';
  const names: ListName[] = ['debian', 'pip', 'npm'];

  let saved = $state<SoftwareLists | null>(null);
  let lists = $state<Record<ListName, string[]>>({ debian: [], pip: [], npm: [] });
  let loadError = $state('');
  let busy = $state(false);
  let formError = $state('');
  let listErrors = $state<Partial<Record<ListName, string>>>({});

  function fill(from: SoftwareLists): void {
    saved = from;
    lists = { debian: [...from.debian], pip: [...from.pip], npm: [...from.npm] };
  }

  onMount(() => {
    const controller = new AbortController();
    void (async () => {
      try {
        fill(await api<SoftwareLists>('GET', '/software', undefined, { signal: controller.signal }));
      } catch (cause) {
        if (!isAbortError(cause)) loadError = explain(cause);
      }
    })();
    return () => controller.abort();
  });

  const same = (a: string[], b: string[]) => a.length === b.length && a.every((value, index) => value === b[index]);
  const dirty = $derived(saved !== null && names.some((name) => !same(lists[name], saved![name])));

  function revert(): void {
    if (saved) fill(saved);
    formError = '';
    listErrors = {};
  }

  async function save(): Promise<void> {
    if (busy || !dirty) return;
    busy = true;
    formError = '';
    listErrors = {};
    try {
      fill(await api<SoftwareLists>('PUT', '/software', lists));
      toast.success(t().saved);
    } catch (cause) {
      // 서버가 가리킨 목록(debian[3] 등)이 있으면 그 목록 위에, 아니면 페이지 위에 보여 줍니다.
      const match = cause instanceof ApiError ? /^(debian|pip|npm)/.exec(cause.field) : null;
      if (match) listErrors = { [match[1]]: explain(cause, lists[match[1] as ListName]) };
      else formError = explain(cause);
    } finally {
      busy = false;
    }
  }

  const labels = $derived({
    debian: { title: t().debian, tip: t().debianTip, placeholder: t().debianPlaceholder },
    pip: { title: t().pip, tip: t().pipTip, placeholder: t().pipPlaceholder },
    npm: { title: t().npm, tip: t().npmTip, placeholder: t().npmPlaceholder },
  });
</script>

<PageHead title={t().title}>
  {#snippet badge()}<InfoTooltip id="software-page-tip" label={t().title} description={t().intro} />{/snippet}
  {#snippet action()}<SaveActions {dirty} {busy} onRevert={revert} onSave={() => void save()} />{/snippet}
</PageHead>

{#if loadError}
  <Alert.Root variant="destructive"><Warning aria-hidden="true" /><Alert.Description>{t().loadFailed} {loadError}</Alert.Description></Alert.Root>
{:else if !saved}
  <div class="grid gap-4"><Skeleton class="h-40 w-full" /><Skeleton class="h-40 w-full" /><Skeleton class="h-40 w-full" /></div>
{:else}
  <div class="grid gap-4">
    {#if formError}<Alert.Root variant="destructive" role="alert"><Warning aria-hidden="true" /><Alert.Description>{formError}</Alert.Description></Alert.Root>{/if}
    {#each names as name (name)}
      <Card.Root size="sm" role="region" aria-labelledby={`software-${name}-title`}>
        <Card.Header>
          <Card.Title id={`software-${name}-title`} class="flex items-center gap-2">
            <span class="flex items-center gap-1">{labels[name].title}<InfoTooltip id={`software-${name}-tip`} label={labels[name].title} description={labels[name].tip} /></span>
            <span class="text-xs font-normal text-muted-foreground tabular-nums">{t().count(lists[name].length)}</span>
          </Card.Title>
        </Card.Header>
        <Card.Content class="grid gap-3">
          {#if listErrors[name]}<Alert.Root variant="destructive" role="alert"><Warning aria-hidden="true" /><Alert.Description>{listErrors[name]}</Alert.Description></Alert.Root>{/if}
          <Field.Field>
            <TagInput id={`software-${name}`} bind:values={lists[name]} ariaLabel={labels[name].title} placeholder={labels[name].placeholder} mono />
            <Field.Description>{t().hint}</Field.Description>
          </Field.Field>
        </Card.Content>
      </Card.Root>
    {/each}
    <p class="text-xs text-muted-foreground">{saved.updatedAt ? t().savedAt(formatAgo(saved.updatedAt)) : t().neverSaved}</p>
  </div>
{/if}
