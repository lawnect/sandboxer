<script lang="ts">
  import { onMount } from 'svelte';
  import { createColumnHelper, createTable, renderSnippet, renderComponent, type FilterFn } from '@tanstack/svelte-table';
  import * as Alert from '$lib/components/ui/alert/index.js';
  import { Button } from '$lib/components/ui/button/index.js';
  import * as Empty from '$lib/components/ui/empty/index.js';
  import { Skeleton } from '$lib/components/ui/skeleton/index.js';
  import { api, isAbortError } from '../api';
  import DataTable from '../components/data-table/DataTable.svelte';
  import DataTablePagination from '../components/data-table/DataTablePagination.svelte';
  import DataTableSearch from '../components/data-table/DataTableSearch.svelte';
  import { features } from '../components/data-table/features';
  import SortHeader from '../components/data-table/SortHeader.svelte';
  import { urlTableState } from '../components/data-table/urlTable.svelte';
  import PageHead from '../components/PageHead.svelte';
  import StatusBadge from '../components/StatusBadge.svelte';
  import TruncateText from '../components/TruncateText.svelte';
  import { formatAgo } from '../format';
  import { translations } from '../i18n.svelte';
  import { Add, Server20, Warning } from '../icons';
  import { explain } from '../messages';
  import { hostPath, newHostPath } from '../nav';
  import type { Host } from '../types';

  let { openPath }: { openPath: (path: string) => void } = $props();

  const t = translations({
    title: 'Hosts',
    add: 'Add host',
    search: 'Search hosts…',
    listLabel: 'Hosts',
    colName: 'Name',
    colId: 'Host ID',
    colOrigins: 'Allowed origins',
    colKeys: 'Keys',
    colStatus: 'Status',
    colUpdated: 'Updated',
    enabled: 'Active',
    disabled: 'Disabled',
    more: (count: number) => `+${count}`,
    emptyTitle: 'No hosts configured',
    emptyBody: 'Register a host application with its allowed origins and signing public key to launch sandboxes.',
    noMatch: 'No matching hosts found.',
    clearSearch: 'Clear search',
  }, {
    title: '호스트',
    add: '호스트 추가',
    search: '호스트 검색…',
    listLabel: '호스트 목록',
    colName: '이름',
    colId: '호스트 ID',
    colOrigins: '허용 출처',
    colKeys: '키',
    colStatus: '상태',
    colUpdated: '수정일',
    enabled: '활성',
    disabled: '비활성',
    more: (count: number) => `외 ${count}개`,
    emptyTitle: '등록된 호스트가 없습니다',
    emptyBody: '샌드박스를 연동할 호스트 애플리케이션의 허용 출처와 공개 키를 등록해 주세요.',
    noMatch: '검색 결과가 없습니다.',
    clearSearch: '검색 초기화',
  });

  let hosts = $state<Host[] | null>(null);
  let loadError = $state('');

  onMount(() => {
    const controller = new AbortController();
    void (async () => {
      try {
        hosts = (await api<{ hosts: Host[] }>('GET', '/hosts', undefined, { signal: controller.signal })).hosts;
      } catch (cause) {
        if (!isAbortError(cause)) loadError = explain(cause);
      }
    })();
    return () => controller.abort();
  });

  const columnHelper = createColumnHelper<typeof features, Host>();
  // 검색어는 공백으로 나눈 낱말이 이름·ID·주소에 모두 들어 있어야 맞는 것으로 봅니다.
  const nameFilter: FilterFn<typeof features, Host> = (row, _columnId, value: string) => {
    const haystack = `${row.original.name} ${row.original.id} ${row.original.origins.join(' ')}`.toLocaleLowerCase();
    return String(value).trim().toLocaleLowerCase().split(/\s+/).filter(Boolean).every((term) => haystack.includes(term));
  };

  type SortColumn = { getIsSorted: () => false | 'asc' | 'desc'; getToggleSortingHandler: () => ((event: unknown) => void) | undefined };
  const sortHeader = (column: SortColumn, label: string, align: 'start' | 'end' = 'start') => renderComponent(SortHeader, { label, sorted: column.getIsSorted(), onclick: column.getToggleSortingHandler(), align });

  const columns = columnHelper.columns([
    columnHelper.accessor('name', {
      header: ({ column }) => sortHeader(column, t().colName),
      cell: ({ row }) => renderSnippet(nameCell, row.original),
      sortFn: 'text',
      filterFn: nameFilter,
    }),
    columnHelper.accessor('id', {
      header: () => t().colId,
      cell: ({ row }) => renderSnippet(idCell, row.original),
      enableSorting: false,
      meta: { class: 'hidden md:table-cell' },
    }),
    columnHelper.display({
      id: 'origins',
      header: () => t().colOrigins,
      cell: ({ row }) => renderSnippet(originsCell, row.original),
      meta: { class: 'hidden lg:table-cell' },
    }),
    columnHelper.accessor((row) => row.keys.length, {
      id: 'keys',
      header: ({ column }) => sortHeader(column, t().colKeys, 'end'),
      cell: ({ row }) => renderSnippet(keysCell, row.original),
      sortFn: 'basic',
      meta: { class: 'hidden text-right sm:table-cell' },
    }),
    columnHelper.accessor((row) => (row.enabled ? 0 : 1), {
      id: 'status',
      header: ({ column }) => sortHeader(column, t().colStatus),
      cell: ({ row }) => renderSnippet(statusCell, row.original),
      sortFn: 'basic',
    }),
    columnHelper.accessor((row) => Date.parse(row.updatedAt), {
      id: 'updated',
      header: ({ column }) => sortHeader(column, t().colUpdated),
      cell: ({ row }) => renderSnippet(updatedCell, row.original),
      sortFn: 'basic',
      meta: { class: 'hidden xl:table-cell' },
    }),
  ]);

  // 검색·정렬·페이지는 주소(?q=&sort=&page=)가 단일 출처라 새로고침해도 같은 목록이 보입니다.
  const urlTable = urlTableState({
    filters: [{ param: 'q', column: 'name' }],
    sortable: ['name', 'keys', 'status', 'updated'],
    defaultSort: [{ id: 'name', desc: false }],
    pageSize: 12,
  });
  const table = createTable({
    features,
    get data() { return hosts ?? []; },
    columns,
    getRowId: (row) => row.id,
    sortDescFirst: false,
    ...urlTable.handlers,
    get state() { return urlTable.state; },
  });

  const searching = $derived(Boolean((table.getColumn('name')?.getFilterValue() as string | undefined)?.trim()));
  const matchCount = $derived(table.getFilteredRowModel().rows.length);

  function follow(event: MouseEvent, path: string): void {
    if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    openPath(path);
  }
