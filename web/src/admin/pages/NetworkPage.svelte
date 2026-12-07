<script lang="ts">
  import { onMount } from 'svelte';
  import { toast } from 'svelte-sonner';
  import * as Alert from '$lib/components/ui/alert/index.js';
  import { Button } from '$lib/components/ui/button/index.js';
  import * as Card from '$lib/components/ui/card/index.js';
  import * as Field from '$lib/components/ui/field/index.js';
  import * as InputGroup from '$lib/components/ui/input-group/index.js';
  import { Skeleton } from '$lib/components/ui/skeleton/index.js';
  import { Switch } from '$lib/components/ui/switch/index.js';
  import { api, isAbortError } from '../api';
  import InfoTooltip from '../components/InfoTooltip.svelte';
  import PageHead from '../components/PageHead.svelte';
  import SaveActions from '../components/SaveActions.svelte';
  import TagInput from '../components/TagInput.svelte';
  import { formatAgo } from '../format';
  import { translations } from '../i18n.svelte';
  import { ArrowUndo, Delete, LockClosed, Person, Warning } from '../icons';
  import { explain, fieldOf, type FieldName } from '../messages';
  import type { NetworkSettings } from '../types';

  const t = translations({
    title: 'Network',
    intro: 'Changes apply immediately to new connections while existing connections continue.',
    proxyTitle: 'Upstream proxy',
    proxyTip: 'Route all outbound sandbox traffic through an HTTP proxy. Credentials are stored encrypted on the server.',
    useProxy: 'Enable',
    proxyUrl: 'Proxy URL',
    proxyUrlTip: 'Include the port (e.g., http://proxy.example:3128). Only http:// proxies are supported.',
    proxyUser: 'Username',
    proxyUserPlaceholder: 'Optional',
    proxyPassword: 'Password',
    proxyPasswordPlaceholder: 'Optional',
    proxyPasswordKeep: 'Saved — leave blank to keep current password',
    proxyPasswordHint: 'Stored encrypted on the server and never shown again.',
    removePassword: 'Remove password',
    passwordWillRemove: 'Saved password will be removed on save.',
    undoRemove: 'Undo',
    passwordUnreadable: 'Unable to decrypt saved password (the server key may have changed). Enter it again.',
    deniedTitle: 'Blocked IP ranges',
    deniedTip: 'Deny outbound connections to these IPs or CIDR ranges. Private and loopback networks are always blocked.',
    deniedHint: 'IP or CIDR · Enter to add',
    deniedPlaceholder: '203.0.113.0/24',
    portsTitle: 'Allowed ports',
    portsTip: 'Sandboxes may only connect to these destination TCP ports. Restricted ports (such as SMTP and SMB) cannot be allowed.',
    portsHint: 'TCP port · Enter to add',
    portsPlaceholder: '443',
    limitsTitle: 'Session rate limits',
    limitsTip: 'Maximum connection quotas enforced per sandbox session.',
    maxConnections: 'Max concurrent connections',
    maxConnectionsHint: '1–256 per session',
    maxRate: 'Max new connections',
    maxRateHint: '1–1000 per session',
    perSession: 'conn',
    perSecond: '/s',
    savedAt: (ago: string) => `Last updated: ${ago}`,
    neverSaved: 'Not saved yet',
    saved: 'Network settings saved and applied.',
    loadFailed: 'Failed to load network settings.',
  }, {
    title: '네트워크',
    intro: '변경 사항은 새 연결부터 즉시 적용되며 기존 연결은 유지됩니다.',
    proxyTitle: '업스트림 프록시',
    proxyTip: '샌드박스의 모든 아웃바운드 트래픽을 HTTP 프록시를 거쳐 라우팅합니다. 인증 정보는 서버에 암호화되어 저장됩니다.',
    useProxy: '사용',
    proxyUrl: '프록시 URL',
    proxyUrlTip: '포트 번호를 포함해 입력해 주세요 (예: http://proxy.example:3128). http:// 프로토콜만 지원합니다.',
    proxyUser: '사용자 이름',
    proxyUserPlaceholder: '선택 사항',
    proxyPassword: '비밀번호',
    proxyPasswordPlaceholder: '선택 사항',
    proxyPasswordKeep: '저장됨 — 유지하려면 비워 두세요',
    proxyPasswordHint: '암호화 저장 · 재표시 안 됨',
    removePassword: '저장된 비밀번호 삭제',
    passwordWillRemove: '저장 시 기존 비밀번호가 삭제됩니다.',
    undoRemove: '실행 취소',
    passwordUnreadable: '저장된 비밀번호를 복호화할 수 없습니다(서버 키가 변경되었을 수 있습니다). 비밀번호를 다시 입력해 주세요.',
    deniedTitle: '차단 IP 대역',
    deniedTip: '지정한 IP 또는 CIDR 대역으로의 아웃바운드 연결을 차단합니다. 사설망·루프백 대역은 항상 차단됩니다.',
    deniedHint: 'IP 또는 CIDR · Enter로 추가',
    deniedPlaceholder: '203.0.113.0/24',
    portsTitle: '허용 포트',
    portsTip: '샌드박스가 연결할 수 있는 대상 TCP 포트만 허용합니다. 메일 릴레이·파일 공유 등 보안상 제한된 포트는 허용할 수 없습니다.',
    portsHint: 'TCP 포트 · Enter로 추가',
    portsPlaceholder: '443',
    limitsTitle: '세션별 연결 제한',
    limitsTip: '각 샌드박스 세션에 적용되는 동시 연결 및 속도 제한입니다.',
    maxConnections: '최대 동시 연결',
    maxConnectionsHint: '세션당 1–256',
    maxRate: '초당 신규 연결',
    maxRateHint: '세션당 1–1000',
    perSession: '개',
    perSecond: '건/초',
    savedAt: (ago: string) => `마지막 수정: ${ago}`,
    neverSaved: '저장 기록 없음',
    saved: '네트워크 설정이 저장 및 적용되었습니다.',
    loadFailed: '네트워크 설정을 불러오지 못했습니다.',
  });

  let saved = $state<NetworkSettings | null>(null);
  let loadError = $state('');
  let busy = $state(false);
  let formError = $state('');
  let fieldErrors = $state<Partial<Record<FieldName, string>>>({});

  let useProxy = $state(false);
  let proxyUrl = $state('');
  let proxyUser = $state('');
  let proxyPassword = $state('');
  let clearPassword = $state(false);
  let denied = $state<string[]>([]);
  let ports = $state<string[]>([]);
  let maxConnections = $state<number | null>(null);
  let maxRate = $state<number | null>(null);

  function fill(from: NetworkSettings): void {
    saved = from;
    useProxy = from.upstreamProxy !== null;
    proxyUrl = from.upstreamProxy?.url ?? '';
    proxyUser = from.upstreamProxy?.username ?? '';
    proxyPassword = '';
    clearPassword = false;
    denied = [...from.deniedCidrs];
    ports = from.allowedPorts.map(String);
    maxConnections = from.maxConnectionsPerSession;
    maxRate = from.maxNewConnectionsPerSecond;
  }

  onMount(() => {
    const controller = new AbortController();
    void (async () => {
      try {
        fill(await api<NetworkSettings>('GET', '/network', undefined, { signal: controller.signal }));
      } catch (cause) {
        if (!isAbortError(cause)) loadError = explain(cause);
      }
    })();
    return () => controller.abort();
  });

  const same = (a: string[], b: string[]) => a.length === b.length && a.every((value, index) => value === b[index]);
  const dirty = $derived.by(() => {
    if (!saved) return false;
    const proxy = saved.upstreamProxy;
    const proxyChanged = useProxy !== (proxy !== null) || (useProxy && (proxyUrl !== (proxy?.url ?? '') || proxyUser !== (proxy?.username ?? '') || proxyPassword !== '' || clearPassword));
    return proxyChanged || !same(denied, saved.deniedCidrs) || !same(ports, saved.allowedPorts.map(String)) || maxConnections !== saved.maxConnectionsPerSession || maxRate !== saved.maxNewConnectionsPerSecond;
  });

  function revert(): void {
    if (saved) fill(saved);
    formError = '';
    fieldErrors = {};
  }

  // 비밀번호 칸은 비우면 저장된 비밀번호를 유지하고, 지우기를 고르면 빈 문자열로 보내 삭제합니다.
  function proxyBody(): Record<string, unknown> | null {
    if (!useProxy) return null;
    const body: Record<string, unknown> = { url: proxyUrl.trim(), username: proxyUser };
    if (clearPassword) body.password = '';
    else if (proxyPassword !== '') body.password = proxyPassword;
    return body;
  }

  const safeInt32 = (value: number | null): number => (value !== null && Number.isInteger(value) && Math.abs(value) <= 2147483647 ? value : 0);

  async function save(): Promise<void> {
    if (busy || !dirty) return;
    busy = true;
    formError = '';
    fieldErrors = {};
    try {
      fill(await api<NetworkSettings>('PUT', '/network', {
        upstreamProxy: proxyBody(),
        deniedCidrs: denied,
        // 숫자가 아니거나 범위를 넘은 입력은 0으로 보내 서버가 해당 항목을 가리키며 422로 거절하게 합니다.
        allowedPorts: ports.map((port) => {
          if (!/^\d+$/.test(port)) return 0;
          const n = Number(port);
          return Number.isSafeInteger(n) && n <= 65535 ? n : 0;
        }),
        maxConnectionsPerSession: safeInt32(maxConnections),
        maxNewConnectionsPerSecond: safeInt32(maxRate),
      }));
      toast.success(t().saved);
    } catch (cause) {
      const field = fieldOf(cause);
      const values = field === 'ports' ? ports : field === 'cidrs' ? denied : undefined;
      const message = explain(cause, values);
      if (field) fieldErrors = { [field]: message };
      else formError = message;
    } finally {
      busy = false;
    }
  }
