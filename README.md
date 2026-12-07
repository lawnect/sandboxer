<p align="center"><b>English</b> · <a href="README.ko.md">한국어</a></p>

# Sandboxer

Run a Debian desktop in a browser tab. The page boots unkernel, starts Xorg and opens a regular Chromium window. The guest screen fits the window, up to one million pixels. Click the screen to send pointer and keyboard input to the guest. Korean and other composed text arrives as text, Cmd works as Ctrl on macOS, the text clipboard works both ways, and the Files button moves files in and out of the guest Downloads folder. The page keeps the image in browser storage, so the next start downloads almost none of it. Files in `/home` stay in the browser, encrypted, per user and survive image updates. The toolbar buttons show the shortcuts, the clipboard state and the files, and expand the display. Open `/ko` for the Korean toolbar.

## Local start

**Development only.** Use Go 1.26, Node.js 24 and npm. Building an image also requires curl, xz and a container engine with the Docker CLI, Linux arm64 support and mount support.

From the repository root, choose an output directory outside the checkout. Keep the npm installation in the ignored root `node_modules/` directory.

```sh
export IMAGE_OUT=../guest-output
npm ci
npm run build
go run ./cmd/sandboxer-image build --out "$IMAGE_OUT" --level 3
go run ./cmd/sandboxer dev --image-dir "$IMAGE_OUT" --listen 127.0.0.1:8080
```

Open `http://127.0.0.1:8080/` in a browser with WebAssembly JSPI and shared memory. With an existing image, start at the last command after building the page. The server can also read a built page in `$IMAGE_OUT/web`. Stop the server with Ctrl+C and close the tab to release guest memory.

To carry the page and SDK in the server executable, run these commands after `npm run build`:

```sh
go build -trimpath -tags bundled -o "$IMAGE_OUT/sandboxer" ./cmd/sandboxer
"$IMAGE_OUT/sandboxer" dev --image-dir "$IMAGE_OUT" --listen 127.0.0.1:8080
```

During UI development, run `npm run build -- --watch` in another terminal. The Go server serves the rebuilt files on the same origin under the full CSP. Use `--web-dir web/dist` to select the live build explicitly.

## Production

`sandboxer serve` is the production mode: the Wisp proxy and guest DNS open only for a proxy session that a registered host opens with a signed JWT, and `--tls` chooses who ends TLS: a reverse proxy in front (`proxy`, the default), the server itself with a Let's Encrypt certificate (`acme`), or a certificate file from your own CA (`files`). `deploy/` holds a Dockerfile, Compose files for Caddy, Traefik and the server alone, an nginx example and a systemd unit. See the [operations guide](docs/OPERATIONS.md).

```sh
go run ./cmd/sandboxer serve --data-dir ../sandboxer-data --public-url https://sandbox.example.com
```

## Admin console

Add `--data-dir` to turn on the admin console. It listens on its own address and keeps hosts, software lists, network settings, administrators and an audit log in SQLite. Run `npm run build` first.

```sh
go run ./cmd/sandboxer dev --image-dir "$IMAGE_OUT" --data-dir ../sandboxer-data
```

Open `http://127.0.0.1:8081/`. The server writes a one-time setup code to `../sandboxer-data/setup-code`. Paste it on the first screen to create the first administrator. To build images from the console, add `--builder docker`. The console listens on loopback only; from another machine, forward its port with `ssh -L 8081:127.0.0.1:8081 user@server` and open `http://127.0.0.1:8081/` locally. See the [admin console guide](docs/ADMIN.md).

## Embedding in a host application

A host application opens the sandbox for its signed-in users in a new window with `https://<sandbox>/#host=<id>`, and then runs commands, files and browser actions in each user's sandbox. The user can take control at any time; the page holds the AI's requests until control is handed back. The [host protocol](protocol/HOST.md) defines the launch round trip, control, reconnecting and the network grant. The [SDK](sdk/README.md) implements the host side for Node, and the [minimal host](examples/minimal-host/README.md) is a working example. With an image built, one command starts the sandbox, an admin console with the example registered, and the example host:

```sh
npm run dev -w examples/minimal-host -- --image-dir "$IMAGE_OUT"
```

## Network

The development listener and accepted HTTP Host are bound to the literal IPv4 loopback address. Wisp requires the page's exact Origin. The guest sends DNS queries to its virtual gateway. Its worker requests addresses from the same-origin Go server, which checks every A and AAAA answer from the configured recursive resolver before returning IPv4 addresses. Wisp rechecks the numeric TCP destination before dialing. Chromium uses the guest resolver with DNS-over-HTTPS and QUIC disabled. It blocks internal, mapped, translation, metadata and local interface addresses. TCP ports 80 and 443 are open. UDP is disabled. The development server needs no session. `sandboxer serve` opens Wisp and guest DNS only for a signed proxy session (the page opens it from the grant its host sends, see the [host protocol](protocol/HOST.md#proxy-grant)); with an upstream proxy the server makes the `CONNECT` itself. See the [operations guide](docs/OPERATIONS.md).

