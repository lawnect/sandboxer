<script lang="ts">
  import { onMount } from 'svelte';
  import { toast } from 'svelte-sonner';
  import * as Alert from '$lib/components/ui/alert/index.js';
  import { Badge } from '$lib/components/ui/badge/index.js';
  import { Button } from '$lib/components/ui/button/index.js';
  import * as Card from '$lib/components/ui/card/index.js';
  import * as Field from '$lib/components/ui/field/index.js';
  import { Input } from '$lib/components/ui/input/index.js';
  import { Skeleton } from '$lib/components/ui/skeleton/index.js';
  import { Spinner } from '$lib/components/ui/spinner/index.js';
  import { Switch } from '$lib/components/ui/switch/index.js';
  import * as Tooltip from '$lib/components/ui/tooltip/index.js';
  import { ApiError, api, isAbortError } from '../api';
  import { translations } from '../i18n.svelte';
  import { PlugConnected, Warning } from '../icons';
  import { explain } from '../messages';
  import type { SsoSettings } from '../types';
  import CopyText from './CopyText.svelte';
  import InfoTooltip from './InfoTooltip.svelte';
  import SaveActions from './SaveActions.svelte';
  import TagInput from './TagInput.svelte';

  // 관리자 화면의 SSO(OpenID Connect) 설정 카드. 고친 값은 변경 취소·저장으로만 반영합니다.
  const t = translations({
    title: 'SSO',
    tip: 'Sign in to the admin console with an OpenID Connect provider such as Google Workspace, Entra ID, Okta, or Keycloak.',
    fromEnvironment: 'Set by environment',
    lockedHint: 'Managed by environment variables. Cannot be edited in the console.',
    lockedVariables: 'SANDBOXER_OIDC_*, SANDBOXER_ADMIN_EMAILS, SANDBOXER_ADMIN_GROUPS, SANDBOXER_PASSWORD_LOGIN',
    enabled: 'Use SSO',
    label: 'Provider name',
    labelHint: 'For identifying the provider. Not shown on the sign-in page.',
    issuer: 'Issuer URL',
    test: 'Test',
    providerFound: 'Provider verified.',
    issuerInvalid: 'Enter an https:// URL.',
    clientId: 'Client ID',
    clientSecret: 'Client secret',
    secretKeep: (hint: string) => `Saved (…${hint}) — enter a new secret to replace`,
    secretKeepShort: 'Saved — enter a new secret to replace',
    secretFromEnvironment: (hint: string) => hint ? `Set by environment (…${hint})` : 'Set by environment',
    secretUnreadable: 'Unable to decrypt saved client secret (the server key may have changed). Enter it again.',
    redirectUri: 'Redirect URI',
    redirectHint: 'Register this URI with the provider.',
    redirectPending: 'Appears after configuring --admin-host.',
    postLogoutUri: 'Post-logout redirect URI',
    postLogoutHint: 'Register as a valid post-logout redirect URI with the provider.',
    allowedUsers: 'Allowed users',
    allowedUsersHint: 'Email addresses or @domain',
    allowedGroups: 'Allowed groups',
    allowedGroupsHint: 'With allowed users also set, both must match.',
    passwordLogin: 'Password sign-in',
    passwordLoginHint: 'When off, public addresses accept only SSO. Local loopback access still accepts passwords.',
    saved: 'SSO settings saved.',
    loadFailed: 'Failed to load SSO settings.',
  }, {
    title: 'SSO',
    tip: 'Google Workspace, Entra ID, Okta, Keycloak 등 OpenID Connect 공급자로 관리 콘솔에 로그인합니다.',
    fromEnvironment: '환경 변수로 구성됨',
    lockedHint: '환경 변수로 관리되는 설정으로, 콘솔에서 수정할 수 없습니다.',
    lockedVariables: 'SANDBOXER_OIDC_*, SANDBOXER_ADMIN_EMAILS, SANDBOXER_ADMIN_GROUPS, SANDBOXER_PASSWORD_LOGIN',
    enabled: 'SSO 활성화',
    label: '공급자 이름',
    labelHint: '공급자 구분용 이름 · 로그인 화면 미표시',
    issuer: '발급자 URL',
    test: '연결 테스트',
    providerFound: '공급자 연결이 확인되었습니다.',
    issuerInvalid: 'https:// URL을 입력해 주세요.',
    clientId: '클라이언트 ID',
    clientSecret: '클라이언트 시크릿',
    secretKeep: (hint: string) => `저장됨(…${hint}) — 변경하려면 새 시크릿 입력`,
    secretKeepShort: '저장됨 — 변경하려면 새 시크릿 입력',
    secretFromEnvironment: (hint: string) => hint ? `환경 변수로 구성됨(…${hint})` : '환경 변수로 구성됨',
    secretUnreadable: '저장된 클라이언트 시크릿을 복호화할 수 없습니다(서버 키가 변경되었을 수 있습니다). 다시 입력해 주세요.',
    redirectUri: '리디렉션 URI',
    redirectHint: '공급자의 유효한 리디렉션 URI로 등록',
    redirectPending: '--admin-host 설정 후 표시',
    postLogoutUri: '로그아웃 후 리디렉션 URI',
    postLogoutHint: '공급자의 유효한 로그아웃 후 리디렉션 URI로 등록',
    allowedUsers: '허용 사용자',
    allowedUsersHint: '이메일 주소 또는 @도메인',
    allowedGroups: '허용 그룹',
    allowedGroupsHint: '허용 사용자와 함께 지정 시 모두 충족 필요',
    passwordLogin: '비밀번호 로그인',
    passwordLoginHint: '비활성화 시 공개 주소에서는 SSO만 허용 · 로컬 관리 포트는 제외',
    saved: 'SSO 설정이 저장되었습니다.',
    loadFailed: 'SSO 설정을 불러오지 못했습니다.',
  });

  interface Draft {
    enabled: boolean;
    label: string;
    issuer: string;
    clientId: string;
    clientSecret: string;
    scopes: string[];
    groupsClaim: string;
    allowedUsers: string[];
    allowedGroups: string[];
    passwordLogin: boolean;
  }

  const toDraft = (view: SsoSettings): Draft => ({
    enabled: view.enabled,
    label: view.label,
    issuer: view.issuer,
    clientId: view.clientId,
    clientSecret: '',
    scopes: [...view.scopes],
    groupsClaim: view.groupsClaim,
    allowedUsers: [...view.allowedUsers],
    allowedGroups: [...view.allowedGroups],
    passwordLogin: view.passwordLogin,
  });

  const toBody = (value: Draft) => ({
    enabled: value.enabled,
    label: value.label.trim(),
    issuer: value.issuer.trim(),
    clientId: value.clientId.trim(),
    clientSecret: value.clientSecret.trim(),
    scopes: [...value.scopes],
    groupsClaim: value.groupsClaim.trim(),
    allowedUsers: [...value.allowedUsers],
    allowedGroups: [...value.allowedGroups],
    passwordLogin: value.passwordLogin,
  });

  let saved = $state<SsoSettings | null>(null);
  let draft = $state<Draft | null>(null);
  let loadError = $state('');
  let error = $state('');
  let issuerError = $state('');
  let busy = $state(false);
  let testing = $state(false);

  const adopt = (next: SsoSettings) => { saved = next; draft = toDraft(next); };
  // 환경 변수로 구성한 SSO는 읽기 전용입니다. 잘못 저장해 모든 관리자가 잠기는 일을 막습니다.
  const locked = $derived(saved?.source === 'environment');
  const dirty = $derived(Boolean(saved && draft) && JSON.stringify(toBody($state.snapshot(draft!))) !== JSON.stringify(toBody(toDraft(saved!))));

  let testController: AbortController | null = null;

  onMount(() => {
    const controller = new AbortController();
    api<SsoSettings>('GET', '/sso', undefined, { signal: controller.signal })
      .then(adopt)
      .catch((cause) => {
        if (!isAbortError(cause)) loadError = `${t().loadFailed} ${explain(cause)}`;
      });
    return () => {
      controller.abort();
      testController?.abort();
    };
  });

  async function save(event?: SubmitEvent): Promise<void> {
    event?.preventDefault();
    if (!draft || busy || !dirty) return;
    busy = true;
    error = '';
    try {
      adopt(await api<SsoSettings>('PUT', '/sso', toBody($state.snapshot(draft))));
      toast.success(t().saved);
    } catch (cause) {
      error = explain(cause);
    } finally {
      busy = false;
    }
  }

  function revert(): void {
    if (saved) draft = toDraft($state.snapshot(saved) as SsoSettings);
    error = '';
    issuerError = '';
  }

  async function testIssuer(): Promise<void> {
    if (!draft || testing) return;
    const testedIssuer = draft.issuer.trim();
    if (!testedIssuer) return;
    testing = true;
    issuerError = '';
    testController?.abort();
    const controller = new AbortController();
    testController = controller;
    try {
      await api<{ authorizationEndpoint: string }>('POST', '/sso/test', { issuer: testedIssuer }, { signal: controller.signal });
      if (draft?.issuer.trim() === testedIssuer) toast.success(t().providerFound);
    } catch (cause) {
      if (isAbortError(cause)) return;
      if (draft?.issuer.trim() === testedIssuer) {
        issuerError = cause instanceof ApiError && cause.reason === 'invalid_issuer' ? t().issuerInvalid : explain(cause);
      }
    } finally {
      if (testController === controller) {
        testController = null;
        testing = false;
      }
    }
  }