</script>

<PageHead title={t().title}>
  {#snippet badge()}<InfoTooltip id="network-page-tip" label={t().title} description={t().intro} />{/snippet}
  {#snippet action()}<SaveActions {dirty} {busy} onRevert={revert} onSave={() => void save()} />{/snippet}
</PageHead>

{#if loadError}
  <Alert.Root variant="destructive"><Warning aria-hidden="true" /><Alert.Description>{t().loadFailed} {loadError}</Alert.Description></Alert.Root>
{:else if !saved}
  <div class="grid gap-4"><Skeleton class="h-16 w-full" /><Skeleton class="h-36 w-full" /><Skeleton class="h-36 w-full" /></div>
{:else}
  <div class="grid gap-4">
    {#if formError}<Alert.Root variant="destructive" role="alert"><Warning aria-hidden="true" /><Alert.Description>{formError}</Alert.Description></Alert.Root>{/if}

    <Card.Root size="sm" role="region" aria-labelledby="proxy-title">
      <Card.Header>
        <Card.Title id="proxy-title" class="flex items-center gap-1">{t().proxyTitle}<InfoTooltip id="proxy-tip" label={t().proxyTitle} description={t().proxyTip} /></Card.Title>
        <Card.Action class="flex items-center gap-2">
          <Field.Label for="use-proxy" class="text-muted-foreground">{t().useProxy}</Field.Label>
          <Switch id="use-proxy" bind:checked={useProxy} />
        </Card.Action>
      </Card.Header>
      {#if useProxy}
        <Card.Content class="grid gap-4">
          <Field.Group class="grid gap-4 md:grid-cols-2">
            <Field.Field class="md:col-span-2" data-invalid={fieldErrors.proxyUrl ? true : undefined}>
              <div class="flex items-center gap-1"><Field.Label for="proxy-url">{t().proxyUrl}</Field.Label><InfoTooltip id="proxy-url-tip" label={t().proxyUrl} description={t().proxyUrlTip} /></div>
              <InputGroup.Root>
                <InputGroup.Input id="proxy-url" bind:value={proxyUrl} placeholder="http://proxy.example:3128" autocomplete="off" spellcheck={false} class="font-mono" aria-invalid={fieldErrors.proxyUrl ? true : undefined} />
              </InputGroup.Root>
              {#if fieldErrors.proxyUrl}<Field.Error>{fieldErrors.proxyUrl}</Field.Error>{/if}
            </Field.Field>
            <Field.Field data-invalid={fieldErrors.proxyUser ? true : undefined}>
              <Field.Label for="proxy-user">{t().proxyUser}</Field.Label>
              <InputGroup.Root>
                <InputGroup.Addon><Person aria-hidden="true" /></InputGroup.Addon>
                <InputGroup.Input id="proxy-user" bind:value={proxyUser} placeholder={t().proxyUserPlaceholder} autocomplete="off" spellcheck={false} aria-invalid={fieldErrors.proxyUser ? true : undefined} />
              </InputGroup.Root>
              {#if fieldErrors.proxyUser}<Field.Error>{fieldErrors.proxyUser}</Field.Error>{/if}
            </Field.Field>
            <Field.Field data-invalid={fieldErrors.proxyPassword ? true : undefined}>
              <Field.Label for="proxy-password">{t().proxyPassword}</Field.Label>
              <InputGroup.Root>
                <InputGroup.Addon><LockClosed aria-hidden="true" /></InputGroup.Addon>
                <InputGroup.Input id="proxy-password" type="password" bind:value={proxyPassword} disabled={clearPassword} placeholder={saved.upstreamProxy?.passwordSet && !saved.upstreamProxy.passwordUnreadable ? t().proxyPasswordKeep : t().proxyPasswordPlaceholder} autocomplete="new-password" aria-describedby="proxy-password-hint" aria-invalid={fieldErrors.proxyPassword ? true : undefined} />
              </InputGroup.Root>
              {#if fieldErrors.proxyPassword}<Field.Error>{fieldErrors.proxyPassword}</Field.Error>{/if}
              <Field.Description id="proxy-password-hint">{t().proxyPasswordHint}</Field.Description>
              {#if saved.upstreamProxy?.passwordUnreadable}
                <Alert.Root variant="destructive"><Warning aria-hidden="true" /><Alert.Description>{t().passwordUnreadable}</Alert.Description></Alert.Root>
              {/if}
              {#if saved.upstreamProxy?.passwordSet}
                {#if clearPassword}
                  <div class="flex flex-wrap items-center gap-2 text-xs text-muted-foreground"><span>{t().passwordWillRemove}</span><Button variant="outline" size="sm" onclick={() => { clearPassword = false; }}><ArrowUndo aria-hidden="true" />{t().undoRemove}</Button></div>
                {:else}
                  <div><Button variant="outline" size="sm" onclick={() => { clearPassword = true; proxyPassword = ''; }}><Delete aria-hidden="true" />{t().removePassword}</Button></div>
                {/if}
              {/if}
            </Field.Field>
          </Field.Group>
        </Card.Content>
      {/if}
    </Card.Root>

    <Card.Root size="sm" role="region" aria-labelledby="denied-title">
      <Card.Header>
        <Card.Title id="denied-title" class="flex items-center gap-1">{t().deniedTitle}<InfoTooltip id="denied-tip" label={t().deniedTitle} description={t().deniedTip} /></Card.Title>
      </Card.Header>
      <Card.Content class="grid gap-3">
        <Field.Field data-invalid={fieldErrors.cidrs ? true : undefined}>
          <TagInput id="denied-cidrs" bind:values={denied} ariaLabel={t().deniedTitle} placeholder={t().deniedPlaceholder} mono />
          {#if fieldErrors.cidrs}<Field.Error>{fieldErrors.cidrs}</Field.Error>{:else}<Field.Description>{t().deniedHint}</Field.Description>{/if}
        </Field.Field>
      </Card.Content>
    </Card.Root>

    <Card.Root size="sm" role="region" aria-labelledby="ports-title">
      <Card.Header>
        <Card.Title id="ports-title" class="flex items-center gap-1">{t().portsTitle}<InfoTooltip id="ports-tip" label={t().portsTitle} description={t().portsTip} /></Card.Title>
      </Card.Header>
      <Card.Content class="grid gap-3">
        <Field.Field data-invalid={fieldErrors.ports ? true : undefined}>
          <TagInput id="allowed-ports" bind:values={ports} ariaLabel={t().portsTitle} placeholder={t().portsPlaceholder} mono />
          {#if fieldErrors.ports}<Field.Error>{fieldErrors.ports}</Field.Error>{:else}<Field.Description>{t().portsHint}</Field.Description>{/if}
        </Field.Field>
      </Card.Content>
    </Card.Root>

    <Card.Root size="sm" role="region" aria-labelledby="limits-title">
      <Card.Header>
        <Card.Title id="limits-title" class="flex items-center gap-1">{t().limitsTitle}<InfoTooltip id="limits-tip" label={t().limitsTitle} description={t().limitsTip} /></Card.Title>
      </Card.Header>
      <Card.Content>
        <Field.Group class="gap-0">
          <Field.Field orientation="horizontal" class="flex-wrap items-center gap-y-2" data-invalid={fieldErrors.limits ? true : undefined}>
            <Field.Content class="min-w-48">
              <Field.Label for="max-connections">{t().maxConnections}</Field.Label>
              <Field.Description>{t().maxConnectionsHint}</Field.Description>
            </Field.Content>
            <InputGroup.Root class="w-36">
              <InputGroup.Input id="max-connections" type="number" min="1" max="256" step="1" bind:value={maxConnections} class="tabular-nums" aria-invalid={fieldErrors.limits ? true : undefined} />
              <InputGroup.Addon align="inline-end"><InputGroup.Text>{t().perSession}</InputGroup.Text></InputGroup.Addon>
            </InputGroup.Root>
          </Field.Field>
          <Field.Separator class="my-3" />
          <Field.Field orientation="horizontal" class="flex-wrap items-center gap-y-2" data-invalid={fieldErrors.limits ? true : undefined}>
            <Field.Content class="min-w-48">
              <Field.Label for="max-rate">{t().maxRate}</Field.Label>
              <Field.Description>{t().maxRateHint}</Field.Description>
            </Field.Content>
            <InputGroup.Root class="w-36">
              <InputGroup.Input id="max-rate" type="number" min="1" max="1000" step="1" bind:value={maxRate} class="tabular-nums" aria-invalid={fieldErrors.limits ? true : undefined} />
              <InputGroup.Addon align="inline-end"><InputGroup.Text>{t().perSecond}</InputGroup.Text></InputGroup.Addon>
            </InputGroup.Root>
          </Field.Field>
        </Field.Group>
        {#if fieldErrors.limits}<Field.Error class="mt-2">{fieldErrors.limits}</Field.Error>{/if}
      </Card.Content>
    </Card.Root>

    <p class="text-xs text-muted-foreground">{saved.updatedAt ? t().savedAt(formatAgo(saved.updatedAt)) : t().neverSaved}</p>
  </div>
{/if}
