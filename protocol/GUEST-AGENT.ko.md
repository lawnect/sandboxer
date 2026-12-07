<p align="center"><a href="GUEST-AGENT.md">English</a> · <b>한국어</b></p>

# 게스트 에이전트 프로토콜 (내부, v1)

> **호스트 프로토콜이 아닙니다.** 호스트 애플리케이션과 샌드박스 페이지 사이의 공개 프로토콜(실행, 제어권, 프록시 세션)은 [`HOST.ko.md`](HOST.ko.md)를 참고해 주시기 바랍니다. 게스트 에이전트 프로토콜은 내부 전용으로, 샌드박스 페이지와 게스트 내부 데몬(`sandboxer-guest agent`)만 사용하며 두 구성 요소는 동일한 릴리스로 함께 배포됩니다. 프로토콜은 릴리스마다 변경될 수 있으며 변경 시 버전 번호가 올라갑니다. 페이지는 버전이 일치하지 않는 데몬을 거절합니다. 호스트 애플리케이션은 이 프로토콜을 직접 사용하지 않습니다.

기계가 읽을 수 있는 공식 스키마는 [`guest-agent.v1.schema.json`](guest-agent.v1.schema.json)입니다(JSON Schema 2020-12 형식이며 동작 표는 `x-ops` 아래에 있습니다). Go 테스트가 스키마와 데몬 구현 간의 버전 번호, 프레임 한도, 동작 목록, 오류 코드 일치 여부를 검증합니다.

## 전송 채널

페이지는 데몬을 `root` 권한으로 한 번 실행합니다(`vm.spawn("/opt/sandboxer/bin/sandboxer-guest", ["agent"], { pty: false, user: "root" })`). 데몬은 표준 입력(stdin)에서 프레임을 읽고 표준 출력(stdout)으로 프레임을 기록합니다. 표준 오류(stderr)로는 이벤트마다 한 줄씩 로그를 출력하며, 페이지는 이를 요약해 브라우저 콘솔에 표시하고 데몬이 종료될 때 마지막 로그 줄을 보관합니다.

전송 채널로 vsock 대신 콘솔 파이프를 선택했습니다. 호스트 측 vsock 수신기에는 AI가 실행한 명령을 포함해 게스트 내부의 어떤 프로세스든 연결할 수 있기 때문입니다. 반면 `vm.spawn` 프로세스의 파이프는 페이지가 실행한 데몬 프로세스만 보유하므로, `root` 외의 게스트 계정은 데몬 채널에 접근할 경로가 없습니다. 데몬은 게스트 안에서 어떠한 TCP 소켓이나 유닉스 도메인 소켓도 열지 않습니다.

시작 순서는 다음과 같습니다. 페이지는 데몬을 실행하기 전에 `vm.exec`으로 `root` 명령 두 개를 한 번씩 먼저 실행합니다. 데이터 디스크를 `/home`에 마운트하는 `sandboxer-guest storage open`과, 호스트가 패키지를 지정한 경우 실행하는 `sandboxer-guest packages install`입니다. 이 두 단계가 끝난 뒤에야 데몬을 실행하고 `session.start`를 요청합니다. 두 명령을 일부러 데몬 동작에 포함하지 않은 이유는, `hello`에 선언된 동작 목록이 페이지(및 페이지가 중계하는 모든 요청)가 호출할 수 있는 전부이므로 디스크와 패키지 관리를 그 밖에 두면 어떤 에이전트 요청도 패키지 목록이나 홈 디스크 구성을 변경할 수 없기 때문입니다. 두 초기화 명령은 AI에게 제어권을 넘기기 전에 완료됩니다.

데몬이 종료되면(충돌, 강제 종료, 프로토콜 오류 등) 진행 중이던 모든 요청은 로컬 오류 `exited`로 실패하며 자동으로 재전송되지 않습니다. 페이지는 새 데몬을 띄워 `session.start`를 다시 요청합니다. 디스플레이 서버가 아직 실행 중이면 그대로 유지하고 브라우저는 새로 시작합니다(Chromium은 DevTools 파이프가 끊기면 종료되므로 기존 탭은 사라집니다). 새 데몬은 이전 데몬이 남긴 `agent` 계정의 잔여 명령을 정리합니다. 페이지는 1분 안에 일곱 번째 데몬을 시작하지 않으며 실패 사유를 사용자에게 알립니다.

