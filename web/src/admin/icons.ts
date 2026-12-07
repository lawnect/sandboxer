// 관리 콘솔 화면의 아이콘은 모두 Fluent UI System Icons입니다. 글자 옆(16px)에는 16px 버전을 쓰고,
// 12px·20px 등 다른 크기 버전은 이름 뒤 숫자로 구분합니다(숫자 없음 = 16px). 공용 UI 부품이 쓰는 아이콘은 ../icons에 있습니다.
import type { Component } from 'svelte';

export type IconComponent = Component<{ class?: string; 'aria-hidden'?: 'true' }>;

export { Dismiss, Info, Warning } from '../icons';

export { default as Add } from '~icons/fluent/add-16-regular';
export { default as ArrowEnter } from '~icons/fluent/arrow-enter-16-regular';
export { default as ArrowExit } from '~icons/fluent/arrow-exit-16-regular';
export { default as ArrowReset20 } from '~icons/fluent/arrow-reset-20-regular';
export { default as ArrowRight12 } from '~icons/fluent/arrow-right-12-regular';
export { default as ArrowSort } from '~icons/fluent/arrow-sort-16-regular';
export { default as ArrowSortDown } from '~icons/fluent/arrow-sort-down-16-regular';
export { default as ArrowSortUp } from '~icons/fluent/arrow-sort-up-16-regular';
export { default as ArrowUndo } from '~icons/fluent/arrow-undo-16-regular';
export { default as Delete } from '~icons/fluent/delete-16-regular';
export { default as History20 } from '~icons/fluent/history-20-regular';
export { default as Info12 } from '~icons/fluent/info-12-regular';
export { default as Key } from '~icons/fluent/key-16-regular';
export { default as LocalLanguage } from '~icons/fluent/local-language-16-regular';
export { default as LockClosed } from '~icons/fluent/lock-closed-16-regular';
export { default as Person } from '~icons/fluent/person-16-regular';
export { default as PersonAdd } from '~icons/fluent/person-add-16-regular';
export { default as Play } from '~icons/fluent/play-16-regular';
export { default as PlugConnected } from '~icons/fluent/plug-connected-16-regular';
export { default as Save } from '~icons/fluent/save-16-regular';
export { default as Search } from '~icons/fluent/search-16-regular';
export { default as ShieldKeyhole } from '~icons/fluent/shield-keyhole-16-regular';
export { default as Server20 } from '~icons/fluent/server-20-regular';
export { default as Cube20 } from '~icons/fluent/cube-20-regular';
export { default as People20 } from '~icons/fluent/people-20-regular';
export { default as WeatherMoon } from '~icons/fluent/weather-moon-16-regular';
export { default as WeatherSunny } from '~icons/fluent/weather-sunny-16-regular';
export { default as Cube24 } from '~icons/fluent/cube-24-regular';

// 사이드바 메뉴는 기본 상태에 regular, 선택된 상태에 같은 크기의 filled 아이콘을 씁니다.
export { default as LayoutCellFour } from '~icons/fluent/layout-cell-four-16-regular';
export { default as LayoutCellFourFilled } from '~icons/fluent/layout-cell-four-16-filled';
export { default as Server } from '~icons/fluent/server-16-regular';
export { default as ServerFilled } from '~icons/fluent/server-16-filled';
export { default as Box } from '~icons/fluent/box-16-regular';
export { default as BoxFilled } from '~icons/fluent/box-16-filled';
export { default as Globe } from '~icons/fluent/globe-16-regular';
export { default as GlobeFilled } from '~icons/fluent/globe-16-filled';
export { default as Cube } from '~icons/fluent/cube-16-regular';
export { default as CubeFilled } from '~icons/fluent/cube-16-filled';
export { default as People } from '~icons/fluent/people-16-regular';
export { default as PeopleFilled } from '~icons/fluent/people-16-filled';
export { default as History } from '~icons/fluent/history-16-regular';
export { default as HistoryFilled } from '~icons/fluent/history-16-filled';
