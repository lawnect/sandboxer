<script lang="ts">
  import { onMount } from 'svelte';
  import { toast } from 'svelte-sonner';
  import * as Alert from '$lib/components/ui/alert/index.js';
  import { Button } from '$lib/components/ui/button/index.js';
  import * as Card from '$lib/components/ui/card/index.js';
  import * as Sidebar from '$lib/components/ui/sidebar/index.js';
  import { Spinner } from '$lib/components/ui/spinner/index.js';
  import { Toaster } from '$lib/components/ui/sonner/index.js';
  import * as Tooltip from '$lib/components/ui/tooltip/index.js';
  import { api, ApiError, isAbortError } from './api';
  import AppSidebar from './components/AppSidebar.svelte';
  import AuthPage from './components/AuthPage.svelte';
  import BrandMark from './components/BrandMark.svelte';
  import IconButton from './components/IconButton.svelte';
  import LocaleSwitch from './components/LocaleSwitch.svelte';
  import ThemeToggle from './components/ThemeToggle.svelte';
  import { chooseLocale, localeFromPath, localizePath, preferredLocale, setLocale, stripLocale, translations } from './i18n.svelte';
  import { ArrowExit, Warning } from './icons';
  import { explain } from './messages';
  import { hostSegmentFromPath, pageFromPath, pageHref } from './nav';
  import AdminsPage from './pages/AdminsPage.svelte';
  import AuditPage from './pages/AuditPage.svelte';
  import HostDetailPage from './pages/HostDetailPage.svelte';
  import HostsPage from './pages/HostsPage.svelte';
  import ImagesPage from './pages/ImagesPage.svelte';
  import NetworkPage from './pages/NetworkPage.svelte';
  import OverviewPage from './pages/OverviewPage.svelte';
  import SoftwarePage from './pages/SoftwarePage.svelte';
  import { session, signedIn, signedOut, signingOut } from './session.svelte';
  import type { PageKey, SessionInfo, SignInOptions } from './types';
  import { syncUrlState } from './urlState.svelte';

  const t = translations({
    unavailableTitle: 'Unable to reach server',
    unavailableBody: 'Verify that the server is running and listening on this address, then try again.',
    retry: 'Retry',
    logout: 'Sign out',
    logoutFailed: 'Failed to sign out.',
    titles: { overview: 'Overview', hosts: 'Hosts', software: 'Software', network: 'Network', images: 'Images', admins: 'Administrators', audit: 'Audit log' } satisfies Record<PageKey, string>,
  }, {
    unavailableTitle: '서버에 연결할 수 없습니다',
    unavailableBody: '서버가 실행 중인지, 접속 주소가 올바른지 확인한 뒤 다시 시도해 주세요.',
    retry: '다시 시도',
    logout: '로그아웃',
    logoutFailed: '로그아웃에 실패했습니다.',
    titles: { overview: '개요', hosts: '호스트', software: '소프트웨어', network: '네트워크', images: '이미지', admins: '관리자', audit: '감사 로그' } satisfies Record<PageKey, string>,
  });

  // 주소의 경로가 화면의 단일 출처입니다. 이동은 history로 하고, 뒤로 가기는 popstate로 다시 읽습니다.
  let path = $state(window.location.pathname);
  let signIn = $state<SignInOptions>({ password: true, sso: false });
  let signInLoaded = $state(false);
  let loggingOut = $state(false);
  const view = $derived(pageFromPath(path));
  const hostSegment = $derived(hostSegmentFromPath(path));

  function readLocation(): void {
    path = window.location.pathname;
    setLocale(localeFromPath(path));
    syncUrlState();
  }

  function navigate(page: PageKey): void {
    window.history.pushState(null, '', pageHref(page));
    readLocation();
    window.scrollTo(0, 0);
  }

  function openPath(next: string): void {
    window.history.pushState(null, '', next);
    readLocation();
    window.scrollTo(0, 0);
  }

  async function loadSetupState(signal?: AbortSignal): Promise<'setup' | 'login'> {
    const state = await api<{ setupRequired: boolean; signIn?: SignInOptions }>('GET', '/setup-state', undefined, { signal });
    if (state.signIn) signIn = state.signIn;
    signInLoaded = true;
    return state.setupRequired ? 'setup' : 'login';
  }

  async function boot(): Promise<void> {
    session.phase = 'loading';
    signInLoaded = false;
    try {
      const current = await api<SessionInfo>('GET', '/session');
      signedIn(current.admin, current.csrfToken);
    } catch (cause) {
      if (cause instanceof ApiError && cause.status === 401) {
        try {
          session.phase = await loadSetupState();
        } catch {
          session.phase = 'unavailable';
        }
      } else {
        session.phase = 'unavailable';
      }
    }
  }

  async function logout(): Promise<void> {
    if (loggingOut) return;
    loggingOut = true;
    try {
      // SSO 세션이면 공급자 로그아웃 주소(end_session_endpoint)로 이동해 공급자 세션도 함께 종료합니다.
      const result = await api<{ logoutUrl?: string } | undefined>('POST', '/logout');
      if (result?.logoutUrl) {
        let target: URL | null = null;
        try { target = new URL(result.logoutUrl); } catch { target = null; }
        if (target?.protocol === 'https:') {
          signingOut();
          window.location.assign(target.toString());
          return;
        }
      }
      signingOut();
      try {
        await loadSetupState();
      } catch {
        signInLoaded = true;
      }
      signedOut();
    } catch (cause) {
      toast.error(`${t().logoutFailed} ${explain(cause)}`);
    } finally {
      loggingOut = false;
    }
  }

  // 세션 만료 등으로 로그인 화면에 진입했을 때 최신 로그인 수단(SSO·비밀번호)을 다시 읽습니다.
  $effect(() => {
    if (session.phase === 'ready') {
      signInLoaded = false;
      return;
    }
    if (session.phase !== 'login' || signInLoaded) return;
    const controller = new AbortController();
    void loadSetupState(controller.signal).catch((cause) => {
      if (!isAbortError(cause)) signInLoaded = true;
    });
    return () => controller.abort();
  });

  onMount(() => {
    // 언어는 주소의 /ko 접두사가 정합니다. 접두사 없이 열었는데 한국어를 골라 둔 브라우저면 같은 화면의 한국어 주소로 옮깁니다.
    if (localeFromPath(window.location.pathname) === 'en' && preferredLocale() === 'ko') {
      window.history.replaceState(null, '', `${localizePath(stripLocale(window.location.pathname), 'ko')}${window.location.search}${window.location.hash}`);
      chooseLocale('ko');
    }
    readLocation();
    window.addEventListener('popstate', readLocation);
    void boot();
    return () => window.removeEventListener('popstate', readLocation);
  });

  $effect(() => {
    document.title = session.phase === 'ready' ? `${t().titles[view]} · Sandboxer` : 'Sandboxer';
  });