## 프레임 형식

각 프레임은 4바이트 빅엔디언 길이 접두사 뒤에 그 길이만큼의 UTF-8 JSON 객체 하나가 이어지는 구조입니다. 길이는 1바이트 이상 4,194,304바이트 이하여야 합니다. 길이가 0이거나 상한을 초과하는 프레임은 연결을 종료하며, 유효한 JSON이 아닌 프레임은 폐기하고 로그에 남깁니다. 바이너리 데이터는 원본 48 KiB(49,152바이트) 이하의 청크로 나누어 base64로 전송합니다.

| 방향 | `t` | 필드 | 설명 |
| --- | --- | --- | --- |
| 데몬 → 페이지 | `hello` | `version`, `agent`, `ops`, `limits` | 첫 프레임입니다. 페이지가 `version`을 검증합니다. |
| 페이지 → 데몬 | `req` | `id`, `op`, `args` | 동작 실행을 시작합니다. `id`는 새로운 양의 정수입니다. |
| 페이지 → 데몬 | `in` | `id`, `data` 또는 `eof` | 요청의 입력 스트림 청크 하나를 보냅니다. |
| 페이지 → 데몬 | `cancel` | `id` | 진행 중인 요청을 취소합니다. 취소된 요청도 `res` 프레임으로 마무리됩니다. |
| 데몬 → 페이지 | `evt` | `id`, `name`, `data` | 진행 이벤트(`started`, `stdout`, `stderr`, `data`, `credit`, `ready`)를 전달합니다. |
| 데몬 → 페이지 | `res` | `id`, `ok`, `result` 또는 `error` | 요청을 정확히 한 번 완료합니다. |

여러 요청은 동시에 실행되며 프레임은 서로 섞여 오갈 수 있습니다. 알 수 없는 프레임 종류는 폐기하고 로그에 기록합니다. `args`에 정의되지 않은 필드가 포함되면 오타로 인해 동작이 조용히 달라지는 일을 막기 위해 `bad_request`로 거절합니다.

### 흐름 제어

출력 데이터는 `evt` 프레임으로 전달되며 페이지가 콘솔 스트림을 읽는 속도에 맞춰 배압이 적용됩니다. 입력 스트림은 크레딧 기반으로 제어합니다. 입력 스트림을 받는 동작에서는 데몬이 먼저 `credit`(`inputWindow`, 262,144바이트) 이벤트를 보내며, 페이지는 부여된 크레딧 한도 안에서만 `in` 프레임을 전송합니다. 데몬은 데이터를 소비한 만큼 `credit`을 보충합니다. 크레딧을 초과해 전송된 입력은 `protocol` 오류로 요청을 종료합니다. 이 방식은 수 MB 파일 업로드 요청이 콘솔 채널을 점유해 클릭 같은 작은 요청이 밀리는 현상을 방지합니다.

## 실행 계정

| 계정 | 이 계정으로 실행되는 작업 |
| --- | --- |
| `root` | 데몬 본체이며 시작과 정리 작업에만 사용합니다(디스플레이 서버 시작, 이전 데몬이 남긴 프로세스 정리, 자식 프로세스 수거). |
| `agent` | 모든 `exec.start` 명령과 `files.*` 동작을 실행합니다. 명령은 이 계정의 UID·GID로 실행되며 보조 그룹이 없고, 새 프로세스 그룹과 정제된 환경 변수(`HOME`, `USER`, `LOGNAME`, `SHELL`, `PATH`, `LANG`, `TERM` 및 요청의 `env`)만 받습니다. 파일 작업은 동일한 자격으로 실행되는 보조 프로세스(`sandboxer-guest fs-helper`)가 담당하며, 이 프로세스는 `root` 권한으로 실행되면 즉시 거절합니다. 모든 접근 권한은 커널이 직접 판정합니다. |
| `browser` | Chromium, `downloads.*`, `input.paste`, `clipboard.read`를 실행합니다. 디스플레이 서버의 인증 파일과 `~/Downloads` 디렉터리가 이 계정 소유이기 때문입니다. |

데몬은 `agent`나 `browser` 요청을 `root` 권한으로 대체 실행하지 않습니다. 비특권 자격을 구성할 수 없는 계정이라면 `root`로 폴백하지 않고 해당 동작을 실패 처리합니다.

## 동작

