<p align="center"><a href="README.md">English</a> · <b>한국어</b></p>

# Sandboxer

Sandboxer는 브라우저 탭 안에서 Debian 데스크톱 환경을 실행하는 샌드박스입니다. 페이지가 unkernel을 부팅하고 Xorg와 일반 Chromium 창을 띄웁니다. 게스트 화면은 창 크기에 맞춰 최대 100만 화소까지 자동으로 확장되며, 화면을 클릭하면 포인터와 키보드 입력이 게스트로 전달됩니다.

한국어 등 조합 입력은 텍스트 형태로 전달되고, macOS에서는 `Cmd` 키가 `Ctrl` 키로 매핑됩니다. 텍스트 클립보드는 양방향 동기화를 지원하며, 파일 패널을 통해 게스트의 `Downloads` 폴더와 파일을 주고받을 수 있습니다. 이미지는 브라우저 저장소에 캐시되므로 재실행 시 다운로드량이 크게 줄어들며, `/home` 디렉터리의 파일은 사용자별로 암호화되어 이미지 업데이트 이후에도 유지됩니다. 상단 도구 모음에서 단축키, 클립보드 상태, 파일 패널, 전체 화면 전환을 사용할 수 있으며, 한국어 인터페이스는 `/ko` 경로에서 제공됩니다.

## 로컬 실행

**개발 전용 구성입니다.** Go 1.26, Node.js 24 및 npm이 필요합니다. 이미지 빌드에는 `curl`, `xz`, 그리고 Linux arm64 컨테이너와 바인드 마운트를 지원하는 Docker CLI 호환 컨테이너 엔진이 필요합니다.

저장소 루트에서 작업 트리 외부의 출력 디렉터리를 지정해 실행합니다. npm 의존성은 Git에서 제외되는 루트 `node_modules/`에 설치됩니다.

```sh
export IMAGE_OUT=../guest-output
npm ci
npm run build
go run ./cmd/sandboxer-image build --out "$IMAGE_OUT" --level 3
go run ./cmd/sandboxer dev --image-dir "$IMAGE_OUT" --listen 127.0.0.1:8080
```

WebAssembly JSPI와 공유 메모리를 지원하는 브라우저에서 `http://127.0.0.1:8080/`을 열어 확인하실 수 있습니다. 기존 이미지가 이미 있다면 프런트엔드 빌드 후 마지막 서버 실행 명령만 실행하면 됩니다. 서버는 `$IMAGE_OUT/web` 경로의 빌드 결과물도 읽을 수 있습니다. `Ctrl+C`로 서버를 중지하고 브라우저 탭을 닫으면 게스트 메모리가 해제됩니다.

웹 페이지와 SDK를 서버 바이너리에 내장하려면 `npm run build` 실행 후 아래 명령으로 빌드합니다.

```sh
go build -trimpath -tags bundled -o "$IMAGE_OUT/sandboxer" ./cmd/sandboxer
"$IMAGE_OUT/sandboxer" dev --image-dir "$IMAGE_OUT" --listen 127.0.0.1:8080
```

프런트엔드 개발 중에는 별도 터미널에서 `npm run build -- --watch`를 실행해 두시기 바랍니다. Go 서버가 갱신된 빌드 파일을 동일 출처와 엄격한 CSP 헤더와 함께 서빙하며, `--web-dir web/dist` 옵션으로 개발 빌드 경로를 명시할 수 있습니다.

## 운영

`sandboxer serve`는 운영(프로덕션) 모드입니다. Wisp 프록시와 게스트 DNS는 등록된 호스트가 서명한 JWT로 생성된 프록시 세션이 있을 때만 허용됩니다. TLS 종단 방식은 `--tls` 플래그로 선택할 수 있으며, 리버스 프록시 뒤에서 동작하는 `proxy`(기본값), Let's Encrypt 인증서를 직접 발급받는 `acme`, 사내 CA 인증서 파일을 사용하는 `files` 모드를 지원합니다. `deploy/` 디렉터리에 Dockerfile, Caddy·Traefik 연동용 및 단독 실행용 Compose 파일, nginx 설정 예시, systemd 유닛 파일이 포함되어 있습니다. 자세한 내용은 [운영 안내](docs/OPERATIONS.ko.md)를 참고해 주시기 바랍니다.

```sh
go run ./cmd/sandboxer serve --data-dir ../sandboxer-data --public-url https://sandbox.example.com
```

## 관리 콘솔

`--data-dir` 옵션을 지정하면 관리 콘솔이 활성화됩니다. 관리 콘솔은 별도 리스너 주소에서 동작하며 호스트, 소프트웨어 목록, 네트워크 설정, 관리자 계정, 감사 로그를 SQLite 데이터베이스에 저장합니다. 실행 전 `npm run build`를 먼저 완료해 주시기 바랍니다.

