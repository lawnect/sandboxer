import { translations } from './admin/i18n.svelte';

// shadcn-svelte 컴포넌트 안에 들어가는 공통 문구입니다(관리 콘솔의 언어 설정을 따릅니다).
export const uiText = translations({
  close: 'Close',
  morePages: 'More pages',
  more: 'More',
  previous: 'Previous',
  next: 'Next',
  previousPage: 'Previous page',
  nextPage: 'Next page',
  toggleSidebar: 'Toggle sidebar',
  sidebar: 'Navigation',
  sidebarDescription: 'Displays the mobile navigation menu.',
  breadcrumb: 'Breadcrumb',
  loading: 'Loading',
}, {
  close: '닫기',
  morePages: '페이지 더 보기',
  more: '더 보기',
  previous: '이전',
  next: '다음',
  previousPage: '이전 페이지',
  nextPage: '다음 페이지',
  toggleSidebar: '사이드바 토글',
  sidebar: '탐색 메뉴',
  sidebarDescription: '모바일 탐색 메뉴를 표시합니다.',
  breadcrumb: '이동 경로',
  loading: '불러오는 중',
});