</script>

{#snippet nameCell(host: Host)}
  <a href={hostPath(host.id)} class="font-medium outline-none after:absolute after:inset-0 hover:underline focus-visible:underline" onclick={(event) => follow(event, hostPath(host.id))}>
    <TruncateText text={host.name} class="max-w-56" />
  </a>
{/snippet}
{#snippet idCell(host: Host)}<span class="font-mono text-xs text-muted-foreground">{host.id}</span>{/snippet}
{#snippet originsCell(host: Host)}
  <span class="flex min-w-0 items-center gap-1.5">
    <TruncateText text={host.origins[0] ?? ''} class="relative z-10 max-w-64 font-mono text-xs" />
    {#if host.origins.length > 1}<span class="shrink-0 text-xs text-muted-foreground">{t().more(host.origins.length - 1)}</span>{/if}
  </span>
{/snippet}
{#snippet keysCell(host: Host)}<span class="tabular-nums">{host.keys.length}</span>{/snippet}
{#snippet statusCell(host: Host)}<StatusBadge label={host.enabled ? t().enabled : t().disabled} tone={host.enabled ? 'ok' : 'off'} />{/snippet}
{#snippet updatedCell(host: Host)}<span class="text-muted-foreground">{formatAgo(host.updatedAt)}</span>{/snippet}

<PageHead title={t().title}>
  {#snippet action()}
    <Button href={newHostPath()} onclick={(event: MouseEvent) => follow(event, newHostPath())}><Add aria-hidden="true" />{t().add}</Button>
  {/snippet}
</PageHead>

{#if loadError}
  <Alert.Root variant="destructive"><Warning aria-hidden="true" /><Alert.Description>{loadError}</Alert.Description></Alert.Root>
{:else if !hosts}
  <div class="grid gap-4"><Skeleton class="h-9 w-64" /><Skeleton class="h-64 w-full" /></div>
{:else if hosts.length === 0}
  <Empty.Root class="border border-dashed bg-card">
    <Empty.Header>
      <Empty.Media variant="icon"><Server20 class="size-5" aria-hidden="true" /></Empty.Media>
      <Empty.Title>{t().emptyTitle}</Empty.Title>
      <Empty.Description>{t().emptyBody}</Empty.Description>
    </Empty.Header>
  </Empty.Root>
{:else}
  <div class="grid gap-4">
    <div class="flex flex-wrap items-center gap-2">
      <DataTableSearch {table} column="name" label={t().search} />
    </div>
    {#if matchCount === 0}
      <Empty.Root class="border border-dashed bg-card">
        <Empty.Header><Empty.Title>{t().noMatch}</Empty.Title></Empty.Header>
        {#if searching}<Empty.Content><Button variant="outline" onclick={() => table.getColumn('name')?.setFilterValue(undefined)}>{t().clearSearch}</Button></Empty.Content>{/if}
      </Empty.Root>
    {:else}
      <DataTable {table} ariaLabel={t().listLabel} />
      <DataTablePagination {table} />
    {/if}
  </div>
{/if}