</script>

{#snippet brand()}
  <div class="flex items-center gap-2">
    <BrandMark class="size-7 shrink-0" />
    <span class="text-sm font-semibold">Sandboxer</span>
  </div>
{/snippet}

<Tooltip.Provider>
  {#if session.phase === 'setup'}
    <AuthPage mode="setup" />
  {:else if session.phase === 'login' && signInLoaded}
    <AuthPage mode="login" {signIn} />
  {:else if session.phase === 'loading' || session.phase === 'login'}
    <main class="grid min-h-svh place-items-center"><Spinner class="text-muted-foreground" /></main>
  {:else if session.phase === 'unavailable'}
    <main class="grid min-h-svh place-items-center bg-muted p-6">
      <Card.Root class="w-full max-w-md">
        <Card.Header>{@render brand()}</Card.Header>
        <Card.Content>
          <Alert.Root variant="destructive"><Warning aria-hidden="true" /><Alert.Title>{t().unavailableTitle}</Alert.Title><Alert.Description>{t().unavailableBody}</Alert.Description></Alert.Root>
        </Card.Content>
        <Card.Footer class="justify-end"><Button onclick={() => void boot()}>{t().retry}</Button></Card.Footer>
      </Card.Root>
    </main>
  {:else if session.admin}
    <Sidebar.Provider>
      <AppSidebar {view} adminName={session.admin.name} onNavigate={navigate} onLogout={() => void logout()} />
      <Sidebar.Inset class="min-w-0 bg-muted dark:bg-background">
        <header class="sticky top-0 z-20 flex h-12 items-center gap-2 border-b bg-background px-3 select-none md:hidden">
          <Sidebar.Trigger />
          {@render brand()}
          <div class="ms-auto flex items-center gap-0.5">
            <LocaleSwitch align="end" />
            <ThemeToggle align="end" />
            <IconButton label={t().logout} icon={ArrowExit} side="bottom" align="end" onclick={() => void logout()} />
          </div>
        </header>
        <div class="mx-auto w-full max-w-5xl min-w-0 flex-1 px-4 pt-4 pb-8 lg:px-6 lg:pt-6" data-content>
          {#if view === 'overview'}
            <OverviewPage {navigate} />
          {:else if view === 'hosts'}
            {#if hostSegment}
              {#key hostSegment}<HostDetailPage segment={hostSegment} {openPath} />{/key}
            {:else}
              <HostsPage {openPath} />
            {/if}
          {:else if view === 'software'}
            <SoftwarePage />
          {:else if view === 'network'}
            <NetworkPage />
          {:else if view === 'images'}
            <ImagesPage {navigate} />
          {:else if view === 'admins'}
            <AdminsPage />
          {:else if view === 'audit'}
            <AuditPage />
          {/if}
        </div>
      </Sidebar.Inset>
    </Sidebar.Provider>
  {/if}
</Tooltip.Provider>

<Toaster position="bottom-right" />
