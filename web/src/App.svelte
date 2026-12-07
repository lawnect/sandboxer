<script lang="ts">
  import { onMount, tick } from 'svelte';
  import * as Alert from '$lib/components/ui/alert/index.js';
  import { Badge } from '$lib/components/ui/badge';
  import { Spinner } from '$lib/components/ui/spinner/index.js';
  import * as Tooltip from '$lib/components/ui/tooltip/index.js';
  import IconButton from './components/IconButton.svelte';
  import FilePanel from './components/FilePanel.svelte';
  import StoragePanel from './components/StoragePanel.svelte';
  import StorageNotices from './components/StorageNotices.svelte';
  import ResetDialog from './components/ResetDialog.svelte';
  import HostBar from './components/HostBar.svelte';
  import HostPanel from './components/HostPanel.svelte';
  import { Expand, Collapse, Folder, Keyboard, Clipboard, ClipboardDone, Database, Warning, Dismiss } from './icons';
  import { labels } from './i18n.svelte';
  import { storageText } from './storage/text';
  import { SandboxStorage } from './storage/manager.svelte';
  import { startGuest, type Guest, type Update } from './guest';
  import { chooseGuestSize } from './display';
  import { attachInput, type ClipboardEvent2 } from './input';
  import { isMacHost } from './keymap';
  import { Files } from './files.svelte';
  import type { CacheState } from './chunk-cache/register';
  import { HostFlow } from './host/flow.svelte';
  import { DEV_OVERRIDE_KEY, devContext, parseLaunchHash, type LaunchContext } from './host/launch';
  import { hostText } from './host/text';

  let main: HTMLElement;
  let canvas: HTMLCanvasElement;
  let field: HTMLTextAreaElement;
  let phase = $state<Parameters<Update>[0]>('boot');
  let detail = $state('');
  let full = $state(false);
  let cache = $state<CacheState>();
  let ready = $state(false);
  let filesOpen = $state(false);
  let storageOpen = $state(false);
  let resetOpen = $state(false);
  let dragging = $state(false);
  let clip = $state<ClipboardEvent2 | 'idle'>('idle');
  let preview = $state({ text: '', left: 0, top: 0 });
  // `#host=`로 열면 호스트 흐름(로그인 왕복·연결·창 잠금)이 끝난 뒤에 부팅한다. 없으면 개발 모드로 곧바로 부팅한다.
  const flow = parseLaunchHash(location.hash).kind === 'dev' ? undefined : new HostFlow();
  const files = new Files();
  const storage = new SandboxStorage();
  const mac = isMacHost();
  let clipTimer: ReturnType<typeof setTimeout> | undefined;

  const clipText = $derived({
    idle: labels().clipboardIdle, toGuest: labels().clipboardToGuest, toHost: labels().clipboardToHost,
    blocked: labels().clipboardBlocked, failed: labels().clipboardFailed,
  }[clip]);
  const cacheText = $derived(({ persistent: labels().cachePersistent, 'best-effort': labels().cacheBestEffort, off: labels().cacheOff } as const)[cache ?? 'off']);

  // 호스트 흐름이 끝나기 전의 상태 배지 글자. 게스트 부팅이 시작되면 게스트의 단계가 대신 보인다.
  const launching = $derived(flow && (flow.phase === 'starting' || flow.phase === 'confirming' || flow.phase === 'authorizing' || flow.phase === 'connecting' || flow.phase === 'handover' || flow.phase === 'ended') ? flow.phase : undefined);
  const badge = $derived(launching ? hostText()[launching === 'ended' ? 'ended' : launching] : labels()[phase]);
  const failed = $derived(phase === 'error' || (flow?.phase === 'ended' && flow.ended?.kind === 'failed'));
  const isReady = $derived(phase === 'ready' && !launching);
  const isBusy = $derived(
    !failed &&
    flow?.phase !== 'ended' &&
    flow?.phase !== 'confirming' &&
    (phase === 'boot' || phase === 'display' || phase === 'packages' || launching === 'starting' || launching === 'authorizing' || launching === 'connecting' || launching === 'handover'),
  );
  const badgeClass = $derived(
    failed
      ? ''
      : isReady
        ? 'bg-emerald-500/10 text-emerald-700 dark:bg-emerald-400/15 dark:text-emerald-300'
        : isBusy
          ? 'bg-secondary text-secondary-foreground'
          : 'bg-muted text-muted-foreground',
  );
  const dotClass = $derived(
    failed
      ? 'bg-destructive'
      : isReady
        ? 'bg-emerald-600 dark:bg-emerald-400'
        : isBusy
          ? 'bg-primary'
          : 'bg-muted-foreground/60',
  );
  const showHostBar = $derived(Boolean(flow && flow.phase !== 'starting' && flow.phase !== 'confirming' && flow.phase !== 'authorizing' && flow.displayName));

  onMount(() => {
    let stop = () => {};
    let unmounted = false;
    // 초기화가 게스트를 먼저 멈춘다. 호스트 흐름이 부팅을 늦출 수 있으므로 그때그때 현재의 정지 함수를 부른다.
    storage.onStop(() => stop());
    // 게스트 화면은 창 크기에 맞추되 SDK 화소 상한 안에서 가장 크게 잡는다. 부팅 직전에 정하고 이후엔 CSS로만 늘이고 줄인다.
    // 호스트 흐름은 시작 뒤에 호스트 줄을 더하므로, 그 줄이 그려진 뒤(tick)의 화면 영역을 잰다. 캔버스 크기와 --aspect를 같이 정해
    // 화면 비율과 캔버스 비율이 어긋나 아래가 잘리는 일이 없게 한다.
    const begin = async (context: LaunchContext, wisp?: string) => {
      await tick();
      if (unmounted) return;
      const size = chooseGuestSize(main.clientWidth, main.clientHeight, devicePixelRatio);
      canvas.width = size.width;
      canvas.height = size.height;
      main.style.setProperty('--aspect', String(size.width / size.height));
      stop = start(size, context, wisp);
    };
    if (flow) {
      flow.onStop(() => stop());
      void flow.start().then((plan) => (plan ? begin(plan.context, plan.wisp) : undefined)).catch((error) => {
        console.error('Host launch crashed', error);
        flow.end('unavailable', false);
      });
    } else {
      // 개발 모드: 시험이 다른 사용자·열쇠·설정으로 열 수 있게 localStorage 값이 개발용 맥락을 덮는다. 호스트 모드는 읽지 않는다.
      let override: string | null = null;
      try { override = localStorage.getItem(DEV_OVERRIDE_KEY); } catch { /* 저장소 접근 차단 */ }
      void begin(devContext(override));
    }
    return () => {
      unmounted = true;
      clearTimeout(clipTimer);
      flow?.dispose();
      stop();
    };
  });

  function start(size: ReturnType<typeof chooseGuestSize>, context: LaunchContext, wisp?: string) {
    return startGuest(canvas, size, {
      storage,
      update: (next, reason) => {
        phase = next;
        detail = reason ?? '';
        if (next === 'error') {
          ready = false;
          flow?.guestEnded('guest_error');
        } else if (next === 'stopped') {
          ready = false;
          flow?.guestEnded('guest_stopped');
        }
      },
      cache: (state) => { cache = state; },
      ready: (guest: Guest) => {
        files.attach(guest);
        ready = true;
        flow?.guestReady(guest.agent);
        attachInput(guest, field, {
          activity: () => flow?.userActivity(),
          preview(text, x, y) {
            const box = main.getBoundingClientRect();
            // 게스트에서 입력 위치를 알 수 없어 마지막 클릭 자리 근처에 둔다. 화면 밖으로 나가지 않게 맞춘다.
            preview = { text, left: Math.max(4, Math.min(x - box.left + 12, box.width - 160)), top: Math.max(4, Math.min(y - box.top + 24, box.height - 40)) };
          },
          clipboard(event) {
            clip = event;
            clearTimeout(clipTimer);
            clipTimer = setTimeout(() => { clip = 'idle'; }, 4000);
          },
        }).focus();
      },
    }, { context, wisp });
  }

  async function fullscreen() {
    try { if (document.fullscreenElement) await document.exitFullscreen(); else await document.documentElement.requestFullscreen(); }
    catch (e) { detail = String(e); }
  }

  // 파일을 캔버스에 끌어다 놓으면 올린다. 폴더는 올릴 수 없다.
  const hasFiles = (e: DragEvent) => e.dataTransfer?.types.includes('Files');
  function drop(e: DragEvent) {
    e.preventDefault();
    dragging = false;
    const items = [...(e.dataTransfer?.items ?? [])].filter((item) => item.kind === 'file');
    const list: File[] = [];
    for (const item of items) {
      const file = item.getAsFile();
      if (!file) continue;
      if (item.webkitGetAsEntry()?.isDirectory) files.reject(file.name, 'folder');
      else list.push(file);
    }
    filesOpen = true;
    if (ready) files.upload(list);
    else for (const file of list) files.reject(file.name, 'starting');
  }