`args`는 JSON 객체이며 정의되지 않은 필드는 거절됩니다. 반환 결과 역시 JSON 객체이며 필드 순서는 의미를 갖지 않습니다.

| 동작 | 인자 | 결과 및 이벤트 |
| --- | --- | --- |
| `session.start` | `url?`, `keepLogins?` | 디스플레이 서버와 브라우저가 아직 실행 중이지 않으면 시작합니다. `{display, browser, browserPid}`를 반환하며 상태 값은 `started` 또는 `running`입니다. `keepLogins`(기본값 `false`)는 Chromium 프로필 위치를 결정합니다. `false`이면 `/run` 메모리에 두어 세션 종료 시 삭제하고, `true`이면 데이터 디스크(`/home`)의 `browser` 계정 홈에 두어 재시작 후에도 사이트 로그인을 유지합니다. 요청에는 경로를 직접 실을 수 없으며 두 경로는 데몬 내부에 고정되어 있습니다. 디렉터리는 페이지가 앞서 호출한 `sandboxer-guest storage open --keep-logins`가 생성합니다. 디렉터리가 없거나, 디렉터리가 아니거나(심볼릭 링크 포함), `browser` 계정 소유가 아니면 요청은 `not_found` 또는 `io_error`로 실패하고 브라우저를 띄우지 않습니다. 이미 실행 중인 브라우저는 기존 프로필을 그대로 유지합니다. |
| `session.status` | | `{display, browser, browserPid?}`를 반환합니다. |
| `exec.start` | `argv` 또는 `shell`, `cwd?`, `env?`, `input?`, `inputBase64?`, `stdin?: "pipe"`, `timeoutSeconds?`, `maxOutputBytes?` | 이벤트 `started{pid}`, `stdout{data}`, `stderr{data}`, `credit`을 전송하고, 결과 `{pid, exitCode, signal, timedOut, truncated, killed, durationMs, stdoutBytes, stderrBytes}`를 반환합니다. `shell`은 `/bin/sh -c`로 실행됩니다. 시간 초과나 강제 종료 시 프로세스 그룹 전체를 `SIGKILL`로 종료합니다. 출력 상한을 초과한 데이터는 폐기하고 `truncated`를 `true`로 설정하되 명령은 끝까지 실행합니다. 동시 실행 한도는 8개입니다(초과 시 `busy`). |
| `exec.kill` | `target`, `signal?` | `target`은 `exec.start`의 요청 ID입니다. `{signaled}`를 반환하며, 이미 종료된 프로세스이면 `false`입니다. |
| `files.read` | `path`, `offset?`, `length?` | `data` 이벤트로 내용을 전송하고 `{size, bytes, eof}`를 반환합니다. |
| `files.write` | `path`, `mode?`, `disposition?: overwrite\|create\|append`, `parents?` | 입력 스트림을 파일 본문으로 기록하고 `{bytes, size}`를 반환합니다. |
| `files.list`, `files.stat`, `files.mkdir`, `files.remove`, `files.rename` | `path`(및 `limit`, `follow`, `mode`, `parents`, `recursive`, `from`, `to`, `overwrite`) | 각 항목은 `{name, type, size, mode, modified, target?}` 형식입니다. |
| `downloads.list`, `downloads.put`, `downloads.get` | `name`, `size` | `browser` 계정의 `~/Downloads`를 다룹니다. 같은 이름의 파일이 있으면 번호를 붙여 저장합니다. 허용되지 않는 이름은 `invalid_path`, 용량 한도(업로드 상한 또는 64 MiB 여유 공간 예약)를 초과하면 `too_large`로 실패합니다. 존재하지 않는 파일에 대한 `downloads.get`은 `not_found`로 실패합니다. |
| `input.paste` | | 입력 스트림으로 텍스트를 받습니다. 게스트가 직접 X11 클립보드 소유자가 된 뒤 `ready` 이벤트를 한 번 보내고, 페이지가 게스트 키보드로 `Ctrl+V`를 전송합니다. 대상 앱의 요청을 직접 처리하므로 형식 질의에는 지원 형식 목록으로 답하고, 텍스트 형식(`UTF8_STRING`, `text/plain;charset=utf-8`, `text/plain`, `TEXT`, `STRING`) 요청에는 텍스트를 전달합니다(큰 텍스트는 INCR 청크로 분할 전송). 그 밖의 형식은 거절합니다. 텍스트 전달 후 마지막 요청(형식 질의 포함)으로부터 일정 유휴 시간(기본 0.3초, 텍스트가 한 번만 읽혔으면 1.5초 — 일부 입력창은 텍스트를 두 번 읽으므로 한 번만 읽힌 상태는 잠시 대기 중인 것일 수 있습니다)이 지나면 완료되고, 사용자가 원래 복사해 두었던 클립보드 내용을 복원합니다. 완료 전에는 클립보드 소유권을 해제한 뒤 X 서버가 이미 전달한 요청에 모두 응답합니다(Chromium 156 등 일부 앱은 각 응답을 타임아웃 없이 기다리므로 응답 없이 유실된 요청 하나가 이후 클립보드 읽기까지 막을 수 있기 때문입니다). 앱이 형식만 질의하고 텍스트를 요청하지 않으면 완료되지 않으며, 페이지가 키를 다시 누르지도 않습니다. 기한(기본 5초에 1 MiB당 1초 추가) 안에 텍스트 요청이 없으면 요청된 형식 목록과 대기 시간을 담은 `io_error`로 실패하며, 이때 이전 클립보드는 복원하지 않습니다. 동일한 형식 목록이 게스트 로그에도 기록됩니다. |
| `clipboard.read` | | `data` 이벤트로 게스트 클립보드의 텍스트를 반환합니다. |
| `browser.tabs.list`, `.new`, `.close`, `.activate` | `url?`, `tab` | 탭 객체는 `{id, url, title, active}` 형식입니다. `close`는 탭이 완전히 사라질 때까지 기다린 뒤 `{closed}`를 반환합니다. |
| `browser.navigate`, `.back`, `.forward`, `.reload` | `url`, `tab?`, `waitUntil?`, `timeoutSeconds?` | 메인 프레임의 수명 주기 이벤트를 기다린 뒤(기본 `load`, 30초) `{tab, url, title, loaded}`를 반환합니다. |
| `browser.screenshot` | `tab?`, `clip?` | `data` 이벤트로 PNG 바이트를 전송하고 `{format: "png", bytes, width, height}`를 반환합니다. |
| `browser.read` | `tab?`, `maxNodes?` | 접근성 트리에서 화면에 보이는 텍스트·링크·버튼·입력창을 문서 순서대로 추출해 `ref`(`e<번호>`)와 함께 반환합니다. 페이지 내부에서 스크립트를 실행하지 않습니다. |
| `browser.click` | `ref` 또는 `x`, `y`, `button?`, `clickCount?` | 요소를 화면 안으로 스크롤한 뒤 중앙 좌표를 클릭합니다. |
| `browser.type`, `browser.fill` | `text`, `ref` | `type`은 입력 이벤트로 문자를 전송합니다(한글·이모지 포함 모든 유니코드 문자 지원). `fill`은 기존 내용을 전체 선택한 뒤 새 텍스트로 교체합니다. |
| `browser.key` | `key` | `Enter`, `ArrowDown`, `Control+A`, `Control+Shift+Z`, `Shift++` 등의 키 조합을 전송합니다. |
| `browser.scroll` | `ref` 또는 `deltaX`, `deltaY` | 지정한 요소로 스크롤하거나 주어진 오프셋만큼 화면을 스크롤합니다. |

