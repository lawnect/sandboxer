<script lang="ts">
  import * as Sidebar from '$lib/components/ui/sidebar/index.js';
  import { useSidebar } from '$lib/components/ui/sidebar/index.js';
  import { translations } from '../i18n.svelte';
  import { ArrowExit, Box, BoxFilled, Cube, CubeFilled, Globe, GlobeFilled, History, HistoryFilled, LayoutCellFour, LayoutCellFourFilled, People, PeopleFilled, Person, Server, ServerFilled, type IconComponent } from '../icons';
  import { pageHref } from '../nav';
  import type { PageKey } from '../types';
  import BrandMark from './BrandMark.svelte';
  import IconButton from './IconButton.svelte';
  import LocaleSwitch from './LocaleSwitch.svelte';
  import ThemeToggle from './ThemeToggle.svelte';
  import TruncateText from './TruncateText.svelte';

  let { view, adminName, onNavigate, onLogout }: { view: PageKey; adminName: string; onNavigate: (page: PageKey) => void; onLogout: () => void } = $props();

  const t = translations({
    subtitle: 'Admin Console',
    menuLabel: 'Navigation',
    logout: 'Sign out',
    overview: 'Overview',
    hosts: 'Hosts',
    software: 'Software',
    network: 'Network',
    images: 'Images',
    admins: 'Administrators',
    audit: 'Audit log',
  }, {
    subtitle: '관리 콘솔',
    menuLabel: '탐색 메뉴',
    logout: '로그아웃',
    overview: '개요',
    hosts: '호스트',
    software: '소프트웨어',
    network: '네트워크',
    images: '이미지',
    admins: '관리자',
    audit: '감사 로그',
  });

  // 메뉴는 기본 상태에 regular, 선택된 상태에 같은 크기의 filled 아이콘을 씁니다.
  const items: { page: PageKey; icon: IconComponent; activeIcon: IconComponent }[] = [
    { page: 'overview', icon: LayoutCellFour, activeIcon: LayoutCellFourFilled },
    { page: 'hosts', icon: Server, activeIcon: ServerFilled },
    { page: 'software', icon: Box, activeIcon: BoxFilled },
    { page: 'network', icon: Globe, activeIcon: GlobeFilled },
    { page: 'images', icon: Cube, activeIcon: CubeFilled },
    { page: 'admins', icon: People, activeIcon: PeopleFilled },
    { page: 'audit', icon: History, activeIcon: HistoryFilled },
  ];

  const sidebar = useSidebar();

  function follow(event: MouseEvent, page: PageKey): void {
    if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    sidebar.setOpenMobile(false);
    onNavigate(page);
  }
</script>

<!-- 메뉴는 끌거나 글자를 선택하지 않습니다: 링크·로고는 draggable="false", 사이드바 전체는 select-none. -->
<Sidebar.Root collapsible="offcanvas" class="select-none">
  <Sidebar.Header class="border-b border-dashed">
    <Sidebar.Menu>
      <Sidebar.MenuItem>
        <Sidebar.MenuButton size="lg" class="h-auto gap-3 py-2">
          {#snippet child({ props })}
            <a {...props} href={pageHref('overview')} draggable="false" onclick={(event) => follow(event, 'overview')}>
              <BrandMark class="size-9 shrink-0" />
              <span class="grid min-w-0 gap-0.5">
                <span class="truncate text-sm leading-4 font-semibold">Sandboxer</span>
                <span class="truncate text-xs leading-4 text-muted-foreground">{t().subtitle}</span>
              </span>
            </a>
          {/snippet}
        </Sidebar.MenuButton>
      </Sidebar.MenuItem>
    </Sidebar.Menu>
  </Sidebar.Header>
  <Sidebar.Content>
    <nav aria-label={t().menuLabel}>
      <Sidebar.Group>
        <Sidebar.GroupContent>
          <Sidebar.Menu>
            {#each items as item (item.page)}
              <Sidebar.MenuItem>
                <Sidebar.MenuButton isActive={view === item.page}>
                  {#snippet child({ props })}
                    <a href={pageHref(item.page)} {...props} draggable="false" aria-current={view === item.page ? 'page' : undefined} onclick={(event) => follow(event, item.page)}>
                      {#if view === item.page}<item.activeIcon aria-hidden="true" />{:else}<item.icon aria-hidden="true" />{/if}
                      <span>{t()[item.page]}</span>
                    </a>
                  {/snippet}
                </Sidebar.MenuButton>
              </Sidebar.MenuItem>
            {/each}
          </Sidebar.Menu>
        </Sidebar.GroupContent>
      </Sidebar.Group>
    </nav>
  </Sidebar.Content>
  <Sidebar.Footer class="gap-2 border-t border-dashed">
    <div class="flex min-w-0 items-center gap-2 px-2 py-0.5 text-xs">
      <Person class="size-3.5 shrink-0 text-muted-foreground" aria-hidden="true" />
      <TruncateText text={adminName} class="font-medium text-foreground" />
    </div>
    <div class="flex flex-row items-center gap-1">
      <LocaleSwitch side="top" align="start" />
      <ThemeToggle side="top" align="start" />
      <span class="flex-1"></span>
      <IconButton label={t().logout} icon={ArrowExit} side="top" align="end" onclick={onLogout} />
    </div>
  </Sidebar.Footer>
</Sidebar.Root>