</script>
<svelte:document onfullscreenchange={() => full = !!document.fullscreenElement}/>
<Tooltip.Provider delayDuration={300}>
  <!-- 상단 막대 한 줄: 상태, (호스트에서 연 세션이면) 호스트·이용자 이름과 제어 상태, 오른쪽 끝의 도구 단추. 좁은 창에서는 줄을 바꾼다. -->
  <header class="flex min-h-11 shrink-0 flex-wrap items-center gap-x-3 gap-y-1.5 border-b border-border bg-background px-3 py-1.5 select-none">
    <div class="flex items-center gap-2">
      <div role="status" class="flex items-center">
        <Tooltip.Root>
          <Tooltip.Trigger>
            {#snippet child({ props })}
              <button {...props} type="button" class="plain" aria-label={`${badge} — ${labels().cache}`}>
                <Badge variant={failed ? 'destructive' : 'secondary'} class={`h-6 gap-1.5 px-2 ${badgeClass}`}>
                  <span class={`size-1.5 shrink-0 ${dotClass}`} aria-hidden="true"></span>
                  {badge}
                </Badge>
              </button>
            {/snippet}
          </Tooltip.Trigger>
          <Tooltip.Content side="bottom" align="start" class="max-w-xs whitespace-pre-line">{labels().cache + ': ' + (cache ? cacheText : '…')}</Tooltip.Content>
        </Tooltip.Root>
      </div>
      {#if isBusy}<Spinner class="size-3.5 text-muted-foreground" aria-label={labels().progress} />{/if}
    </div>
    {#if showHostBar && flow}<HostBar {flow} />{/if}
    <div class={`ml-auto flex items-center gap-0.5 ${showHostBar ? 'sm:border-l sm:border-border sm:pl-2' : ''}`}>
      <IconButton label={labels().shortcuts} tip={labels().shortcutLines(mac).join('\n')} icon={Keyboard} data-action="shortcuts" />
      <IconButton label={labels().clipboard} tip={labels().clipboard + ': ' + clipText} icon={clip === 'toGuest' || clip === 'toHost' ? ClipboardDone : Clipboard} data-action="clipboard" data-clipboard={clip} />
      <IconButton label={labels().files} tip={labels().filesTip} icon={Folder} data-action="files" onclick={() => filesOpen = true} />
      <span class="relative inline-flex">
        <IconButton label={storageText().title} tip={storage.persistence === 'refused' ? storageText().tipRefused : storageText().tip} icon={Database} data-action="storage" onclick={() => storageOpen = true} />
        {#if storage.persistence === 'refused'}<span class="pointer-events-none absolute right-0.5 top-0.5 size-2 rounded-full bg-amber-500 ring-2 ring-background" data-indicator="persist-refused" aria-hidden="true"></span>{/if}
      </span>
      <IconButton label={full ? labels().exit : labels().fullscreen} icon={full ? Collapse : Expand} align="end" data-action="fullscreen" onclick={fullscreen} />
    </div>
  </header>
  <main bind:this={main} class:dragging data-slot={flow?.slot || undefined}
    ondragenter={(e) => { if (hasFiles(e)) { e.preventDefault(); dragging = true; } }}
    ondragover={(e) => { if (hasFiles(e)) e.preventDefault(); }}
    ondragleave={(e) => { if (!main.contains(e.relatedTarget as Node | null)) dragging = false; }}
    ondrop={drop}>
    {#if flow}<HostPanel {flow} />{/if}
    {#if (detail && flow?.phase !== 'ended') || storage.notices.length}
      <div class="absolute inset-x-3 top-3 z-20 mx-auto grid max-w-lg gap-2">
        {#if detail && flow?.phase !== 'ended'}
          <Alert.Root variant="destructive" class="bg-card shadow-md">
            <Warning aria-hidden="true" />
            <Alert.Description>{detail}</Alert.Description>
            <Alert.Action>
              <IconButton label={labels().close} icon={Dismiss} size="icon-xs" onclick={() => { detail = ''; }} />
            </Alert.Action>
          </Alert.Root>
        {/if}
        <StorageNotices {storage} onReset={() => resetOpen = true} />
      </div>
    {/if}
    <canvas bind:this={canvas} width={1200} height={800} aria-label={labels().screen}></canvas>
    <textarea bind:this={field} class="field" aria-label={labels().input} autocomplete="off" autocapitalize="off" spellcheck="false" rows="1"></textarea>
    {#if preview.text}
      <div class="preview" role="status" aria-label={labels().composing} style:left={preview.left + 'px'} style:top={preview.top + 'px'}>{preview.text}</div>
    {/if}
    {#if dragging}<div class="drop" aria-hidden="true">{labels().dropHere}</div>{/if}
  </main>
  <FilePanel {files} bind:open={filesOpen} {ready} />
  <StoragePanel {storage} bind:open={storageOpen} {ready} onReset={() => { storageOpen = false; resetOpen = true; }} />
  <ResetDialog bind:open={resetOpen} name={storage.displayName} busy={storage.resetting} failed={storage.resetFailed} onConfirm={() => storage.reset()} />
</Tooltip.Provider>