특정 탭을 대상으로 하는 동작은 입력과 스크린샷이 실제로 보이는 페이지에 적용되도록 먼저 해당 탭을 전면으로 활성화합니다.

## 브라우저 보안

Chromium은 `--remote-debugging-pipe` 옵션으로 실행됩니다. 파이프의 양 끝은 자식 프로세스의 파일 디스크립터 3번·4번으로 전달되어 데몬만 단독으로 보유하며, `--remote-debugging-port`는 사용하지 않습니다. 데몬은 DevTools 메시지를 그대로 중계하지 않고, 미리 정해진 메서드만 파이프에 기록하기 전에 개별 검사합니다.

- 허용된 메서드는 `Browser.getVersion`(시작 핸드셰이크), `Target`(목록, 연결, 생성, 닫기, 활성화), `Page`(이동, 기록, 스크린샷, 수명 주기 이벤트, 레이아웃), `Accessibility.getFullAXTree`, `DOM`(포커스, 스크롤, 콘텐츠 영역), `Input`, 그리고 전면 탭 판별용으로 고정된 `Runtime.evaluate`(`document.visibilityState`) 하나뿐입니다.
- `Network`, `Storage`, `DOMStorage`, `IndexedDB`, `CacheStorage`, `Fetch`, `Debugger`, `Security`, `Extensions`, `Browser.*` 설정 메서드 및 모든 쿠키 관련 메서드를 비롯한 그 밖의 모든 메서드는 거절합니다. 위 고정 표현식 외의 `Runtime.evaluate` 호출도 모두 거절합니다.
- 페이지 이동과 새 탭 열기는 `http`, `https`, `about:blank` 및 내장 정적 페이지(`/opt/sandboxer/share/`) 아래의 `file:` URL만 허용합니다. 그 외의 임의 로컬 `file:` 경로와 `javascript:`, `data:`, `chrome:`, `devtools:`, `view-source:`, `blob:` 스킴은 모두 거절합니다.
- 쿠키, 로컬 스토리지, 세션 스토리지, 페이지 스크립트를 읽는 동작은 제공하지 않습니다. `browser.read`는 페이지가 화면에 표시하는 내용만 반환합니다.

