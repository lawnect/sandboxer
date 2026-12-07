<script lang="ts">
  import { onMount } from 'svelte';
  import * as Alert from '$lib/components/ui/alert/index.js';
  import { Button } from '$lib/components/ui/button/index.js';
  import * as Card from '$lib/components/ui/card/index.js';
  import * as Field from '$lib/components/ui/field/index.js';
  import * as InputGroup from '$lib/components/ui/input-group/index.js';
  import { Spinner } from '$lib/components/ui/spinner/index.js';
  import { ApiError, api } from '../api';
  import { localizePath, translations } from '../i18n.svelte';
  import { ArrowEnter, Key, LockClosed, Person, PersonAdd, ShieldKeyhole, Warning } from '../icons';
  import { explain } from '../messages';
  import { session, signedIn } from '../session.svelte';
  import type { SessionInfo, SignInOptions } from '../types';
  import { syncUrlState } from '../urlState.svelte';
  import BrandMark from './BrandMark.svelte';
  import LocaleSwitch from './LocaleSwitch.svelte';
  import ThemeToggle from './ThemeToggle.svelte';

  // 첫 관리자를 만드는 화면(setup)과 로그인 화면(login). 설정 코드는 서버가 시작할 때 데이터 폴더에 파일로 남깁니다.
  let { mode, signIn = { password: true, sso: false } }: { mode: 'setup' | 'login'; signIn?: SignInOptions } = $props();

  const t = translations({
    setupTitle: 'Set up administrator',
    setupIntro: 'Enter the setup code from the server data directory.',
    loginTitle: 'Sign in',
    setupCode: 'Setup code',
    name: 'Username',
    password: 'Password',
    newPasswordPlaceholder: 'Password (12+ characters)',
    passwordHint: 'Cannot be recovered if lost.',
    createAdmin: 'Create administrator',
    submitLogin: 'Sign in',
    creating: 'Creating…',
    signingIn: 'Signing in…',
    expired: 'Your session has expired. Please sign in again.',
    ssoSignIn: 'Sign in with SSO',
    or: 'or',
    ssoUnavailable: 'SSO sign-in is unavailable.',
    ssoProviderUnreachable: 'Could not reach the SSO provider.',
    ssoInvalidState: 'The sign-in request expired. Try again.',
    ssoProviderDenied: 'The SSO provider declined the sign-in.',
    ssoTokenFailed: 'Could not verify the SSO sign-in.',
    ssoNotAllowed: 'This account is not allowed to sign in.',
    ssoBusy: 'Too many sign-in attempts. Try again in a moment.',
  }, {
    setupTitle: '초기 관리자 설정',
    setupIntro: '서버 데이터 디렉터리의 설정 코드를 입력해 주세요.',
    loginTitle: '로그인',
    setupCode: '설정 코드',
    name: '관리자 이름',
    password: '비밀번호',
    newPasswordPlaceholder: '비밀번호 (12자 이상)',
    passwordHint: '분실 시 복구할 수 없습니다.',
    createAdmin: '관리자 생성',
    submitLogin: '로그인',
    creating: '생성 중…',
    signingIn: '로그인 중…',
    expired: '세션이 만료되었습니다. 다시 로그인해 주세요.',
    ssoSignIn: 'SSO로 로그인',
    or: '또는',
    ssoUnavailable: 'SSO 로그인을 사용할 수 없습니다.',
    ssoProviderUnreachable: 'SSO 공급자에 연결할 수 없습니다.',
    ssoInvalidState: '로그인 요청이 만료되었습니다. 다시 시도해 주세요.',
    ssoProviderDenied: 'SSO 공급자에서 로그인이 거부되었습니다.',
    ssoTokenFailed: 'SSO 로그인을 확인할 수 없습니다.',
    ssoNotAllowed: '이 계정에는 접근 권한이 없습니다.',
    ssoBusy: '로그인 시도가 너무 많습니다. 잠시 후 다시 시도해 주세요.',
  });

  let code = $state('');
  let name = $state('');
  let password = $state('');
  let busy = $state(false);
  let failure = $state('');

  // SSO는 주소 이동으로 시작하고, 돌아올 때는 언어별 앱 루트('/' 또는 '/ko/')로 옵니다. 실패하면 ?sso_error=코드가 붙습니다.
  const ssoHref = $derived(`/admin/api/v1/sso/start?return=${encodeURIComponent(localizePath('/').replace(/\/?$/, '/'))}`);
  const showPassword = $derived(mode === 'setup' || signIn.password || !signIn.sso);
  const ssoFirst = $derived(mode === 'login' && signIn.sso);

  const ssoErrorMessage = (value: string): string => ({
    sso_unavailable: t().ssoUnavailable,
    provider_unreachable: t().ssoProviderUnreachable,
    invalid_state: t().ssoInvalidState,
    provider_denied: t().ssoProviderDenied,
    token_failed: t().ssoTokenFailed,
    not_allowed: t().ssoNotAllowed,
    sso_busy: t().ssoBusy,
  }[value] ?? t().ssoUnavailable);

  onMount(() => {
    if (mode !== 'login') return;
    const params = new URLSearchParams(window.location.search);
    const ssoError = params.get('sso_error');
    if (ssoError === null) return;
    params.delete('sso_error');
    const query = params.toString();
    window.history.replaceState(window.history.state, '', `${window.location.pathname}${query ? `?${query}` : ''}${window.location.hash}`);
    syncUrlState();
    failure = ssoErrorMessage(ssoError);
  });

  async function submit(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (busy) return;
    busy = true;
    failure = '';
    try {
      if (mode === 'setup') {
        try {
          await api('POST', '/setup', { code: code.trim(), name, password });
        } catch (cause) {
          if (cause instanceof ApiError && cause.code === 'conflict' && cause.reason === 'setup_done') {
            code = '';
            session.phase = 'login';
          }
          throw cause;
        }
        // 계정이 생성된 뒤 로그인이 실패하더라도 설정 화면에 머무르지 않도록 로그인 단계로 넘깁니다.
        code = '';
        session.phase = 'login';
      }
      // 첫 관리자를 만든 직후에는 같은 이름과 비밀번호로 바로 로그인합니다.
      const result = await api<SessionInfo>('POST', '/login', { name, password });
      password = '';
      signedIn(result.admin, result.csrfToken);
    } catch (cause) {
      failure = explain(cause);
    } finally {
      busy = false;
    }
  }
