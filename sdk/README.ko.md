<p align="center"><a href="README.md">English</a> · <b>한국어</b></p>

# SDK

`@sandboxer/sdk`는 Node.js 서버용 참고 호스트 라이브러리입니다. 샌드박스 페이지의 인증 리디렉션에 응답하고, WebSocket 연결을 관리하며, 불투명한 `subject`와 디스크 키를 도출하고, 프록시 grant에 서명해 사용자의 샌드박스에서 명령·파일·브라우저 작업을 수행할 수 있는 `Session` 객체를 제공합니다. 이 패키지는 [호스트 프로토콜](../protocol/HOST.ko.md)의 참고 구현이며, 다른 언어의 호스트 서버에서는 해당 프로토콜 문서를 직접 구현해 연동할 수 있습니다.

패키지는 TypeScript 소스를 그대로 배포하므로(`exports: ./src/index.ts`) 타입 스트리핑을 지원하는 Node.js 24 이상이 필요합니다. 런타임 의존성은 [`ws`](https://github.com/websockets/ws) 하나뿐입니다. 완성된 연동 예제는 [최소 호스트](../examples/minimal-host/README.ko.md)를 참고해 주시기 바랍니다.

## 설정

먼저 [관리 콘솔](../docs/ADMIN.ko.md)에 호스트를 등록합니다. 호스트 ID, 샌드박스 페이지를 여는 정확한 출처(Origin), **인증 URL**(authorize 경로), **WebSocket URL**(연결 경로), 그리고 서명 키의 공개 키를 입력합니다.

```ts
import { readFileSync } from 'node:fs';
import { createServer } from 'node:http';
import { AuthorizeError, createHost } from '@sandboxer/sdk';

const host = createHost({
  hostId: 'docs-site',                                  // 콘솔에 등록한 호스트 ID
  sandboxOrigins: ['https://sandbox.example.com'],      // 사용자가 샌드박스를 여는 출처
  subjectSecret: process.env.SUBJECT_SECRET!,           // 32바이트 이상. subject 도출용 비밀값
  diskKeySecret: process.env.DISK_KEY_SECRET!,          // 32바이트 이상. 디스크 키 도출용 비밀값
  signing: { kid: 'docs-2026', privateKey: readFileSync('signing-key.pem') }, // Ed25519 또는 P-256
});

const server = createServer(app);                       // 호스트 HTTP 서버
host.attach(server, { path: '/sandbox/ws' });           // WebSocket 경로

// 인증 URL: GET /sandbox/authorize?state=…&redirect=…
function authorize(request, response) {
  const user = signedInUser(request);                   // 호스트 자체 로그인 확인
  if (!user) return redirectToSignIn(response);
  try {
    const location = host.authorize({
      user: { id: user.id, displayName: user.name },    // id는 호스트 서버 밖으로 노출되지 않음
      state: request.query.state,
      redirect: request.query.redirect,
    });
    response.writeHead(302, { Location: location }).end();
  } catch (error) {
    if (error instanceof AuthorizeError) return response.writeHead(400).end();
    throw error;
  }
}
```

호스트 화면에서 `window.open('https://sandbox.example.com/#host=docs-site', '_blank')`로 샌드박스를 열면 페이지가 부팅된 뒤 호스트에 세션이 전달됩니다.

```ts
host.on('session', (session) => {
  session.on('ready', async () => {
    const out = await session.exec({ shell: 'uname -a' });
    console.log(out.stdout.toString());
  });
});

// 또는 호스트의 요청 핸들러 안에서 직접 조회:
const session = host.sessionForUser(user.id);
await session?.whenReady({ timeoutSeconds: 120 });
await session?.files.write('/home/agent/notes.txt', 'hello');
const shot = await session?.browser.screenshot();       // { data: Buffer, width, height }
```

## `createHost(options)`

| 옵션 | 설명 |
| --- | --- |
| `hostId` | 관리 콘솔에 등록한 호스트 ID입니다(소문자, 숫자, 하이픈). |
| `sandboxOrigins` | 샌드박스 페이지의 허용 출처 목록입니다. WebSocket의 `Origin`과 authorize 요청의 `redirect`가 이 목록과 정확히 일치해야 합니다. |
| `subjectSecret`, `diskKeySecret` | 32바이트 이상의 비밀값입니다. `subjectSecret`을 변경하면 모든 사용자의 `subject`가 바뀌며, `diskKeySecret`을 분실하면 해당 키로 암호화된 디스크를 복호화할 수 없습니다. 두 값에는 서로 다른 비밀값을 사용하시기 바랍니다. |
| `signing` | Ed25519 또는 P-256 형식의 `{ kid, privateKey }`(PEM 문자열 또는 Node 키 객체)입니다. 관리 콘솔에도 동일한 `kid`로 공개 키를 등록해야 합니다. |
| `proxyAudience` | 서버의 `--proxy-id` 값입니다. 기본값은 첫 번째 샌드박스 출처의 호스트 이름입니다. |
| `codeTtlSeconds`(60), `proxyGrantTtlSeconds`(300), `resumeGraceSeconds`(120), `pingIntervalSeconds`(20) | 각종 수명 및 주기 설정(초 단위)입니다. |
| `settings(user)` | 사용자별 [설정](../protocol/HOST.ko.md#설정)을 반환합니다(예: `{ packages: { pip: ['pandas'] }, keepLogins: true, syncIntervalSeconds: 10 }`). 범위를 벗어난 값이 포함되면 `welcome` 메시지가 무효로 처리되어 세션이 거절됩니다. AI 에이전트는 이 설정을 변경할 수 없습니다. |
| `log(level, message, fields)` | 기본 `console` 로거를 대체합니다. 로그에는 사유만 기록되며 code나 토큰 같은 비밀값은 포함되지 않습니다. |

`host.authorize({ user, state, redirect })`는 사용자를 샌드박스로 돌려보낼 리디렉션 주소(302)를 반환하며, 유효하지 않은 요청에는 `AuthorizeError`(`invalid_state`, `invalid_redirect`)를 발생시킵니다. `host.attach(server, { path })`로 WebSocket 업그레이드를 처리할 수 있으며, 자체 라우터를 사용하는 경우 `host.handleUpgrade`를 호출합니다. 그 외 `host.sessions()`, `host.sessionForUser(id)`, `host.on('session', …)`, `host.close()` 메서드를 제공합니다.

## `Session`

| 멤버 | 설명 |
| --- | --- |
| `id`, `subject`, `user`, `settings`, `createdAt` | 세션 식별 정보입니다. `subject`는 불투명한 식별자이며 `user`는 `authorize`에 전달한 사용자 정보입니다. |
| `whenReady({ timeoutSeconds?, signal? })` | 게스트가 요청을 처리할 수 있는 상태가 되면 완료됩니다. |
| `exec(args, { onStdout?, onStderr?, signal?, waitSeconds? })` | `{ argv }` 또는 `{ shell }` 명령을 `agent` 계정으로 실행하고 `{ exitCode, stdout, stderr, … }` 결과를 반환합니다. |
| `files.read`, `write`, `list`, `stat`, `mkdir`, `remove`, `rename` | 파일 조작 메서드입니다. `write`는 4 MiB를 초과하는 본문을 자동으로 분할해 기록합니다. |
| `browser.tabs`, `newTab`, `closeTab`, `activateTab`, `navigate`, `back`, `forward`, `reload`, `screenshot`, `read`, `click`, `type`, `fill`, `key`, `scroll` | 브라우저 제어 메서드입니다. `read`는 텍스트와 조작 가능한 요소를 `ref`와 함께 반환하며 `click`과 `fill`에 해당 `ref`를 전달할 수 있습니다. |
| `request(op, args, options)` | 전용 도우미 메서드가 없는 프로토콜 동작을 직접 호출합니다. |
| `control`, `visibility`, `connected`, `isReady`, `isClosed` | 현재 세션 상태입니다. 제어 주체(`user` 또는 `agent`)와 창 가시성(`visible`, `hidden`, `frozen`)을 확인할 수 있습니다. |
| `waitForAgentControl({ timeoutSeconds? })` | 사용자가 제어권을 반환할 때까지 대기합니다. 일반 요청은 직접 기다릴 필요 없이 페이지가 대기시켰다가 제어권 반환 후 순서대로 실행하며, 최대 대기 시간은 `waitSeconds`로 제한할 수 있습니다. |
| `proxyGrants` | `false`로 설정하면 네트워크 접근 연장을 중단합니다. 마지막 grant가 만료되는 시점에 게스트의 네트워크 접근이 종료됩니다. |
| `close(reason?)` | 세션을 종료합니다. 페이지는 게스트를 중지하고 세션 종료 화면을 표시합니다. |
| 이벤트 | `ready`, `state`, `control`, `connected`, `disconnected`, `closed`(`{ reason, by }`) 이벤트를 발생시킵니다. |

요청 실패 시 `SandboxError`로 거절되며, `code`에는 프로토콜에 정의된 [오류 코드](../protocol/HOST.ko.md#요청)가 담깁니다. 연결이 끊어질 때 진행 중이던 요청은 `connection_lost` 오류로 종료되므로 필요에 따라 재시도하시면 됩니다. 같은 사용자가 샌드박스를 새로 열면 기존 세션은 `superseded` 사유로 종료됩니다.

## SDK가 호스트에 숨기는 것

`subject`는 `subjectSecret`으로 사용자 ID를 HMAC 처리한 값이며, 디스크 키는 `diskKeySecret`에서 `(호스트, subject)` 조합마다 HKDF로 도출됩니다. 두 값 모두 원본 사용자 ID나 이메일을 포함하지 않습니다. 인증 `code`는 1회용이며 유효 기간이 1분이고, `resume` 토큰 역시 1회용으로 재연결마다 새로 회전됩니다. 이러한 값들과 프록시 grant는 SDK 로그에 절대 기록되지 않습니다. 상세 도출 공식은 [프로토콜](../protocol/HOST.ko.md#subject-diskkey-sid-도출)을 참고해 주시기 바랍니다.

## 검사

`npm run test:unit`으로 SDK 단위 테스트(`sdk/test/`)를 실행할 수 있습니다. 키 도출, grant 서명·검증, `code` 및 `resume` 규칙, 요청 처리·취소, 제어권·가시성 보고, 동일 사용자의 세션 교체, 프로토콜 스키마 일치 여부를 검증합니다. 패키지 타입 검사는 `npm run check`로 실행합니다.
