<p align="center"><a href="README.md">English</a> · <b>한국어</b></p>

# 게스트 이미지

저장소 루트에서 `IMAGE_OUT` 환경 변수에 작업 트리 외부의 출력 디렉터리를 지정합니다. 빌드에는 Go 1.26, `curl`, 그리고 Linux arm64 컨테이너를 지원하는 Docker CLI 호환 컨테이너 엔진이 필요합니다. 대응 소스 수집에는 `xz`가 필요하며, SDK 부팅 테스트는 Node.js 24와 루트 잠금 파일 기준으로 `npm ci`로 설치한 의존성을 사용합니다.

```sh
go run ./cmd/sandboxer-image build --out "$IMAGE_OUT" --level 3
go run ./cmd/sandboxer-image verify --out "$IMAGE_OUT"
node image/test/boot.ts "$IMAGE_OUT/sandboxer-guest-0.1.0-dev.erofs"
SANDBOXER_IMAGE="$IMAGE_OUT/sandboxer-guest-0.1.0-dev.erofs" node --test image/test/agent.test.ts
```

`agent.test.ts`는 이미지를 직접 부팅해 페이지와 동일한 클라이언트로 게스트 에이전트를 검증합니다. 명령 실행, 파일 조작, `Downloads` 폴더, 붙여넣기, 로컬 테스트 페이지에서의 브라우저 동작(한글 입력·읽기 검증·클릭·키·스크롤·스크린샷), 데몬 재시작과 종료, 그리고 계정 분리 검사를 수행합니다. 계정 분리 검사는 `image/test/probe`를 linux/arm64 바이너리로 빌드해(`SANDBOXER_GOARCH`, `GO`로 조정 가능) 게스트 내부의 `agent` 계정으로 실행하며, `browser` 계정·Chromium 프로필·`/proc/<pid>`·`ptrace`·`pidfd_getfd`·TCP 디버깅 포트·`sudo` 접근 시도가 모두 차단되는지 확인합니다. `SANDBOXER_HOME_DISK=1`을 지정하면 두 번째 디스크를 `sandboxer-guest storage open --keep-logins`로 포맷해 `/home`에 마운트한 실제 페이지 구성 그대로 전체 검사를 반복하며, `/home/browser` 프로필 보호와 `agent` 계정의 `storage`·`packages` 명령 거절까지 확인합니다.

빌더는 상류 릴리스의 배포판 목록을 설정에 고정된 이름·이미지 ID·크기·파일명·SHA-256과 대조합니다. `--input-cache <directory>` 옵션으로 읽기 전용 베이스 이미지와 내용 해시로 식별되는 Debian 아카이브 캐시를 재사용할 수 있으며, 누락된 항목만 빌더 자체 캐시로 내려받습니다. 고정 빌더 컨테이너와 추출된 게스트 루트 모두 HTTPS 스냅샷 저장소와 아카이브 키링으로 서명을 검증하며, 각 소스 색인의 해시는 인증된 `InRelease` 파일과 일치해야 합니다. 오프라인 패키지 설치 전 캐시된 모든 `.deb` 아카이브의 크기와 SHA-256을 APT 메타데이터와 대조합니다.

이미지 CLI는 자신과 게스트 시작 바이너리를 정적 Linux arm64 실행 파일로 교차 컴파일합니다. 빌드 컨테이너는 chroot 안에서 이미지 CLI를 실행해 패키지를 업그레이드하고 `config/packages.txt`, `config/pip.txt`, `config/npm.txt` 목록과 사용자 계정을 구성합니다. 추가 Python 패키지는 `/opt/guest-python` 가상 환경에 설치되며, 추가 npm 패키지는 전역으로 설치됩니다. 기본 런타임 구성은 Debian 패키지로 제공됩니다.

기본 구성에는 `e2fsprogs`가 포함되어 있습니다. `sandboxer-guest storage open`이 `mke2fs`로 사용자 홈 디스크를 포맷하고 마운트 전 `e2fsck`로 점검하며, 호스트가 디스크 용량을 늘리면 `resize2fs`로 확장합니다. 저장소 테스트에서는 같은 패키지의 `filefrag`도 사용합니다.

한국어·일본어·중국어 문자와 이모지가 정상적으로 표시되도록 Noto CJK와 Noto Color Emoji를 설치합니다(두 패키지로 이미지 크기가 88,449,024바이트 증가합니다). Chromium 관리 정책은 DNS-over-HTTPS와 QUIC를 비활성화하고, 브라우저 로그인 및 동기화 안내를 끄며, 내려받기 확인 창 없이 계정의 `Downloads` 폴더로 즉시 저장하도록 설정합니다. Chromium은 `browser` 계정으로, 게스트 에이전트의 명령과 파일 작업은 `agent` 계정으로 분리해 실행하며 두 계정 모두 독립된 홈 디렉터리를 가집니다. SDK 기본 `user` 계정도 `sudo` 권한이 없으며 `sudo` 규칙은 `root`만 허용합니다. 디스플레이 시작 명령은 장치 이름으로 키보드와 절대 좌표 포인터를 찾아 X 인증 쿠키와 함께 fbdev 기반 Xorg를 띄우고 인증된 X 클라이언트가 연결될 때까지 대기합니다. 게스트 에이전트는 X 화면 크기에 맞춘 일반 창으로 Chromium을 실행하고 `browser` 전용 런타임 디렉터리에 프로필을 생성합니다.

```text
/opt/sandboxer/bin/sandboxer-guest agent
/opt/sandboxer/bin/sandboxer-guest display start
/opt/sandboxer/bin/sandboxer-guest input text
/opt/sandboxer/bin/sandboxer-guest clipboard read
/opt/sandboxer/bin/sandboxer-guest clipboard hold --since N
/opt/sandboxer/bin/sandboxer-guest files list | put <name> <size> | get <name>
```