</script>

<main class="relative flex min-h-svh flex-col items-center justify-center gap-6 bg-muted p-6 dark:bg-background md:p-10">
  <div class="absolute end-3 top-3 flex items-center gap-0.5">
    <LocaleSwitch />
    <ThemeToggle />
  </div>
  <div class="flex w-full max-w-sm flex-col gap-5">
    <div class="flex items-center gap-2.5 self-center text-sm font-semibold">
      <BrandMark class="size-8 shrink-0" />
      <span>Sandboxer</span>
    </div>
    <Card.Root>
      <Card.Header class="text-center">
        <Card.Title class="text-lg" role="heading" aria-level={1}>{mode === 'setup' ? t().setupTitle : t().loginTitle}</Card.Title>
        {#if mode === 'setup'}<Card.Description>{t().setupIntro}</Card.Description>{/if}
      </Card.Header>
      <Card.Content>
        <form onsubmit={submit}>
          <Field.Group>
            {#if ssoFirst}
              {#if failure}<Alert.Root variant="destructive" role="alert"><Warning aria-hidden="true" /><Alert.Description>{failure}</Alert.Description></Alert.Root>{:else if session.expired}<Alert.Root><Warning aria-hidden="true" /><Alert.Description>{t().expired}</Alert.Description></Alert.Root>{/if}
              <Field.Field>
                <Button variant="outline" href={ssoHref}><ShieldKeyhole aria-hidden="true" />{t().ssoSignIn}</Button>
              </Field.Field>
              {#if signIn.password}<Field.Separator class="*:data-[slot=field-separator-content]:bg-card">{t().or}</Field.Separator>{/if}
            {/if}
            {#if showPassword}
              {#if mode === 'setup'}
                <Field.Field>
                  <Field.Label for="setup-code" class="sr-only">{t().setupCode}</Field.Label>
                  <InputGroup.Root>
                    <InputGroup.Addon><Key aria-hidden="true" /></InputGroup.Addon>
                    <InputGroup.Input id="setup-code" bind:value={code} placeholder={t().setupCode} autocomplete="off" spellcheck={false} required />
                  </InputGroup.Root>
                </Field.Field>
              {/if}
              <Field.Field>
                <Field.Label for="admin-name" class="sr-only">{t().name}</Field.Label>
                <InputGroup.Root>
                  <InputGroup.Addon><Person aria-hidden="true" /></InputGroup.Addon>
                  <InputGroup.Input id="admin-name" bind:value={name} placeholder={t().name} autocomplete="username" spellcheck={false} required />
                </InputGroup.Root>
              </Field.Field>
              <Field.Field>
                <Field.Label for="admin-password" class="sr-only">{t().password}</Field.Label>
                <InputGroup.Root>
                  <InputGroup.Addon><LockClosed aria-hidden="true" /></InputGroup.Addon>
                  <InputGroup.Input id="admin-password" bind:value={password} type="password" placeholder={mode === 'setup' ? t().newPasswordPlaceholder : t().password} autocomplete={mode === 'setup' ? 'new-password' : 'current-password'} minlength={mode === 'setup' ? 12 : undefined} aria-describedby={mode === 'setup' ? 'password-hint' : undefined} required />
                </InputGroup.Root>
                {#if mode === 'setup'}<Field.Description id="password-hint">{t().passwordHint}</Field.Description>{/if}
              </Field.Field>
              {#if !ssoFirst}
                {#if failure}<Alert.Root variant="destructive" role="alert"><Warning aria-hidden="true" /><Alert.Description>{failure}</Alert.Description></Alert.Root>{:else if session.expired}<Alert.Root><Warning aria-hidden="true" /><Alert.Description>{t().expired}</Alert.Description></Alert.Root>{/if}
              {/if}
              <Field.Field class="pt-1">
                <Button type="submit" disabled={busy}>
                  {#if busy}<Spinner aria-hidden="true" />{mode === 'setup' ? t().creating : t().signingIn}{:else if mode === 'setup'}<PersonAdd aria-hidden="true" />{t().createAdmin}{:else}<ArrowEnter aria-hidden="true" />{t().submitLogin}{/if}
                </Button>
              </Field.Field>
            {/if}
          </Field.Group>
        </form>
      </Card.Content>
    </Card.Root>
  </div>
</main>
