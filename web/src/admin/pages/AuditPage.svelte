<script lang="ts">
  import { untrack } from 'svelte';
  import { type FilterFn, createColumnHelper, createTable, renderSnippet } from '@tanstack/svelte-table';
  import * as Alert from '$lib/components/ui/alert/index.js';
  import { Button } from '$lib/components/ui/button/index.js';
  import * as Empty from '$lib/components/ui/empty/index.js';
  import * as NativeSelect from '$lib/components/ui/native-select/index.js';
  import { Skeleton } from '$lib/components/ui/skeleton/index.js';
  import { api, isAbortError } from '../api';
  import { type AuditCategory, actionLabel, auditCategories, categoryLabel, detailText, showFailureBadge, targetText } from '../auditText';
  import DataTable from '../components/data-table/DataTable.svelte';
  import DataTablePagination from '../components/data-table/DataTablePagination.svelte';
  import DataTableSearch from '../components/data-table/DataTableSearch.svelte';
  import { features } from '../components/data-table/features';
  import { urlTableState } from '../components/data-table/urlTable.svelte';
  import IconButton from '../components/IconButton.svelte';
  import PageHead from '../components/PageHead.svelte';
  import StatusBadge from '../components/StatusBadge.svelte';
  import TruncateText from '../components/TruncateText.svelte';
  import { formatClock, formatDay } from '../format';
  import { translations } from '../i18n.svelte';
  import { ArrowReset20, History20, Warning } from '../icons';
  import { explain } from '../messages';
  import type { AuditEntry, AuditPage } from '../types';

  const t = translations({
    title: 'Audit log',
    search: 'Search audit log…',
    filters: 'Filters',
    category: 'Category',
    reset: 'Reset filters',
    colTime: 'Timestamp',
    colActor: 'Actor',
    colAction: 'Event',
    colTarget: 'Target',
    colIp: 'IP address',
    failed: 'Failed',
    empty: 'No matching events found',
    emptyAll: 'No events recorded yet',
    loadFailed: 'Failed to load audit log.',
  }, {
    title: '감사 로그',
    search: '감사 로그 검색…',
    filters: '필터',
    category: '이벤트 유형',
    reset: '필터 초기화',
    colTime: '일시',
    colActor: '작업자',
    colAction: '이벤트',
    colTarget: '대상',
    colIp: 'IP 주소',
    failed: '실패',
    empty: '조건에 맞는 로그가 없습니다',
    emptyAll: '기록된 감사 로그가 없습니다',
    loadFailed: '감사 로그를 불러오지 못했습니다.',
  });

  const perPage = 20;
  // 검색어·종류·페이지는 주소(?q=&category=&page=)가 단일 출처입니다. 검색어와 종류는 보이지 않는 열의 필터입니다.
  const urlTable = urlTableState({
    filters: [{ param: 'q', column: 'q' }, { param: 'category', column: 'category', allowed: auditCategories.filter(Boolean) }],
    sortable: [],
    defaultSort: [],
    pageSize: perPage,
  });
  const tableState = $derived(urlTable.state);
  const filterValue = (column: string): string => (tableState.columnFilters.find((filter) => filter.id === column)?.value as string | undefined) ?? '';
  const page = $derived(tableState.pagination.pageIndex + 1);
  const category = $derived(filterValue('category') as AuditCategory);
  const query = $derived(filterValue('q'));
  const filtered = $derived(tableState.columnFilters.length > 0);

  let result = $state<AuditPage | null>(null);
  let error = $state('');

  const columnHelper = createColumnHelper<typeof features, AuditEntry>();
  // 거르는 일은 서버가 하므로 필터 함수는 모든 행을 통과시킵니다.
  const serverFiltered: FilterFn<typeof features, AuditEntry> = () => true;
  const filterColumn = (id: string) => columnHelper.accessor(() => '', { id, header: () => '', cell: () => '', enableSorting: false, filterFn: serverFiltered });
  const columns = columnHelper.columns([
    columnHelper.accessor((entry) => entry.at, { id: 'time', header: () => t().colTime, cell: ({ row }) => renderSnippet(timeCell, row.original), enableSorting: false }),
    columnHelper.accessor((entry) => entry.actor, { id: 'actor', header: () => t().colActor, cell: ({ row }) => renderSnippet(actorCell, row.original), enableSorting: false, meta: { class: 'hidden max-w-40 sm:table-cell' } }),
    columnHelper.accessor((entry) => entry.action, { id: 'action', header: () => t().colAction, cell: ({ row }) => renderSnippet(actionCell, row.original), enableSorting: false }),
    columnHelper.accessor((entry) => entry.target, { id: 'target', header: () => t().colTarget, cell: ({ row }) => renderSnippet(targetCell, row.original), enableSorting: false, meta: { class: 'hidden max-w-48 md:table-cell' } }),
    columnHelper.accessor((entry) => entry.ip, { id: 'ip', header: () => t().colIp, cell: ({ row }) => renderSnippet(ipCell, row.original), enableSorting: false, meta: { class: 'hidden lg:table-cell' } }),
    filterColumn('q'),
    filterColumn('category'),
  ]);
  const table = createTable({
    features,
    get data() { return result?.entries ?? []; },
    columns,
    getRowId: (entry) => String(entry.id),
    manualPagination: true,
    manualFiltering: true,
    get rowCount() { return result?.total; },
    initialState: { columnVisibility: { q: false, category: false } },
    ...urlTable.handlers,
    get state() { return urlTable.state; },
  });

  // 주소의 조건이 바뀔 때마다 그 쪽을 다시 불러옵니다. 이전 요청은 즉시 취소해 느린 응답이 덮지 못하게 합니다.
  $effect(() => {
    const params = new URLSearchParams({ limit: String(perPage), offset: String((page - 1) * perPage) });
    if (category) params.set('category', category);
    if (query) params.set('q', query);
    const controller = new AbortController();
    error = '';
    api<AuditPage>('GET', `/audit?${params}`, undefined, { signal: controller.signal })
      .then((next) => {
        if (controller.signal.aborted) return;
        result = next;
        // 범위를 벗어난 페이지 번호는 첫 페이지로 되돌립니다.
        if (next.total > 0 && next.entries.length === 0 && untrack(() => page) > 1) table.setPageIndex(0);
      })
      .catch((cause) => { if (!controller.signal.aborted && !isAbortError(cause)) error = `${t().loadFailed} ${explain(cause)}`; });
    return () => controller.abort();
  });

  const clearFilters = (): void => { table.setColumnFilters([]); };
