<script lang="ts">
  import { onMount } from 'svelte';
  import { toast } from 'svelte-sonner';
  import * as Alert from '$lib/components/ui/alert/index.js';
  import { Button } from '$lib/components/ui/button/index.js';
  import * as Card from '$lib/components/ui/card/index.js';
  import * as Empty from '$lib/components/ui/empty/index.js';
  import * as Field from '$lib/components/ui/field/index.js';
  import { Input } from '$lib/components/ui/input/index.js';
  import { Skeleton } from '$lib/components/ui/skeleton/index.js';
  import { Spinner } from '$lib/components/ui/spinner/index.js';
  import { Switch } from '$lib/components/ui/switch/index.js';
  import * as Table from '$lib/components/ui/table/index.js';
  import { Textarea } from '$lib/components/ui/textarea/index.js';
  import { ApiError, api, isAbortError } from '../api';
  import ConfirmNameDialog from '../components/ConfirmNameDialog.svelte';
  import CopyText from '../components/CopyText.svelte';
  import IconButton from '../components/IconButton.svelte';
  import InfoTooltip from '../components/InfoTooltip.svelte';
  import PageHead from '../components/PageHead.svelte';
  import SaveActions from '../components/SaveActions.svelte';
  import StatusBadge from '../components/StatusBadge.svelte';
  import TagInput from '../components/TagInput.svelte';
  import { formatDateTime } from '../format';
  import { translations } from '../i18n.svelte';
  import { Add, Delete, Key, Server20, Warning } from '../icons';
  import { explain, fieldOf, type FieldName } from '../messages';
  import { newHostSegment, pageHref } from '../nav';
  import type { Host } from '../types';

  let { segment, openPath }: { segment: string; openPath: (path: string) => void } = $props();

  const t = translations({
    hosts: 'Hosts',
    newTitle: 'Add host',
    newIntro: 'Register a host application authorized to launch sandboxes. Additional signing keys can be added later.',
    details: 'General',
    id: 'Host ID',
    idTip: 'Unique identifier using lowercase letters, digits, and hyphens. Cannot be changed after creation.',
    idPlaceholder: 'docs-site',
    name: 'Name',
    namePlaceholder: 'Documentation site',
    enabled: 'Active',
    disabled: 'Disabled',
    enabledLabel: 'Enable host',
    enabledTip: 'Disabled hosts retain their configuration but cannot start new sandbox sessions.',
    origins: 'Allowed origins',
    originsTip: 'Exact https:// origins (e.g., https://docs.example.com). Wildcards and paths are not allowed.',
    originsPlaceholder: 'https://docs.example.com',
    originsHint: 'Enter to add',
    authorizeUrl: 'Authorize URL',
    authorizeUrlTip: 'Host endpoint that verifies the user and redirects back to the sandbox. Must belong to an allowed origin.',
    authorizeUrlPlaceholder: 'https://docs.example.com/sandbox/authorize',
    websocketUrl: 'WebSocket URL',
    websocketUrlTip: 'WebSocket endpoint (wss://) that the sandbox connects to. Must belong to an allowed origin.',
    websocketUrlPlaceholder: 'wss://docs.example.com/sandbox/ws',
    keys: 'Signing keys',
    keysIntro: 'The host signs proxy grants with a private key. Register matching public keys (Ed25519 or P-256 in JWK or PEM format).',
    addKeyHeading: 'Add public key',
    keyId: 'Key ID',
    keyIdPlaceholder: 'Optional if included in the key',
    publicKey: 'Public key',
    publicKeyPlaceholder: 'JWK or PEM public key',
    noKeys: 'No signing keys registered yet. Add at least one key to verify host requests.',
    colKid: 'Key ID',
    colAlgorithm: 'Algorithm',
    colFingerprint: 'Fingerprint',
    colAdded: 'Added',
    algorithms: { EdDSA: 'Ed25519', ES256: 'P-256' } as Record<string, string>,
    addKey: 'Add key',
    adding: 'Adding…',
    removeKey: (kid: string) => `Remove key ${kid}`,
    removeKeyTitle: 'Remove signing key?',
    removeKeyWarning: 'Requests signed with this key will be rejected immediately.',
    removeKeySubmit: 'Remove key',
    keyAdded: 'Signing key added.',
    keyRemoved: 'Signing key removed.',
    create: 'Create host',
    creating: 'Creating…',
    cancel: 'Cancel',
    created: 'Host created.',
    saved: 'Host updated.',
    delete: 'Delete',
    deleteTitle: 'Delete host?',
    deleteWarning: 'This host and all of its signing keys will be permanently deleted, and it will no longer be able to launch sandboxes.',
    deleteSubmit: 'Delete host',
    deleted: 'Host deleted.',
    gone: 'Host not found',
    goneBody: 'This host may have been deleted by another administrator.',
    back: 'Back to hosts',
    loadFailed: 'Failed to load host.',
    firstKey: 'Initial signing key (optional)',
    firstKeyHint: 'You can add or rotate keys after creation.',
  }, {
    hosts: '호스트',
    newTitle: '호스트 추가',
    newIntro: '샌드박스를 실행할 호스트 애플리케이션을 등록합니다. 서명 키는 생성 후에도 추가할 수 있습니다.',
    details: '기본 설정',
    id: '호스트 ID',
    idTip: '영문 소문자, 숫자, 하이픈으로 구성된 고유 식별자입니다. 생성 후 변경할 수 없습니다.',
    idPlaceholder: 'docs-site',
    name: '이름',
    namePlaceholder: '문서 사이트',
    enabled: '활성',
    disabled: '비활성',
    enabledLabel: '호스트 활성화',
    enabledTip: '비활성화하면 설정은 유지되지만 새 샌드박스 세션을 시작할 수 없습니다.',
    origins: '허용 출처 (Origins)',
    originsTip: 'https://docs.example.com 형식의 정확한 https:// 출처를 입력합니다. 와일드카드나 경로는 사용할 수 없습니다.',
    originsPlaceholder: 'https://docs.example.com',
    originsHint: 'Enter로 추가',
    authorizeUrl: '인증 URL (Authorize URL)',
    authorizeUrlTip: '사용자를 인증하고 샌드박스로 리디렉션하는 호스트 엔드포인트입니다. 허용 출처에 속해야 합니다.',
    authorizeUrlPlaceholder: 'https://docs.example.com/sandbox/authorize',
    websocketUrl: 'WebSocket URL',
    websocketUrlTip: '샌드박스가 연결할 호스트 WebSocket 엔드포인트(wss://)입니다. 허용 출처에 속해야 합니다.',
    websocketUrlPlaceholder: 'wss://docs.example.com/sandbox/ws',
    keys: '서명 키',
    keysIntro: '호스트가 프록시 토큰 서명에 사용하는 개인 키와 쌍을 이루는 공개 키(Ed25519 또는 P-256, JWK/PEM 형식)를 등록합니다.',
    addKeyHeading: '공개 키 추가',
    keyId: '키 ID',
    keyIdPlaceholder: '키에 kid가 포함된 경우 생략 가능',
    publicKey: '공개 키',
    publicKeyPlaceholder: 'JWK 또는 PEM 공개 키',
    noKeys: '등록된 서명 키가 없습니다. 호스트 요청을 검증하려면 공개 키를 하나 이상 추가하세요.',
    colKid: '키 ID',
    colAlgorithm: '알고리즘',
    colFingerprint: '지문',
    colAdded: '추가일',
    algorithms: { EdDSA: 'Ed25519', ES256: 'P-256' },
    addKey: '키 추가',
    adding: '추가 중…',
    removeKey: (kid: string) => `키 ${kid} 삭제`,
    removeKeyTitle: '서명 키를 삭제할까요?',
    removeKeyWarning: '이 키로 서명된 요청은 즉시 거부됩니다.',
    removeKeySubmit: '키 삭제',
    keyAdded: '서명 키가 추가되었습니다.',
    keyRemoved: '서명 키가 삭제되었습니다.',
    create: '호스트 생성',
    creating: '생성 중…',
    cancel: '취소',
    created: '호스트가 생성되었습니다.',
    saved: '호스트 설정이 저장되었습니다.',
    delete: '삭제',
    deleteTitle: '호스트를 삭제할까요?',
    deleteWarning: '호스트와 등록된 모든 서명 키가 영구 삭제되며, 더 이상 샌드박스를 실행할 수 없습니다.',
    deleteSubmit: '호스트 삭제',
    deleted: '호스트가 삭제되었습니다.',
    gone: '호스트를 찾을 수 없습니다',
    goneBody: '다른 관리자에 의해 삭제되었을 수 있습니다.',
    back: '호스트 목록으로',
    loadFailed: '호스트 정보를 불러오지 못했습니다.',
    firstKey: '초기 서명 키 (선택)',
    firstKeyHint: '키는 호스트 생성 후에도 추가하거나 교체할 수 있습니다.',
  });

  const isNew = $derived(segment === newHostSegment);
  const listHref = $derived(pageHref('hosts'));

  let host = $state<Host | null>(null);
  let loading = $state(true);
  let gone = $state(false);
  let loadError = $state('');

  // 기본 정보 입력
  let id = $state('');
  let name = $state('');
  let enabled = $state(true);
  let origins = $state<string[]>([]);
  let authorizeUrl = $state('');
  let websocketUrl = $state('');
  let firstKid = $state('');
  let firstKey = $state('');

  let busy = $state(false);
  let formError = $state('');
  let fieldErrors = $state<Partial<Record<FieldName, string>>>({});

  // 키 추가·삭제
  let newKid = $state('');
  let newKey = $state('');
  let keyBusy = $state(false);
  let keyError = $state('');
  let keyFieldErrors = $state<Partial<Record<FieldName, string>>>({});
  let removing = $state<string | null>(null);
  let removeBusy = $state(false);
  let removeError = $state('');

  let deleteOpen = $state(false);
  let deleteBusy = $state(false);
  let deleteError = $state('');

  function fill(from: Host): void {
    host = from;
    name = from.name;
    enabled = from.enabled;
    origins = [...from.origins];
    authorizeUrl = from.authorizeUrl;
    websocketUrl = from.websocketUrl;
  }

  onMount(() => {
    if (isNew) { loading = false; return; }
    const controller = new AbortController();
    void (async () => {
      try {
        fill(await api<Host>('GET', `/hosts/${encodeURIComponent(segment)}`, undefined, { signal: controller.signal }));
      } catch (cause) {
        if (isAbortError(cause)) return;
        if (cause instanceof ApiError && cause.status === 404) gone = true;
        else loadError = explain(cause);
      } finally {
        if (!controller.signal.aborted) loading = false;
      }
    })();
    return () => controller.abort();
  });

  const dirty = $derived(!isNew && host !== null && (name !== host.name || enabled !== host.enabled || authorizeUrl !== host.authorizeUrl || websocketUrl !== host.websocketUrl || origins.length !== host.origins.length || origins.some((origin, index) => origin !== host?.origins[index])));

  function revert(): void {
    if (host) fill(host);
    formError = '';
    fieldErrors = {};
  }

  function fail(cause: unknown, values?: string[]): { message: string; field: FieldName } {
    return { message: explain(cause, values), field: fieldOf(cause) };
  }

  async function save(): Promise<void> {
    if (busy || (!isNew && !dirty)) return;
    busy = true;
    formError = '';
    fieldErrors = {};
    try {
      if (isNew) {
        const body: Record<string, unknown> = { id: id.trim(), name, origins, authorizeUrl: authorizeUrl.trim(), websocketUrl: websocketUrl.trim(), enabled };
        if (firstKey.trim()) body.keys = [{ kid: firstKid.trim(), publicKey: firstKey }];
        const created = await api<Host>('POST', '/hosts', body);
        toast.success(t().created);
        openPath(`${listHref}/${encodeURIComponent(created.id)}`);
      } else if (host) {
        fill(await api<Host>('PUT', `/hosts/${encodeURIComponent(host.id)}`, { name, origins, authorizeUrl: authorizeUrl.trim(), websocketUrl: websocketUrl.trim(), enabled }));
        toast.success(t().saved);
      }
    } catch (cause) {
      const { message, field } = fail(cause, origins);
      // 서버가 가리킨 입력칸 아래에 붙이고, 어느 칸인지 모르면 위쪽 안내로 보입니다.
      if (field) fieldErrors = { [field]: message };
      else formError = message;
    } finally {
      busy = false;
    }
  }

  async function addKey(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (!host || keyBusy) return;
    keyBusy = true;
    keyError = '';
    keyFieldErrors = {};
    try {
      const updated = await api<Host>('POST', `/hosts/${encodeURIComponent(host.id)}/keys`, { kid: newKid.trim(), publicKey: newKey });
      // 기본 설정의 저장하지 않은 편집 내용을 덮어쓰지 않도록 키 목록만 갱신합니다.
      host = { ...host, keys: updated.keys, updatedAt: updated.updatedAt };
      newKid = '';
      newKey = '';
      toast.success(t().keyAdded);
    } catch (cause) {
      const { message, field } = fail(cause);
      if (field) keyFieldErrors = { [field]: message };
      else keyError = message;
    } finally {
      keyBusy = false;
    }
  }

  async function removeKey(): Promise<void> {
    if (!host || removing === null || removeBusy) return;
    removeBusy = true;
    removeError = '';
    try {
      const updated = await api<Host>('DELETE', `/hosts/${encodeURIComponent(host.id)}/keys/${encodeURIComponent(removing)}`);
      host = { ...host, keys: updated.keys, updatedAt: updated.updatedAt };
      removing = null;
      toast.success(t().keyRemoved);
    } catch (cause) {
      removeError = explain(cause);
    } finally {
      removeBusy = false;
    }
  }

  async function deleteHost(): Promise<void> {
    if (!host || deleteBusy) return;
    deleteBusy = true;
    deleteError = '';
    try {
      await api('DELETE', `/hosts/${encodeURIComponent(host.id)}`);
      deleteOpen = false;
      toast.success(t().deleted);
      openPath(listHref);
    } catch (cause) {
      deleteError = explain(cause);
    } finally {
      deleteBusy = false;
    }
  }

  function follow(event: MouseEvent, path: string): void {
    if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    openPath(path);
  }

  const title = $derived(isNew ? t().newTitle : (host?.name ?? ''));
