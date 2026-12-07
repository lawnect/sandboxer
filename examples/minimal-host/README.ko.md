<p align="center"><a href="README.md">English</a> · <b>한국어</b></p>

# 최소 호스트

Sandboxer의 전체 연동 흐름을 확인할 수 있는 최소 예제 호스트 애플리케이션입니다. 사용자 화면에는 간편 로그인과 새 창으로 샌드박스를 여는 **샌드박스 시작** 버튼이 있습니다. 샌드박스가 실행 중이면 버튼 아래에 AI 사용 중, 직접 조작 중, 연결 끊김 중 현재 상태가 한 줄로 표시됩니다. AI 에이전트가 호스트 서버에서 명령·파일 목록·브라우저 동작을 실행하는 흐름을 테스트하는 **개발자 도구**는 `/developer` 경로에 분리되어 있으며 일반 사용자 화면에서는 링크하지 않습니다. 참고 [SDK](../../sdk/README.ko.md)와 [호스트 프로토콜](../../protocol/HOST.ko.md)을 사용하며, 예제 목적이므로 로그인 시 임의의 사용자 이름을 비밀번호 없이 입력할 수 있습니다.

## 실행

Node.js 24, Go 1.26 및 빌드된 게스트 이미지가 필요합니다([이미지 빌드](../../image/README.ko.md) 참고). 저장소 루트에서 `npm ci`를 실행한 뒤 아래 명령을 실행합니다.

```sh
npm run dev -w examples/minimal-host -- --image-dir "$IMAGE_OUT"
```

이 명령 하나로 샌드박스 페이지와 서버를 빌드하고, 관리 콘솔이 활성화된 개발 모드 샌드박스 서버를 띄운 뒤 콘솔에 예제 호스트(인증 URL, WebSocket URL, 신규 서명 키 포함)를 자동 등록하고 예제 호스트까지 함께 실행합니다. 실행이 완료되면 세 주소가 출력됩니다.

```text
Sandbox page   http://127.0.0.1:18120
Example host   http://127.0.0.1:18122   (open this, sign in with any name, choose Start sandbox)
Admin console  http://127.0.0.1:18121/admin/   (name admin, password …)
```

예제 호스트에 접속해 이름을 입력하고 **샌드박스 시작**(영어: **Start sandbox**)을 클릭합니다. 새 창에 Example Host의 샌드박스 사용 요청 확인창이 뜨면 **확인**을 누르고 상태가 **준비됨**(**Ready**)이 될 때까지 기다립니다. 이후 예제 호스트의 `/developer` 경로로 이동해 `uname -a` 실행, `/home/agent` 파일 목록 조회, 브라우저 URL 이동 및 스크린샷 촬영을 테스트해 보실 수 있습니다.

샌드박스 화면 내부를 클릭하면 상단 바에 사용자가 제어 중임이 표시되며, 개발자 도구에서 보낸 다음 요청은 **AI에게 돌려주기**(영어: **Give back to AI**)를 누를 때까지 대기합니다. 같은 이름으로 샌드박스를 다시 열면 기존 창이 세션을 인계받습니다. `Ctrl+C`를 누르면 모든 프로세스가 함께 종료됩니다.

| 옵션 | 설명 |
| --- | --- |
| `--image-dir` | 게스트 이미지 디렉터리 경로입니다(또는 `SANDBOXER_IMAGE_DIR` 환경 변수 사용). |
| `--mode dev\|serve` | `dev`(기본값)는 네트워크 세션이 필요 없는 개발 모드입니다. `serve`는 운영 모드로, 호스트가 서명한 grant로 생성된 프록시 세션을 통해 게스트가 부팅합니다. |
| `--port-base` | 사용할 포트 3개의 시작 번호입니다(샌드박스 페이지, 관리 콘솔, 예제 호스트 순, 기본값 `18120`). |
| `--rebuild` | `web/dist`가 이미 존재하더라도 프런트엔드를 강제로 다시 빌드합니다. |

관리 콘솔에서 자동 등록된 호스트 정보를 확인할 수 있으며, 인증 URL과 WebSocket URL은 각각 `/sandbox/authorize`와 `/sandbox/ws`입니다. 실제 운영 환경에서는 관리 콘솔에서 직접 호스트를 등록하시기 바랍니다([운영 안내](../../docs/OPERATIONS.ko.md#호스트-등록) 참고).

## 호스트만 실행

이미 실행 중인 샌드박스 서버에 예제 호스트만 연결하려면 아래처럼 환경 변수를 지정해 실행합니다.

```sh
SANDBOX_URL=https://sandbox.example.com HOST_ID=example-host \
SIGNING_KID=example-1 SIGNING_KEY_FILE=signing-key.pem \
SUBJECT_SECRET=… DISK_KEY_SECRET=… \
npm run host -w examples/minimal-host
```

관리 콘솔에는 호스트 ID, 예제 호스트 출처, `…/sandbox/authorize` 및 `…/sandbox/ws` 주소, 그리고 `signing-key.pem`에 대응하는 공개 키를 등록해 주시기 바랍니다.

## SDK 사용 구조

| 파일 | 역할 |
| --- | --- |
| `src/server.ts` | 호스트 서버 본체입니다. 로그인, `GET /sandbox/authorize`(`host.authorize` 호출), WebSocket(`host.attach`), 그리고 `session.exec`·`files.list`·`browser.navigate`·`browser.screenshot`을 호출하는 `/api/sandbox…` 엔드포인트를 제공합니다. 각 엔드포인트는 로그인한 본인 사용자의 샌드박스에만 접근합니다. |
| `web/` | 사용자 화면(`index.html`)과 개발자 도구(`developer.html`)입니다. 서버에서 전달된 문자열은 모두 일반 텍스트로만 렌더링됩니다. |
| `src/dev.ts` | 원커맨드 실행기입니다. 빌드, 서버 기동, 관리 콘솔 API를 통한 호스트 등록을 자동화합니다. |
| `src/cli.ts` | `dev` 및 `host` 하위 명령 진입점입니다. |

## 테스트

`web/test/host/`의 호스트 통합 E2E 테스트가 이 예제 호스트를 사용합니다. `npm run test:host`로 실행할 수 있습니다([로컬 명령](../../README.ko.md#검사) 참고).