거절된 요청은 파이프에 아무것도 기록하지 않고 `not_allowed` 오류로 종료됩니다. `hello`의 동작 목록이 에이전트가 요청할 수 있는 전체 범위이며, 목록에 없는 동작 이름은 `unknown_op`로 거절됩니다.

## 오류 코드

`error` 객체는 `{code, message}` 형식입니다. `message`는 실제 원인을 담은 영문 문장으로, 파일 작업은 커널의 오류 메시지와 경로를, 브라우저 작업은 Chromium의 오류 메시지를 포함합니다.

| 코드 | 의미 |
| --- | --- |
| `bad_request` | 인자가 잘못되었거나 정의되지 않은 필드가 포함되었습니다. |
| `unknown_op` | 존재하지 않는 동작입니다. |
| `busy` | 동시 실행 상한에 도달했습니다. |
| `not_found`, `exists`, `is_directory`, `not_directory`, `invalid_path` | 파일 또는 탭 조회 오류입니다. `exists`는 비어 있지 않은 디렉터리에도 반환됩니다. |
| `permission_denied` | 커널이 해당 계정의 접근을 거절했습니다. |
| `too_large` | 읽기 크기·문자열 길이·줄 수 등의 한도를 초과했습니다. |
| `io_error` | 그 밖의 파일 시스템 또는 보조 프로세스 실패입니다. |
| `timeout`, `cancelled` | 작업 시간이 초과되었거나 취소되었습니다. |
| `protocol` | 크레딧을 초과한 입력 또는 잘못된 프레임 순서입니다. |
| `exec_failed` | 명령 프로세스를 시작하지 못했습니다. |
| `browser_unavailable`, `browser_error` | 브라우저가 실행 중이 아니거나 Chromium이 요청을 거절했습니다. |
| `not_allowed` | 허용 목록(메서드 또는 URL 스킴)에 의해 거절되었습니다. |
| `stale_ref`, `not_visible` | 요소 참조가 만료되었거나 요소의 화면 영역이 없습니다. |
| `internal` | 내부 버그입니다. 데몬이 스택 트레이스와 함께 로그에 기록합니다. |

`exited`는 데몬이 직접 보내는 오류가 아니며, 데몬이 중단되었을 때 진행 중이던 요청에 대해 페이지 측 클라이언트가 부여하는 오류 코드입니다.

## 로그

명령 실행 시 시작과 종료 정보(PID, 계정, 종료 코드, 신호, 소요 시간)를 기록합니다. 실패한 모든 요청은 ID, 동작 이름, 오류 코드와 메시지를 남깁니다(거절된 경로처럼 정상 오류 코드가 있는 실패는 경고 수준, 내부 오류와 패닉은 오류 수준). 데몬 시작, 디스플레이 서버와 브라우저의 시작·종료, 폐기된 프레임도 함께 기록합니다. 동일한 로그 줄이 표준 오류(stderr)와 `/run/sandboxer-agent/agent.log`(`root`만 읽기 가능)에 동시에 기록되며, 페이지는 이를 `Guest agent: …` 접두사가 붙은 같은 수준의 브라우저 콘솔 메시지로 출력합니다.