페이지는 `agent`를 `root`로 한 번 실행해 콘솔 파이프로 통신합니다([프로토콜](../protocol/GUEST-AGENT.ko.md)). 데몬은 `display start`를 `root`로, Chromium 실행(`session.start`)을 `browser` 계정으로, 일반 명령과 파일 작업을 `agent` 계정으로 수행하며, `input.paste`·`clipboard.read`·`downloads.*` 동작은 페이지를 대신해 `browser` 계정으로 실행합니다. `fs-helper`는 파일 작업 전용 보조 명령이며 `root` 권한 실행을 거부합니다.

- `input text`: 표준 입력의 텍스트를 읽어 `xclip` 없이 X 프로토콜로 직접 클립보드 소유자가 된 뒤 `ready`를 한 번 출력합니다. 이후 페이지가 게스트 키보드로 `Ctrl+V`를 전송합니다. `TARGETS`에는 지원 형식 목록을, 텍스트 형식(`UTF8_STRING`, `text/plain;charset=utf-8`, `text/plain`, `TEXT`, ISO 8859-1 범위 내 `STRING`)에는 본문(대용량은 INCR 분할 전송)을 응답하고, 그 외 형식은 거절합니다. 텍스트를 전달하고 마지막 요청 이후 일정 유휴 시간(0.3초, 1회만 읽힌 경우 1.5초)이 지나면 종료하며, 소유권을 놓기 전에 X 서버가 이미 전달한 요청에 모두 응답한 뒤 기존 사용자 클립보드를 복원합니다(Chromium 156처럼 응답 타임아웃이 없는 앱에서 클립보드 읽기가 영구 중단되는 현상을 방지합니다). 기한(기본 5초 + MiB당 1초) 안에 텍스트 요청이 없으면 요청된 형식 이력과 대기 시간을 표준 오류에 남기고 실패하며, 늦은 요청이 이전 텍스트를 잘못 붙여넣지 않도록 기존 클립보드는 복원하지 않습니다.
- `clipboard read`: 게스트 클립보드 텍스트를 UTF-8로 표준 출력에 기록합니다(INCR 전송 포함).
- `clipboard hold --since N`: `input text`가 기존 클립보드를 복원할 때 띄우는 백그라운드 소유자 프로세스입니다. 서버 시각 `N` 이후 다른 앱이 클립보드를 가져가지 않았으면 소유권을 유지하다가 다른 앱이 클립보드를 점유하면 종료합니다.
- `files`: `Downloads` 폴더의 목록 조회·업로드·다운로드를 처리합니다. 임시 파일에 기록한 뒤 안전하지 않은 이름을 거절하고 덮어쓰기 없이 저장하며, 다운로드가 진행 중이지 않은 일반 파일만 읽습니다.

빌더는 `mkfs.erofs`에 `kwroot` 레이블을 지정하고 `fsck.erofs`로 파일시스템 무결성을 검증합니다. 매니페스트에는 설정 해시, 이미지 식별자, 설치된 바이너리 및 소스 패키지 버전이 기록됩니다. `chunks.json`의 `i`번째 항목은 `i * chunkSize` 오프셋부터의 바이트 해시이며, 마지막 청크는 EOF까지이므로 크기가 더 작을 수 있습니다. 개발 기본 압축 레벨은 zstd 3이며 릴리스 빌드는 `--level 19`를 사용합니다. 동일 출력 디렉터리의 빌드·검증·소스 수집은 파일 잠금으로 직렬화되며 `SHA256SUMS`가 마지막에 생성됩니다.

## 관리 콘솔의 소프트웨어 목록

```sh
go run ./cmd/sandboxer-image build --out "$IMAGE_OUT" --packages-from ../sandboxer-data
```

`--packages-from` 옵션에 관리 콘솔의 데이터 디렉터리를 지정할 수 있습니다. 콘솔은 Debian·pip·npm 목록을 해당 디렉터리의 `software/*.txt` 파일에 저장하며, 빌더는 이를 레시피의 `config/` 목록에 병합합니다. 패키지 이름은 콘솔과 동일한 규칙으로 재검증하고 중복을 제거하며, 잘못된 항목이 있으면 빌드를 시작하기 전에 중단합니다. 관리 콘솔에서 `--builder docker`로 이미지를 빌드할 때도 동일한 명령이 실행됩니다.

## 대응 소스

```sh
go run ./cmd/sandboxer-image sources --out "$IMAGE_OUT" --limit 5
go run ./cmd/sandboxer-image sources --out "$IMAGE_OUT"
```

첫 번째 명령은 Debian 소스 버전 표본과 모든 상류 입력을 내려받아 검증하며, 두 번째 명령은 전체 대응 소스를 수집합니다. 출력 색인에는 필요한 모든 패키지와 해당 실행에서 검증된 버전이 기록되며, 전체 크기는 색인·메타데이터·파일시스템 오버헤드를 제외한 소스 본문 바이트의 합계입니다.

상류 입력에는 Linux, unkernel 커널 패치와 빌드 스크립트, BusyBox와 배포판 빌드 레시피, 베이스 이미지에서 물려받은 두 화면 보조 도구가 포함됩니다. 이미지를 배포할 때는 전체 대응 소스 묶음, 프로젝트 소스, 이미지 빌드 레시피를 함께 제공해야 합니다. 추가 pip·npm 패키지를 포함했다면 해당 패키지의 소스와 라이선스 고지도 함께 포함하시기 바랍니다.