</script>

{#snippet timeCell(entry: AuditEntry)}
  <div class="grid gap-0.5 tabular-nums"><span>{formatClock(entry.at)}</span><span class="text-muted-foreground">{formatDay(entry.at)}</span></div>
{/snippet}

{#snippet actorCell(entry: AuditEntry)}
  <TruncateText text={entry.actor || '—'} />
{/snippet}

{#snippet actionCell(entry: AuditEntry)}
  {@const extra = detailText(entry)}
  {@const target = targetText(entry)}
  <div class="grid min-w-0 gap-0.5 whitespace-normal break-words">
    <span class="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 font-medium">{actionLabel(entry.action)}{#if showFailureBadge(entry)}<StatusBadge label={t().failed} tone="bad" />{/if}</span>
    {#if extra}<span class="text-xs text-muted-foreground">{extra}</span>{/if}
    <span class="text-xs text-muted-foreground sm:hidden">{[entry.actor, target].filter(Boolean).join(' · ')}</span>
    {#if target}<span class="hidden text-xs text-muted-foreground sm:block md:hidden">{target}</span>{/if}
  </div>
{/snippet}

{#snippet targetCell(entry: AuditEntry)}
  <TruncateText text={targetText(entry) || '—'} class="font-mono text-xs" />
{/snippet}

{#snippet ipCell(entry: AuditEntry)}
  <span class="font-mono text-xs">{entry.ip || '—'}</span>
{/snippet}

<PageHead title={t().title} />

<div class="grid min-w-0 gap-4">
  <div class="flex flex-wrap items-center gap-2" role="search" aria-label={t().filters}>
    <DataTableSearch {table} column="q" label={t().search} />
    <NativeSelect.Root class="w-full sm:w-48" aria-label={t().category} bind:value={() => category, (next) => { table.getColumn('category')?.setFilterValue(next || undefined); }}>
      {#each auditCategories as option (option)}
        <NativeSelect.Option value={option}>{categoryLabel(option)}</NativeSelect.Option>
      {/each}
    </NativeSelect.Root>
    {#if filtered}<IconButton variant="outline" size="icon" label={t().reset} icon={ArrowReset20} onclick={clearFilters} />{/if}
  </div>

  {#if error}
    <Alert.Root variant="destructive"><Warning aria-hidden="true" /><Alert.Description>{error}</Alert.Description></Alert.Root>
  {:else if !result}
    <Skeleton class="h-96 w-full" />
  {:else if result.entries.length}
    <DataTablePagination {table} placement="top" />
    <DataTable {table} ariaLabel={t().title} />
    <DataTablePagination {table} />
  {:else}
    <Empty.Root class="border border-dashed bg-card">
      <Empty.Header>
        <Empty.Media variant="icon"><History20 class="size-5" aria-hidden="true" /></Empty.Media>
        <Empty.Title>{filtered ? t().empty : t().emptyAll}</Empty.Title>
      </Empty.Header>
      {#if filtered}<Empty.Content><Button variant="outline" onclick={clearFilters}>{t().reset}</Button></Empty.Content>{/if}
    </Empty.Root>
  {/if}
</div>