```sh
go run ./cmd/sandboxer dev --image-dir "$IMAGE_OUT" --data-dir ../sandboxer-data
```

실행 후 `http://127.0.0.1:8081/`에 접속합니다. 최초 실행 시 서버가 일회용 설정 코드를 `../sandboxer-data/setup-code` 파일에 생성하므로, 초기 화면에 해당 코드를 입력해 첫 관리자 계정을 생성하시면 됩니다. 콘솔에서 직접 이미지를 빌드하려면 `--builder docker` 옵션을 추가합니다. 관리 콘솔은 기본적으로 루프백 인터페이스에서만 수신하므로 원격 서버에서는 `ssh -L 8081:127.0.0.1:8081 user@server`로 포트를 포워딩한 뒤 로컬 브라우저에서 `http://127.0.0.1:8081/`로 접속하시기 바랍니다. 자세한 내용은 [관리 콘솔 안내](docs/ADMIN.ko.md)를 참고해 주시기 바랍니다.

## 호스트 애플리케이션 연동

호스트 애플리케이션은 로그인한 사용자마다 `https://<샌드박스>/#host=<id>` 주소를 새 창으로 열어 샌드박스를 실행하고, 각 사용자의 샌드박스에서 명령 실행·파일 조작·브라우저 제어를 수행할 수 있습니다. 사용자는 언제든 직접 제어권을 가져올 수 있으며, 사용자가 조작하는 동안 페이지는 AI 에이전트의 요청을 대기시켰다가 제어권이 반환되면 순서대로 처리합니다.

실행 흐름, 제어권 전환, 세션 재연결, 네트워크 grant 규격은 [호스트 프로토콜](protocol/HOST.ko.md)에 정의되어 있습니다. Node.js용 호스트 구현은 [SDK](sdk/README.ko.md)에서 제공하며, 전체 동작 예제는 [최소 호스트](examples/minimal-host/README.ko.md)에서 확인하실 수 있습니다. 게스트 이미지를 빌드해 두었다면 아래 명령 하나로 샌드박스 서버, 예제 호스트가 등록된 관리 콘솔, 예제 호스트를 한 번에 실행할 수 있습니다.

```sh
npm run dev -w examples/minimal-host -- --image-dir "$IMAGE_OUT"
```

## 네트워크

개발 모드의 리스너와 허용 `Host` 헤더는 IPv4 루프백 리터럴 주소로 제한되며, Wisp 연결은 샌드박스 페이지의 `Origin`이 정확히 일치해야 합니다. 게스트가 가상 게이트웨이에 DNS를 질의하면 워커가 동일 출처의 Go 서버에 해석을 요청하고, 서버는 설정된 재귀 리졸버에서 받은 모든 A/AAAA 레코드를 검증한 뒤 IPv4 주소를 반환합니다. Wisp 핸들러는 TCP 연결 직전에 목적지 IP를 다시 한번 검증합니다.

