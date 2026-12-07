<p align="center"><a href="THIRD_PARTY_NOTICES.md">English</a> · <b>한국어</b></p>

# 제3자 라이선스 고지

| 구성 요소 | 라이선스 및 출처 |
| --- | --- |
| unkernel | SDK는 MIT 라이선스를 따릅니다. 번들 커널에 포함된 Linux와 BusyBox는 GPL-2.0입니다. 빌드 시 SDK 라이선스와 제3자 고지가 `/sdk/` 아래에 복사됩니다. 자세한 내용은 [고정 버전 상류 고지](https://github.com/pithings/unkernel/blob/df6d726/THIRD-PARTY.md)를 참고해 주시기 바랍니다. |
| Debian 및 Chromium | 게스트 이미지는 패키지별 라이선스 조건을 `/usr/share/doc/<package>/copyright`에 보존합니다. 매니페스트에서 대응 소스 버전을 확인하실 수 있습니다. |
| 웹 인터페이스 | Svelte, Vite, Tailwind CSS, shadcn-svelte, bits-ui, tw-animate-css, tailwind-variants, cn은 MIT 라이선스를 따릅니다. Fluent UI System Icons는 `@iconify-json/fluent`를 통해 [MIT](https://github.com/microsoft/fluentui-system-icons/blob/main/LICENSE) 라이선스로 배포됩니다. |
| Wisp 전송 | Go 스트림 핸들러는 [Wisp v1 패킷 형식](https://github.com/MercuryWorkshop/wisp-protocol/blob/v1/protocol.md)을 구현합니다. WebSocket 프레이밍에는 [gorilla/websocket](https://github.com/gorilla/websocket/blob/d67f41855da4/LICENSE), DNS 레코드 파싱에는 [miekg/dns](https://github.com/miekg/dns/blob/v1.1.72/LICENSE)를 사용하며, 두 의존성 모두 BSD 계열 라이선스를 따릅니다. |
| 관리 콘솔 | 콘솔 UI는 bits-ui, svelte-sonner, tw-animate-css, TanStack Table을 사용하며 모두 MIT 라이선스입니다. 서버는 SQLite의 Go 변환본인 [modernc.org/sqlite](https://gitlab.com/cznic/sqlite/-/blob/v1.64.0/LICENSE)(SQLite 원본은 퍼블릭 도메인)로 데이터를 저장하고, [golang.org/x/crypto](https://github.com/golang/crypto/blob/v0.60.0/LICENSE)의 Argon2id로 비밀번호를 해시합니다. OpenID Connect SSO와 HTTP/TLS 처리를 위해 [coreos/go-oidc](https://github.com/coreos/go-oidc/blob/v3.21.0/LICENSE)(Apache-2.0), [go-jose/go-jose](https://github.com/go-jose/go-jose/blob/v4.1.4/LICENSE)(Apache-2.0), [golang.org/x/oauth2](https://github.com/golang/oauth2/blob/v0.37.0/LICENSE)(BSD-3-Clause), [golang.org/x/net](https://github.com/golang/net/blob/v0.63.0/LICENSE)(BSD-3-Clause)를 사용합니다. `modernc.org/sqlite`와 `golang.org/x/crypto`도 BSD 계열 라이선스입니다. |
| 호스트 SDK 및 최소 호스트 | 참고 SDK와 예제 호스트의 런타임 의존성은 MIT 라이선스 WebSocket 라이브러리인 [ws](https://github.com/websockets/ws/blob/8.23.1/LICENSE) 하나뿐입니다. |
| 게스트 클립보드 | 게스트는 순수 Go X 클라이언트인 [jezek/xgb](https://github.com/jezek/xgb/blob/v1.3.1/LICENSE)를 통해 X 프로토콜로 클립보드를 직접 소유합니다. 특허 허락 조항이 포함된 BSD 3조항 라이선스를 따릅니다. |
| 브라우저 테스트 | Playwright는 Apache-2.0 라이선스를 따릅니다. |

배포하는 이미지와 정확히 대응하는 [소스 묶음](image/README.ko.md#대응-소스)을 수집해 프로젝트 리비전 및 빌드 레시피와 함께 제공해야 합니다. 게스트 이미지 내부의 `/usr/share/licenses/unkernel` 경로에도 상류 커널 고지가 보존됩니다.