</script>

<Card.Root size="sm" role="region" aria-labelledby="sso-title">
  <form class="contents" onsubmit={save}>
    <Card.Header>
      <Card.Title id="sso-title" class="flex items-center gap-2">
        <span class="flex items-center gap-1">{t().title}<InfoTooltip id="sso-tip" label={t().title} description={t().tip} /></span>
        {#if locked}
          <Tooltip.Root>
            <Tooltip.Trigger>
              {#snippet child({ props })}<Badge {...props} variant="outline" tabindex={0} class="cursor-default select-none">{t().fromEnvironment}</Badge>{/snippet}
            </Tooltip.Trigger>
            <Tooltip.Content class="max-w-xs font-mono text-xs">{t().lockedVariables}</Tooltip.Content>
          </Tooltip.Root>
        {/if}
      </Card.Title>
      {#if locked}<Card.Description>{t().lockedHint}</Card.Description>{/if}
      {#if draft}
        <Card.Action class="flex items-center gap-2">
          <Field.Label for="sso-enabled" class="text-muted-foreground">{t().enabled}</Field.Label>
          <Switch id="sso-enabled" bind:checked={draft.enabled} disabled={locked} />
        </Card.Action>
      {/if}
    </Card.Header>
    <Card.Content class="grid gap-4">
      {#if loadError}
        <Alert.Root variant="destructive"><Warning aria-hidden="true" /><Alert.Description>{loadError}</Alert.Description></Alert.Root>
      {:else if !draft || !saved}
        <Skeleton class="h-64 w-full" />
      {:else}
        {#if error}<Alert.Root variant="destructive" role="alert"><Warning aria-hidden="true" /><Alert.Description>{error}</Alert.Description></Alert.Root>{/if}
        {#if saved.clientSecretUnreadable && !locked}<Alert.Root variant="destructive"><Warning aria-hidden="true" /><Alert.Description>{t().secretUnreadable}</Alert.Description></Alert.Root>{/if}
        <Field.Group class="grid grid-cols-1 gap-4 md:grid-cols-2">
          <Field.Field>
            <Field.Label for="sso-label">{t().label}</Field.Label>
            <Input id="sso-label" bind:value={draft.label} disabled={locked} maxlength={32} autocomplete="off" placeholder="Google" />
            <Field.Description>{t().labelHint}</Field.Description>
          </Field.Field>
          <Field.Field data-invalid={issuerError ? true : undefined}>
            <Field.Label for="sso-issuer">{t().issuer}</Field.Label>
            <div class="flex gap-2">
              <Input id="sso-issuer" inputmode="url" bind:value={draft.issuer} disabled={locked} oninput={() => { issuerError = ''; }} autocomplete="off" autocapitalize="off" spellcheck={false} placeholder="https://accounts.google.com" aria-invalid={issuerError ? true : undefined} aria-describedby={issuerError ? 'sso-issuer-error' : undefined} class="min-w-0 flex-1 font-mono" />
              <Button variant="outline" disabled={testing || !draft.issuer.trim()} onclick={testIssuer}>{#if testing}<Spinner aria-hidden="true" />{:else}<PlugConnected aria-hidden="true" />{/if}{t().test}</Button>
            </div>
            {#if issuerError}<Field.Error id="sso-issuer-error">{issuerError}</Field.Error>{/if}
          </Field.Field>
          <Field.Field>
            <Field.Label for="sso-client-id">{t().clientId}</Field.Label>
            <Input id="sso-client-id" bind:value={draft.clientId} disabled={locked} autocomplete="off" autocapitalize="off" spellcheck={false} class="font-mono" />
          </Field.Field>
          <Field.Field>
            <Field.Label for="sso-client-secret">{t().clientSecret}</Field.Label>
            <Input id="sso-client-secret" type="password" bind:value={draft.clientSecret} disabled={locked} autocomplete="new-password" spellcheck={false} placeholder={locked ? t().secretFromEnvironment(saved.clientSecretHint) : saved.clientSecretSet && !saved.clientSecretUnreadable ? (saved.clientSecretHint ? t().secretKeep(saved.clientSecretHint) : t().secretKeepShort) : ''} />
          </Field.Field>
          <Field.Field class="md:col-span-2">
            <Field.Title id="sso-redirect-label">{t().redirectUri}</Field.Title>
            <div class="flex min-h-8 min-w-0 items-center text-xs" role="group" aria-labelledby="sso-redirect-label">
              {#if saved.available && saved.redirectUri}
                <CopyText value={saved.redirectUri} />
              {:else}
                <span class="text-muted-foreground">{t().redirectPending}</span>
              {/if}
            </div>
            {#if saved.available && saved.redirectUri}<Field.Description>{t().redirectHint}</Field.Description>{/if}
          </Field.Field>
          {#if saved.available && saved.postLogoutRedirectUri}
            <!-- 범위와 그룹 클레임은 기본값(openid email profile, groups)을 쓰며 화면에 두지 않습니다. 환경 변수로만 바꿉니다. -->
            <Field.Field class="md:col-span-2">
              <Field.Title id="sso-post-logout-label">{t().postLogoutUri}</Field.Title>
              <div class="flex min-h-8 min-w-0 items-center text-xs" role="group" aria-labelledby="sso-post-logout-label">
                <CopyText value={saved.postLogoutRedirectUri} />
              </div>
              <Field.Description>{t().postLogoutHint}</Field.Description>
            </Field.Field>
          {/if}
          <Field.Field>
            <Field.Label for="sso-users">{t().allowedUsers}</Field.Label>
            <TagInput id="sso-users" ariaLabel={t().allowedUsers} bind:values={draft.allowedUsers} disabled={locked} lowercase mono placeholder={locked ? '' : 'admin@example.com, @example.com'} />
            <Field.Description>{t().allowedUsersHint}</Field.Description>
          </Field.Field>
          <Field.Field>
            <Field.Label for="sso-groups">{t().allowedGroups}</Field.Label>
            <TagInput id="sso-groups" ariaLabel={t().allowedGroups} bind:values={draft.allowedGroups} disabled={locked} mono placeholder={locked ? '' : 'sandboxer-admins'} />
            <Field.Description>{t().allowedGroupsHint}</Field.Description>
          </Field.Field>
        </Field.Group>
        <Field.Separator />
        <Field.Field orientation="horizontal">
          <Field.Content>
            <Field.Label for="sso-password-login">{t().passwordLogin}</Field.Label>
            <Field.Description>{t().passwordLoginHint}</Field.Description>
          </Field.Content>
          <Switch id="sso-password-login" bind:checked={draft.passwordLogin} disabled={locked || !draft.enabled} />
        </Field.Field>
      {/if}
    </Card.Content>
    {#if !locked && (dirty || busy)}
      <Card.Footer class="justify-end gap-2">
        <SaveActions {dirty} {busy} onRevert={revert} onSave={() => void save()} />
      </Card.Footer>
    {/if}
  </form>
</Card.Root>