</script>

{#snippet detailsCard()}
  <Card.Root size="sm" role="region" aria-labelledby="host-details-title">
    <form class="contents" onsubmit={(event) => { event.preventDefault(); void save(); }}>
      <Card.Header>
        <Card.Title id="host-details-title" class="flex items-center gap-1">{t().details}{#if isNew}<InfoTooltip id="host-new-tip" label={t().details} description={t().newIntro} />{/if}</Card.Title>
      </Card.Header>
      <Card.Content class="grid gap-4">
        {#if formError}<Alert.Root variant="destructive" role="alert"><Warning aria-hidden="true" /><Alert.Description>{formError}</Alert.Description></Alert.Root>{/if}
        <Field.Group>
          {#if isNew}
            <div class="grid gap-4 md:grid-cols-2">
              <Field.Field data-invalid={fieldErrors.id ? true : undefined}>
                <div class="flex items-center gap-1"><Field.Label for="host-id">{t().id}</Field.Label><InfoTooltip id="host-id-tip" label={t().id} description={t().idTip} /></div>
                <Input id="host-id" bind:value={id} placeholder={t().idPlaceholder} autocomplete="off" spellcheck={false} class="font-mono" aria-invalid={fieldErrors.id ? true : undefined} aria-describedby={fieldErrors.id ? 'host-id-error' : undefined} required />
                {#if fieldErrors.id}<Field.Error id="host-id-error">{fieldErrors.id}</Field.Error>{/if}
              </Field.Field>
              <Field.Field data-invalid={fieldErrors.name ? true : undefined}>
                <Field.Label for="host-name">{t().name}</Field.Label>
                <Input id="host-name" bind:value={name} placeholder={t().namePlaceholder} autocomplete="off" aria-invalid={fieldErrors.name ? true : undefined} aria-describedby={fieldErrors.name ? 'host-name-error' : undefined} required />
                {#if fieldErrors.name}<Field.Error id="host-name-error">{fieldErrors.name}</Field.Error>{/if}
              </Field.Field>
            </div>
          {:else}
            <Field.Field data-invalid={fieldErrors.name ? true : undefined}>
              <Field.Label for="host-name">{t().name}</Field.Label>
              <Input id="host-name" bind:value={name} placeholder={t().namePlaceholder} autocomplete="off" aria-invalid={fieldErrors.name ? true : undefined} aria-describedby={fieldErrors.name ? 'host-name-error' : undefined} required />
              {#if fieldErrors.name}<Field.Error id="host-name-error">{fieldErrors.name}</Field.Error>{/if}
            </Field.Field>
          {/if}
          <Field.Field data-invalid={fieldErrors.origins ? true : undefined}>
            <div class="flex items-center gap-1"><Field.Label for="host-origins">{t().origins}</Field.Label><InfoTooltip id="host-origins-tip" label={t().origins} description={t().originsTip} /></div>
            <TagInput id="host-origins" bind:values={origins} ariaLabel={t().origins} placeholder={t().originsPlaceholder} lowercase mono />
            {#if fieldErrors.origins}<Field.Error id="host-origins-error">{fieldErrors.origins}</Field.Error>{:else}<Field.Description>{t().originsHint}</Field.Description>{/if}
          </Field.Field>
          <div class="grid gap-4 md:grid-cols-2">
            <Field.Field data-invalid={fieldErrors.authorizeUrl ? true : undefined}>
              <div class="flex items-center gap-1"><Field.Label for="host-authorize-url">{t().authorizeUrl}</Field.Label><InfoTooltip id="host-authorize-url-tip" label={t().authorizeUrl} description={t().authorizeUrlTip} /></div>
              <Input id="host-authorize-url" bind:value={authorizeUrl} placeholder={t().authorizeUrlPlaceholder} autocomplete="off" spellcheck={false} class="font-mono" aria-invalid={fieldErrors.authorizeUrl ? true : undefined} aria-describedby={fieldErrors.authorizeUrl ? 'host-authorize-url-error' : undefined} />
              {#if fieldErrors.authorizeUrl}<Field.Error id="host-authorize-url-error">{fieldErrors.authorizeUrl}</Field.Error>{/if}
            </Field.Field>
            <Field.Field data-invalid={fieldErrors.websocketUrl ? true : undefined}>
              <div class="flex items-center gap-1"><Field.Label for="host-websocket-url">{t().websocketUrl}</Field.Label><InfoTooltip id="host-websocket-url-tip" label={t().websocketUrl} description={t().websocketUrlTip} /></div>
              <Input id="host-websocket-url" bind:value={websocketUrl} placeholder={t().websocketUrlPlaceholder} autocomplete="off" spellcheck={false} class="font-mono" aria-invalid={fieldErrors.websocketUrl ? true : undefined} aria-describedby={fieldErrors.websocketUrl ? 'host-websocket-url-error' : undefined} />
              {#if fieldErrors.websocketUrl}<Field.Error id="host-websocket-url-error">{fieldErrors.websocketUrl}</Field.Error>{/if}
            </Field.Field>
          </div>
          <Field.Field orientation="horizontal">
            <Field.Content>
              <div class="flex items-center gap-1"><Field.Label for="host-enabled">{t().enabledLabel}</Field.Label><InfoTooltip id="host-enabled-tip" label={t().enabledLabel} description={t().enabledTip} /></div>
            </Field.Content>
            <Switch id="host-enabled" bind:checked={enabled} />
          </Field.Field>
        </Field.Group>
        {#if isNew}
          <Field.Separator />
          <Field.Group>
            <div class="grid gap-0.5"><h3 class="text-sm font-medium">{t().firstKey}</h3><p class="text-xs text-muted-foreground">{t().firstKeyHint}</p></div>
            <Field.Field data-invalid={fieldErrors.kid ? true : undefined}>
              <Field.Label for="first-kid">{t().keyId}</Field.Label>
              <Input id="first-kid" bind:value={firstKid} placeholder={t().keyIdPlaceholder} autocomplete="off" spellcheck={false} class="font-mono" aria-invalid={fieldErrors.kid ? true : undefined} aria-describedby={fieldErrors.kid ? 'first-kid-error' : undefined} />
              {#if fieldErrors.kid}<Field.Error id="first-kid-error">{fieldErrors.kid}</Field.Error>{/if}
            </Field.Field>
            <Field.Field data-invalid={fieldErrors.publicKey ? true : undefined}>
              <Field.Label for="first-key">{t().publicKey}</Field.Label>
              <Textarea id="first-key" bind:value={firstKey} placeholder={t().publicKeyPlaceholder} rows={5} spellcheck={false} class="font-mono text-xs" aria-invalid={fieldErrors.publicKey ? true : undefined} aria-describedby={fieldErrors.publicKey ? 'first-key-error' : undefined} />
              {#if fieldErrors.publicKey}<Field.Error id="first-key-error">{fieldErrors.publicKey}</Field.Error>{/if}
            </Field.Field>
          </Field.Group>
        {/if}
      </Card.Content>
      {#if isNew}
        <Card.Footer class="justify-end gap-2">
          <Button variant="outline" disabled={busy} href={listHref} onclick={(event: MouseEvent) => follow(event, listHref)}>{t().cancel}</Button>
          <Button type="submit" disabled={busy}>{#if busy}<Spinner aria-hidden="true" />{t().creating}{:else}<Add aria-hidden="true" />{t().create}{/if}</Button>
        </Card.Footer>
      {/if}
    </form>
  </Card.Root>
{/snippet}

{#snippet keysCard(current: Host)}
  <Card.Root size="sm" role="region" aria-labelledby="host-keys-title">
    <Card.Header>
      <Card.Title id="host-keys-title" class="flex items-center gap-2">
        <span class="flex items-center gap-1">{t().keys}<InfoTooltip id="host-keys-tip" label={t().keys} description={t().keysIntro} /></span>
        <span class="text-xs font-normal text-muted-foreground tabular-nums">{current.keys.length}</span>
      </Card.Title>
    </Card.Header>
    <Card.Content class="grid gap-4">
      {#if current.keys.length === 0}
        <Empty.Root class="border border-dashed">
          <Empty.Header>
            <Empty.Media variant="icon"><Key class="size-5" aria-hidden="true" /></Empty.Media>
            <Empty.Title>{t().noKeys}</Empty.Title>
          </Empty.Header>
        </Empty.Root>
      {:else}
        <div class="overflow-hidden border">
          <Table.Root aria-label={t().keys}>
            <Table.Header class="bg-muted">
              <Table.Row class="hover:bg-transparent">
                <Table.Head class="first:pl-4">{t().colKid}</Table.Head>
                <Table.Head class="hidden sm:table-cell">{t().colAlgorithm}</Table.Head>
                <Table.Head class="hidden md:table-cell">{t().colFingerprint}</Table.Head>
                <Table.Head class="hidden lg:table-cell">{t().colAdded}</Table.Head>
                <Table.Head class="w-10 last:pr-4"><span class="sr-only">{t().removeKeySubmit}</span></Table.Head>
              </Table.Row>
            </Table.Header>
            <Table.Body>
              {#each current.keys as key (key.kid)}
                <Table.Row>
                  <Table.Cell class="first:pl-4"><span class="font-mono text-xs break-all">{key.kid}</span></Table.Cell>
                  <Table.Cell class="hidden sm:table-cell"><StatusBadge label={t().algorithms[key.algorithm] ?? key.algorithm} tone="off" /></Table.Cell>
                  <Table.Cell class="hidden md:table-cell"><CopyText value={key.thumbprint} class="font-mono text-xs break-all" /></Table.Cell>
                  <Table.Cell class="hidden text-muted-foreground lg:table-cell">{formatDateTime(key.createdAt)}</Table.Cell>
                  <Table.Cell class="last:pr-4"><IconButton label={t().removeKey(key.kid)} icon={Delete} onclick={() => { removeError = ''; removing = key.kid; }} /></Table.Cell>
                </Table.Row>
              {/each}
            </Table.Body>
          </Table.Root>
        </div>
      {/if}
      <form class="grid gap-4 border-t border-dashed pt-4" onsubmit={addKey}>
        <h3 class="text-xs font-semibold text-foreground">{t().addKeyHeading}</h3>
        <Field.Group>
          {#if keyError}<Alert.Root variant="destructive" role="alert"><Warning aria-hidden="true" /><Alert.Description>{keyError}</Alert.Description></Alert.Root>{/if}
          <Field.Field data-invalid={keyFieldErrors.kid ? true : undefined}>
            <Field.Label for="new-kid">{t().keyId}</Field.Label>
            <Input id="new-kid" bind:value={newKid} placeholder={t().keyIdPlaceholder} autocomplete="off" spellcheck={false} class="font-mono" aria-invalid={keyFieldErrors.kid ? true : undefined} aria-describedby={keyFieldErrors.kid ? 'new-kid-error' : undefined} />
            {#if keyFieldErrors.kid}<Field.Error id="new-kid-error">{keyFieldErrors.kid}</Field.Error>{/if}
          </Field.Field>
          <Field.Field data-invalid={keyFieldErrors.publicKey ? true : undefined}>
            <Field.Label for="new-key">{t().publicKey}</Field.Label>
            <Textarea id="new-key" bind:value={newKey} placeholder={t().publicKeyPlaceholder} rows={5} spellcheck={false} class="font-mono text-xs" aria-invalid={keyFieldErrors.publicKey ? true : undefined} aria-describedby={keyFieldErrors.publicKey ? 'new-key-error' : undefined} />
            {#if keyFieldErrors.publicKey}<Field.Error id="new-key-error">{keyFieldErrors.publicKey}</Field.Error>{/if}
          </Field.Field>
        </Field.Group>
        <div class="flex justify-end">
          <Button type="submit" variant="outline" disabled={keyBusy || !newKey.trim()}>{#if keyBusy}<Spinner aria-hidden="true" />{t().adding}{:else}<Add aria-hidden="true" />{t().addKey}{/if}</Button>
        </div>
      </form>
    </Card.Content>
  </Card.Root>
{/snippet}

{#if loading}
  <div class="grid gap-4"><Skeleton class="h-8 w-48" /><Skeleton class="h-72 w-full" /></div>
{:else if gone}
  <Empty.Root class="border border-dashed bg-card">
    <Empty.Header>
      <Empty.Media variant="icon"><Server20 class="size-5" aria-hidden="true" /></Empty.Media>
      <Empty.Title>{t().gone}</Empty.Title>
      <Empty.Description>{t().goneBody}</Empty.Description>
    </Empty.Header>
    <Empty.Content><Button href={listHref} onclick={(event: MouseEvent) => follow(event, listHref)}>{t().back}</Button></Empty.Content>
  </Empty.Root>
{:else if loadError}
  <Alert.Root variant="destructive"><Warning aria-hidden="true" /><Alert.Description>{t().loadFailed} {loadError}</Alert.Description></Alert.Root>
{:else}
  <PageHead {title} crumbs={[{ label: t().hosts, href: listHref, onclick: (event) => follow(event, listHref) }, { label: title }]}>
    {#snippet badge()}
      {#if host}<StatusBadge label={host.enabled ? t().enabled : t().disabled} tone={host.enabled ? 'ok' : 'off'} />{/if}
    {/snippet}
    {#snippet action()}
      {#if !isNew && host}
        <SaveActions {dirty} {busy} onRevert={revert} onSave={() => void save()} />
        <Button variant="outline" class="text-destructive hover:text-destructive" onclick={() => { deleteError = ''; deleteOpen = true; }}><Delete aria-hidden="true" />{t().delete}</Button>
      {/if}
    {/snippet}
  </PageHead>
  <div class="grid gap-4">
    {@render detailsCard()}
    {#if host}{@render keysCard(host)}{/if}
  </div>

  {#if host}
    <ConfirmNameDialog id="host-delete" open={deleteOpen} title={t().deleteTitle} warning={t().deleteWarning} targetName={host.name} submitLabel={t().deleteSubmit} busy={deleteBusy} error={deleteError} onConfirm={deleteHost} onClose={() => { deleteOpen = false; }} />
    <ConfirmNameDialog id="key-remove" open={removing !== null} title={t().removeKeyTitle} warning={t().removeKeyWarning} targetName={removing ?? ''} submitLabel={t().removeKeySubmit} busy={removeBusy} error={removeError} onConfirm={removeKey} onClose={() => { removing = null; }} />
  {/if}
{/if}
