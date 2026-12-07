<p align="center"><b>English</b> · <a href="THIRD_PARTY_NOTICES.ko.md">한국어</a></p>

# Third-party notices

| Component | License and source |
| --- | --- |
| unkernel | The SDK uses MIT. Its bundled kernel contains Linux and BusyBox under GPL-2.0. The build copies the SDK license files and third-party notices under `/sdk/`. See the [pinned upstream notices](https://github.com/pithings/unkernel/blob/df6d726/THIRD-PARTY.md). |
| Debian and Chromium | The image retains package-specific terms under `/usr/share/doc/<package>/copyright`. The manifest identifies each corresponding source version. |
| Web interface | Svelte, Vite, Tailwind CSS, shadcn-svelte, bits-ui, tw-animate-css, tailwind-variants and cn use MIT. Fluent UI System Icons are distributed through `@iconify-json/fluent` under [MIT](https://github.com/microsoft/fluentui-system-icons/blob/main/LICENSE). |
| Wisp transport | The Go stream handler implements the [Wisp v1 wire format](https://github.com/MercuryWorkshop/wisp-protocol/blob/v1/protocol.md). WebSocket framing uses [gorilla/websocket](https://github.com/gorilla/websocket/blob/d67f41855da4/LICENSE). DNS record decoding uses [miekg/dns](https://github.com/miekg/dns/blob/v1.1.72/LICENSE). Both dependencies use BSD-style licenses. |
| Admin console | The console page adds bits-ui, svelte-sonner, tw-animate-css and TanStack Table under MIT. The server stores data with [modernc.org/sqlite](https://gitlab.com/cznic/sqlite/-/blob/v1.64.0/LICENSE), a Go translation of SQLite (the SQLite source is in the public domain), hashes passwords with argon2id from [golang.org/x/crypto](https://github.com/golang/crypto/blob/v0.60.0/LICENSE), and supports OpenID Connect SSO and HTTP/TLS utilities via [coreos/go-oidc](https://github.com/coreos/go-oidc/blob/v3.21.0/LICENSE) (Apache-2.0), [go-jose/go-jose](https://github.com/go-jose/go-jose/blob/v4.1.4/LICENSE) (Apache-2.0), [golang.org/x/oauth2](https://github.com/golang/oauth2/blob/v0.37.0/LICENSE) (BSD-3-Clause), and [golang.org/x/net](https://github.com/golang/net/blob/v0.63.0/LICENSE) (BSD-3-Clause). `modernc.org/sqlite` and `golang.org/x/crypto` also use BSD-style licenses. |
| Host SDK and minimal host | The only runtime dependency of the reference SDK and the example host is [ws](https://github.com/websockets/ws/blob/8.23.1/LICENSE), a WebSocket library under MIT. |
| Guest clipboard | The guest owns the X clipboard over the X protocol with [jezek/xgb](https://github.com/jezek/xgb/blob/v1.3.1/LICENSE), a pure Go X client. It uses a BSD 3-clause license with a patent grant. |
| Browser tests | Playwright uses Apache-2.0. |

Collect the [corresponding sources](image/README.md#corresponding-sources) for the exact image being distributed. Ship them alongside the project revision and recipe. The guest retains upstream kernel notices under `/usr/share/licenses/unkernel`.