게스트 Chromium은 DNS-over-HTTPS와 QUIC를 비활성화하고 게스트 리졸버를 사용합니다. 사설망·매핑·NAT·메타데이터·로컬 인터페이스 주소는 모두 차단되며, TCP 80·443 포트만 허용되고 UDP는 차단됩니다. 개발 서버는 별도 세션 없이 동작하지만, `sandboxer serve`는 서명된 프록시 세션이 있을 때만 Wisp와 게스트 DNS를 허용합니다(페이지는 호스트가 발급한 grant로 세션을 엽니다. [호스트 프로토콜](protocol/HOST.ko.md#프록시-grant) 참고). 업스트림 프록시가 설정되어 있으면 서버가 직접 `CONNECT` 터널을 연결합니다. 자세한 내용은 [운영 안내](docs/OPERATIONS.ko.md)를 참고해 주시기 바랍니다.

## 검사

```sh
gofmt -l cmd internal web
go vet ./...
go test ./...
npm ci
npm run check
npm run build
npm run test:admin
npm run test:host
govulncheck ./...
npm audit --omit=dev
SANDBOXER_SQUID_TEST=1 go test ./internal/proxy -run Squid -v
go run ./cmd/sandboxer-image verify --out "$IMAGE_OUT"
node image/test/boot.ts "$IMAGE_OUT/sandboxer-guest-0.1.0-dev.erofs"
SANDBOXER_IMAGE="$IMAGE_OUT/sandboxer-guest-0.1.0-dev.erofs" node --test image/test/agent.test.ts
go run ./cmd/sandboxer-image sources --out "$IMAGE_OUT" --limit 5
```

- **단위 및 게스트 에이전트 테스트**: `npm run test:unit`은 키 변환, 캐시 범위, 게스트 에이전트 프레임·클라이언트, 요청 보류, 실행 프래그먼트 파싱, SDK 테스트를 실행합니다. `image/test/agent.test.ts`는 이미지를 직접 부팅해 게스트 에이전트의 명령·파일·브라우저 동작과 `agent` 계정 기준의 권한 분리 검사를 수행합니다([이미지 레시피](image/README.ko.md) 참고).
- **브라우저 E2E 테스트 (`npm run test:e2e`)**: 서버 표준 오류를 파일로 저장하도록 띄운 뒤 `SERVER_LOG`(이미지 캐시 테스트에서 전송 바이트 집계), `CHROMIUM_EXECUTABLE`(Chromium 실행 파일 경로), `CAPTURE_DIR`(외부 스크린샷 저장 경로), `TEST_OUTPUT_DIR`(결과 및 임시 프로필 저장용 외부 디렉터리)를 지정합니다. 창 크기는 `TEST_VIEWPORT=1200x844` 형식으로 지정할 수 있으며, 다른 포트를 사용할 경우 `SANDBOXER_ORIGIN`을 설정합니다. 테스트는 매 실행마다 새 헤드리스 프로필을 생성하고 종료 시 삭제하며, 로컬 URL 및 `https://example.com` 접속, 클릭 지연 중앙값 측정, 한글 조합·양방향 클립보드, 파일 업로드/다운로드 해시 검증, 이미지 캐시(재시작 시 10 MB 이하 수신·변조 청크 재수신·구 이미지 정리), CJK·이모지 렌더링 및 Chromium 정책을 검증합니다.
- **저장소 테스트 (`storage.spec.ts`)**: 디버그 포트 `18150`(`STORAGE_DEBUG_PORT`로 변경 가능)으로 브라우저를 띄워 동일 프로필 재실행, 강제 종료, IndexedDB 검증, 암호화·잘못된 키·변조 블록 처리, 다중 사용자 격리, 초기화, 용량·동기화·로그인 유지 옵션을 확인합니다. 이미지 업데이트 테스트에는 이미지 ID가 다른 두 빌드가 필요하며, `SANDBOXER_IMAGE_DIR`과 `SANDBOXER_IMAGE_DIR_B`를 지정하면 자체 서버를 띄워 `/home` 유지·시스템 레이어 초기화·호스트 패키지 재설치를 검증합니다(미지정 시 해당 테스트와 캡처 테스트는 건너뜁니다).
- **관리 콘솔 및 호스트 통합 테스트**: `npm run test:admin`은 포트 `18090~18099`(`SANDBOXER_ADMIN_PORT`, `SANDBOXER_E2E_SANDBOX_PORT`로 변경 가능)에서 관리 콘솔 E2E 테스트를 실행합니다. `npm run test:host`는 `SANDBOXER_IMAGE_DIR`, `CHROMIUM_EXECUTABLE`, `TEST_OUTPUT_DIR`만으로 샌드박스 서버(개발·운영 모드)와 최소 호스트를 자동 실행해 포트 `18120~18139`(`SANDBOXER_HOST_PORT_OFFSET`으로 이동 가능, 예: `20` 지정 시 `18140~18159`)에서 호스트 흐름을 검증합니다. 이 중 Docker가 필요한 TLS 테스트 2종(`tls-acme.spec.ts`의 Pebble ACME 테스트, `tls-proxy.spec.ts`의 Caddy 프록시 테스트)은 테스트용 CA 검증을 위해 Chromium에 `--ignore-certificate-errors-spki-list` 플래그를 사용하며 Docker가 없으면 건너뜁니다. `storage.spec.ts`는 호스트의 다중 사용자 격리, 디스크 키 도출, 패키지·로그인 유지 설정 전달을 검증하며, `npm run capture:host`는 상단 바 및 호스트 화면을 `CAPTURE_DIR`에 캡처합니다.
- **업스트림 프록시(Squid) 테스트**: `sbx-m6-*` Docker 컨테이너를 띄워 외부 사이트에 접속하므로 `SANDBOXER_SQUID_TEST=1`을 설정한 경우에만 실행됩니다. `SANDBOXER_SQUID_TEST=1 SANDBOXER_IMAGE_DIR="$IMAGE_OUT" npm run test:e2e -- squid.spec.ts`로 게스트 Chromium에서도 동일한 검증을 반복할 수 있습니다.

Go 명령 3종은 `cmd/`, 프런트엔드는 `web/`, 호스트 프로토콜과 스키마는 `protocol/`, 참고 SDK는 `sdk/`, 예제 호스트는 `examples/minimal-host/`에 위치합니다. 상세 내용은 [이미지 빌드](image/README.ko.md), [화면 실행](web/README.ko.md), [관리 콘솔](docs/ADMIN.ko.md), [운영 안내](docs/OPERATIONS.ko.md), [설계](docs/PLAN.ko.md)를 참고해 주시기 바랍니다.