## Checks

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

Run `npm run test:unit` for the key translation, cache range, guest agent frame and client, request-holding, launch-parser and SDK tests. `image/test/agent.test.ts` boots the image and drives the guest agent's commands, files and browser operations, then runs the account separation checks inside the guest as the `agent` account (see the [image recipe](image/README.md)). For the browser tests, start the server with its standard error saved to a file, and set `SERVER_LOG` to that file: the image cache test counts the image bytes the server sent from it. Set `CHROMIUM_EXECUTABLE` to the browser executable and `CAPTURE_DIR` to an external capture directory. Set `TEST_OUTPUT_DIR` to an existing external directory for test output and temporary profiles. `TEST_VIEWPORT=1200x844` sets the window size. Run `npm run test:e2e`. The tests launch fresh headless profiles and remove them after closing the browser. They type a local URL and https://example.com into the guest address bar, verify the public document and measure the median of twelve guest button clicks. They also enter Korean composed text and host clipboard text, copy text back from the guest, upload and download files and compare hashes, check the image cache (a second start downloads at most 10 MB of image, a tampered chunk is downloaded again and chunks of an old image are removed), and read CJK and emoji glyphs and the Chromium policy from the guest screen. The storage tests (`storage.spec.ts`) start the browser themselves on the debug port 18150 (`STORAGE_DEBUG_PORT` changes it), reopen the same profile, kill it and read its IndexedDB: file persistence, a forced kill, encryption, a wrong key, a tampered block, two users, reset, capacity, sync and the site-login choice. One more test needs two built images with different ids: set `SANDBOXER_IMAGE_DIR` and `SANDBOXER_IMAGE_DIR_B` to their directories and the test starts its own servers on the port after `SANDBOXER_ORIGIN`; it checks that an image update keeps `/home`, drops the system layer and installs the host packages again. Without both variables that test and the capture test (no `CAPTURE_DIR`) are skipped. Override `SANDBOXER_ORIGIN` for a different port. `npm run test:admin` runs the admin console tests with the same variables, on ports 18090 to 18099 (set `SANDBOXER_ADMIN_PORT` and `SANDBOXER_E2E_SANDBOX_PORT` to use others). `npm run test:host` runs the host flow tests: they start their own sandbox server (development and production mode) and the minimal host, need only `SANDBOXER_IMAGE_DIR` (the image folder), `CHROMIUM_EXECUTABLE` and `TEST_OUTPUT_DIR`, and use ports 18120 to 18139 (set `SANDBOXER_HOST_PORT_OFFSET` to move them all, for example `20` for 18140 to 18159). Two of them cover TLS and need Docker (without it they are skipped): `tls-acme.spec.ts` runs `--tls=acme` against Pebble, the Let's Encrypt test CA, in a container named `sbx-tls-pebble`, with real issuance and a real guest boot over `https`/`wss`; `tls-proxy.spec.ts` brings up `deploy/compose.yaml` (server and Caddy, containers `sbx-tls-proxy-*`) and checks the recorded client address, forged forwarding headers and the session id in Caddy's log. Both launch Chromium with `--ignore-certificate-errors-spki-list` for the test CA, which is for these tests only. One of them (`storage.spec.ts`) opens two users from a host in one browser: it reads the disk headers from IndexedDB and opens them with the keys the host derives, checks that the two users' database names differ and carry no name, and checks that the host's package list and "keep logins" setting reached the guest. `npm run capture:host` saves the top bar and host screens to `CAPTURE_DIR`. The Squid tests start Docker containers named `sbx-m6-*` and fetch public sites, so they run only with `SANDBOXER_SQUID_TEST=1`; `SANDBOXER_SQUID_TEST=1 SANDBOXER_IMAGE_DIR="$IMAGE_OUT" npm run test:e2e -- squid.spec.ts` repeats them from a guest Chromium; that test starts its own server on the port of `SANDBOXER_ORIGIN`.

The three Go commands live in `cmd/`. The frontend lives in `web/`. The host protocol and its schema are in `protocol/`, the reference SDK in `sdk/` and the example host in `examples/minimal-host/`. See the [image recipe](image/README.md), [web runtime](web/README.md), [admin console](docs/ADMIN.md), [operations guide](docs/OPERATIONS.md) and [design](docs/PLAN.md).
