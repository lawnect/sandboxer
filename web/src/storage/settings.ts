// 호스트가 정한 저장 설정을 저장소가 읽는 값으로 바꾼다.
//
// ## 목적
// - 호스트 프로토콜의 `Settings`(모든 칸이 선택)를 기본값으로 채워 저장소 코드가 칸마다 undefined를 따지지 않게 한다.
// - 범위는 프로토콜이 정하고(`protocol/host.v1.ts`, 받을 때 검증한다) 여기서는 다시 고치지 않는다.
//
// ## 파이프라인
// 호스트 `welcome.settings`(또는 개발 모드의 덮어쓴 값) → [LaunchContext] → [storageSettings] → 저장소 관리자
//
// ## 불변식
// - 프로토콜이 검증한 `Settings`만 받는다. 범위 밖의 값을 조용히 고쳐 쓰지 않는다.
// - 호스트가 칸을 보내지 않으면 기본값이다: 사이트 로그인 유지 끔, 동기화 15초, 디스크 4 GiB, 꾸러미 없음.
import { DISK_SIZE_MIB, SYNC_INTERVAL_SECONDS, type Settings } from '../../../protocol/host.v1.ts';

export type PackageLists = { debian: string[]; pip: string[]; npm: string[] };

export type StorageSettings = {
  // 사이트 로그인 유지. 끄면 브라우저 프로필은 메모리에만 있고 세션이 끝나면 사라진다.
  keepLogins: boolean;
  // vm.sync()를 부르는 주기(초).
  syncIntervalSeconds: number;
  // 홈 디스크 크기 상한(MiB). 줄어들지 않고 늘릴 수만 있다.
  diskSizeMiB: number;
  // 호스트가 미리 설치해 두라는 꾸러미. AI는 바꿀 수 없다.
  packages: PackageLists;
};

// 홈 디스크 기본 크기 4 GiB: 내려받은 파일과 브라우저 프로필, 설치한 꾸러미를 넣고도 넉넉하다.
// IndexedDB에는 쓴 블록만 저장되므로 크기를 크게 잡아도 쓰기 전에는 저장 공간을 쓰지 않는다. 한편 브라우저는
// 출처 전체에 쓸 수 있는 양을 남은 디스크의 일부로 제한하므로(Chrome은 최대 60%) 너무 크게 잡으면 디스크가 차기 전에 브라우저 한도가 먼저 찬다.
export const defaultSettings: StorageSettings = {
  keepLogins: false,
  syncIntervalSeconds: SYNC_INTERVAL_SECONDS.default,
  diskSizeMiB: DISK_SIZE_MIB.default,
  packages: { debian: [], pip: [], npm: [] },
};

export function storageSettings(settings: Settings): StorageSettings {
  return {
    keepLogins: settings.keepLogins ?? defaultSettings.keepLogins,
    syncIntervalSeconds: settings.syncIntervalSeconds ?? defaultSettings.syncIntervalSeconds,
    diskSizeMiB: settings.diskSizeMiB ?? defaultSettings.diskSizeMiB,
    packages: { debian: [...(settings.packages?.debian ?? [])], pip: [...(settings.packages?.pip ?? [])], npm: [...(settings.packages?.npm ?? [])] },
  };
}
