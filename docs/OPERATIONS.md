<p align="center"><b>English</b> · <a href="OPERATIONS.ko.md">한국어</a></p>

# Operations guide

How to run `sandboxer serve`, the production mode: install, TLS, first administrator, host registration, an upstream proxy, backup, and what you owe your users when you ship the image. `sandboxer dev` stays the development server and is not for the public.

## What runs where

| Part | Role |
| --- | --- |
| `sandboxer serve` | One static executable with the page, the admin console, the Wisp proxy and guest DNS. By default it listens on plain HTTP on `127.0.0.1:8080` (page) and `127.0.0.1:8081` (admin console) and expects a reverse proxy to end TLS. With `--tls=acme` or `--tls=files` it ends TLS itself on ports 443 and 80. |
| Reverse proxy (Caddy, nginx, Traefik, ...) | Only with `--tls=proxy` (the default): ends TLS, forwards to port 8080, tells the server the client address, masks session ids in its logs. Browsers need HTTPS for the page (cross-origin isolation) except on `localhost`. See [TLS](#tls). |
| Data directory | `sandboxer.db` (SQLite, WAL), `secret.key`, `software/*.txt`, and by default the `image/` folder. |
| Guest image | `sandboxer-guest-<version>.erofs`, `chunks.json`, `manifest.json` in the image folder. Not part of the server executable or the container image. |

The Wisp proxy and guest DNS are closed until a host opens a proxy session with a JWT it signed. A server without an image runs only the admin console and says so in its log.

## Install

### Docker Compose

The files are in `deploy/`: `Dockerfile` (single static binary, non-root user 65532, no shell) and three ready stacks. Release tags (`vX.Y.Z`) also publish multi-platform (`linux/amd64`, `linux/arm64`) server container images to `ghcr.io/lawnect/sandboxer:vX.Y.Z` (and `:latest` for non-prerelease tags). Pick the one that matches [your TLS situation](#tls):

| File | Stack | `--tls` |
| --- | --- | --- |
| `compose.yaml` + `Caddyfile` | Server and Caddy (certificate from Let's Encrypt) | `proxy` |
| `compose.traefik.yaml` | Server and Traefik (certificate from Let's Encrypt) | `proxy` |
| `compose.acme.yaml` | The server alone, on ports 80 and 443 | `acme` |

```sh
cd deploy
export SANDBOXER_DOMAIN=sandbox.example.com
docker compose up -d --build                           # server and Caddy
# docker compose -f compose.traefik.yaml up -d --build   # server and Traefik
# docker compose -f compose.acme.yaml up -d --build      # the server alone
```

Ports 80 and 443 must reach the stack from the internet (the certificate is issued over them). The server container has a read-only root file system, no capabilities and a `/data` volume. The admin console is published on `127.0.0.1:8081` of the host only; never publish it on a public address. Optional variables: `SANDBOXER_PUBLIC_URL` (default `https://$SANDBOXER_DOMAIN`), `SANDBOXER_SITE_ADDRESS` (Caddy), `SANDBOXER_HTTP_PORT`, `SANDBOXER_HTTPS_PORT`, `SANDBOXER_ADMIN_PORT`, and for `compose.acme.yaml` `SANDBOXER_ACME_EMAIL` and `SANDBOXER_ACME_DIRECTORY`.

In the proxy stacks the compose network has a fixed range and the proxy a fixed address in it, and the server gets `--trusted-proxies` with that one address: only the proxy may tell the server the client address. If the range clashes with a network you already use, change `SANDBOXER_EDGE_SUBNET` (the range), `SANDBOXER_PROXY_IP` (the proxy, in the first half) and `SANDBOXER_EDGE_RANGE` (the second half, where the server gets its address) together. In `compose.acme.yaml` the container listens on 8443 and 8080 and compose maps the host's 443 and 80 onto them, so the non-root server needs no extra privilege (see [ports below 1024](#ports-below-1024)).

Start the stack once before you add the image: the volume takes its owner (user 65532) from the server image on first use. Without an image the server runs only the admin console and Caddy answers 502 for the page. The warnings about non-loopback addresses in its log are expected inside a container, because compose publishes the console on the host's loopback only. Then put the guest image into the data volume and restart (the page server reads the image at start):

```sh
docker run --rm -v sandboxer_sandboxer-data:/data -v "$PWD/release":/release:ro alpine \
  sh -c 'mkdir -p /data/image && cp /release/sandboxer-guest-*.erofs /release/chunks.json /release/manifest.json /data/image/ && chown -R 65532:65532 /data/image'
docker compose restart sandboxer
```

The volume is named `<project>_sandboxer-data`; the project name is `sandboxer` unless you set `-p`. Check the download first with `sha256sum -c SHA256SUMS` (all release files) or `sha256sum -c image-SHA256SUMS` (the image files only) inside the release folder.

### Executable and systemd

Download `sandboxer-<tag>-linux-amd64.tar.gz` (or `-arm64`) from the release, unpack it and use `deploy/sandboxer.service`:

```sh
install -m 0755 sandboxer /usr/local/bin/sandboxer
useradd --system --home-dir /var/lib/sandboxer --shell /usr/sbin/nologin sandboxer
install -m 0644 deploy/sandboxer.service /etc/systemd/system/sandboxer.service   # edit --public-url
systemctl daemon-reload && systemctl enable --now sandboxer
```

The unit runs as the `sandboxer` user, writes only to `/var/lib/sandboxer` and drops capabilities, system calls and address families it does not need. It holds three `ExecStart` choices, one per `--tls` method; keep one (the default is `proxy`) and, for `acme` or `files` on ports 80 and 443, delete the two empty capability lines at the bottom and uncomment the two `CAP_NET_BIND_SERVICE` lines below them (if both pairs stay, the empty values clear the capability). Put the image into `/var/lib/sandboxer/image` and restart. `deploy/nginx.conf.example` is the nginx counterpart of the `Caddyfile`.

### From source

```sh
npm ci && npm run build
go build -trimpath -tags bundled -o sandboxer ./cmd/sandboxer
```

### Flags

| Flag | Meaning |
| --- | --- |
| `--data-dir` | Required. SQLite database and secrets. |
| `--public-url` | Required. The address users see, such as `https://sandbox.example.com`. Only requests whose `Host` equals it (and whose `Origin` equals it, for `POST /sessions`) are served; `/healthz` is exempt. |
| `--proxy-id` | The `aud` that host JWTs must carry. Default: the public host name. |
| `--tls` | Who ends TLS: `proxy` (default), `acme` or `files`. See [TLS](#tls). Flags that belong to another method are refused at start. |
| `--listen` | `proxy` only. Page address behind the reverse proxy. Default `127.0.0.1:8080`. |
| `--trusted-proxies` | `proxy` only. Addresses (IPs or CIDR ranges, comma separated) whose `X-Forwarded-For` and `X-Forwarded-Proto` are believed. Default: loopback only. |
| `--https-listen`, `--http-listen` | `acme` and `files`. HTTPS address (default `:443`) and plain HTTP address (default `:80`; empty turns it off). |
| `--acme-email`, `--acme-directory`, `--acme-ca-file` | `acme` only. Contact address for the CA, ACME directory URL (default Let's Encrypt production) and a PEM file with the CA that signs the directory's own certificate (private CAs). |
| `--tls-cert`, `--tls-key` | `files` only. Certificate chain and private key (PEM). Read again when their content changes. |
| `--image-dir` | Default `<data-dir>/image`. |
| `--admin-listen`, `--admin-host`, `--builder`, `--builder-dir` | As in the [admin console guide](ADMIN.md). |

`sandboxer healthcheck [--url http://127.0.0.1:8080/healthz]` exits 0 when the page server answers; the container image uses it.

## TLS

The page needs HTTPS (browsers grant cross-origin isolation only to secure pages, except on `localhost`), so every deployment has one place that ends TLS. `--tls` says where. Pick by your situation:

| Your situation | Choose | Certificate | Listens |
| --- | --- | --- | --- |
| One server on the internet, nothing in front of it | `--tls=acme` | The server gets one from Let's Encrypt (or another ACME CA) and renews it | `:443` HTTPS, `:80` redirect and ACME |
| You already run a reverse proxy or load balancer (Caddy, nginx, Traefik, a company L7 device) | `--tls=proxy` (default) | The proxy's | `--listen` plain HTTP, reachable by the proxy only |
| Closed network with a private CA | `--tls=files` | The certificate and key files you provide | `:443` HTTPS, `:80` redirect |

With `acme` and `files` the public URL must be `https://`, and the server answers only for its host name. Nothing sent by a client can set its recorded address, because no forwarded header is believed.

### Behind a reverse proxy (`--tls=proxy`)

```sh
sandboxer serve --data-dir /var/lib/sandboxer --public-url https://sandbox.example.com \
  --listen 127.0.0.1:8080 --trusted-proxies 127.0.0.1
```

Behind a proxy the other end of the connection is the proxy, so the server would see every user as the proxy. It reads the real address from `X-Forwarded-For` and whether the request was HTTPS from `X-Forwarded-Proto`, and it believes them only when the connection comes from an address in `--trusted-proxies` (default: loopback only). From anyone else those headers are ignored, so a client cannot write its own address into them. What uses the real address: the access log (`ip=`; for a request through a trusted proxy the proxy's own address is added as `proxy=`), the admin console's sign-in rate limit and audit log, and the `Secure` flag on the admin console cookie.

- List every proxy in front of the server, as IP addresses or CIDR ranges separated by commas: `--trusted-proxies 10.0.0.5,192.168.1.5`. With a chain (CDN, then load balancer, then proxy), the server walks `X-Forwarded-For` from the right, skips the addresses in the list and takes the first other one as the client. `Forwarded` (RFC 7239) is read only when there is no `X-Forwarded-For` (and, for the scheme, no `X-Forwarded-Proto`); then only its rightmost element counts. A wrong entry stops the start, and so does a range with host bits set such as `10.1.2.3/8` (write `10.1.2.3` or `10.0.0.0/8`).
- List only the proxies, never a network your users are in. If a user's own address is inside a trusted range, the server skips it like a proxy and takes the forged value the user wrote to its left as the client address. Use a range only for a network that holds nothing but proxies (for example a container network); the server warns at start when the list covers a wide range (a /8 or more of IPv4, or an IPv6 range wider than /48).
- The proxy must overwrite, not trust, what clients send: Caddy and Traefik do by default; for nginx set the headers as in `deploy/nginx.conf.example`.
- Only the proxy may reach the page port (bind it to loopback or a private network). If you trust a range that others can also send from (for example `0.0.0.0/0`), anyone can forge the address; the server warns at start.
- If the public URL is `https://` and a request from a trusted proxy is not marked HTTPS, the server logs one warning that names the cause. The admin console's `Secure` cookie follows the same rule; HSTS is sent whenever the public URL is `https://`.

`deploy/compose.yaml`, `deploy/compose.traefik.yaml`, `deploy/Caddyfile` and `deploy/nginx.conf.example` are ready for this method.

### The server gets the certificate (`--tls=acme`)

```sh
sandboxer serve --data-dir /var/lib/sandboxer --public-url https://sandbox.example.com \
  --tls acme --acme-email admin@example.com
```

The server asks Let's Encrypt for a certificate for the public host name (and the names in `--admin-host`) when it starts, before the first visitor, and renews it well before it expires. It refuses every other name without contacting the CA, so a stranger cannot make it order certificates. Starting with `--tls=acme` accepts the CA's terms of service (the Let's Encrypt Subscriber Agreement), so read them first. A certificate request needs a public DNS name that points at this server.

- **Ports.** `:443` serves HTTPS and answers the TLS-ALPN-01 challenge; `:80` answers the HTTP-01 challenge, answers `/healthz`, and sends everything else to `https://` with a `308`. Open both from the internet. The CA tries TLS-ALPN-01 first, but if a network between you and the CA blocks that, it falls back to HTTP-01, so closing port 80 can fail a first issue or a renewal that would otherwise work. It is also where a user who types `http://` is sent on. The CA checks from several places, so an IP allow-list in front of these ports will make validation fail.
- **Storage.** The account key and certificates are in `<data-dir>/acme` (mode 0700), next to `secret.key` and just as private. Back it up: after a restore the server uses the stored certificate and does not order a new one. A different `--acme-directory` has its own folder, `<data-dir>/acme-<8 characters>`.
- **Limits.** Let's Encrypt limits how often you may order (for example, duplicate certificates for the same name and failed validations per hour; see its rate-limit page). While you are trying things out, use the staging CA, whose certificates browsers do not trust:

  ```sh
  --acme-directory https://acme-staging-v02.api.letsencrypt.org/directory
  ```

  Remove the flag for production. Because the staging CA keeps its own folder, the production run asks for a real certificate and does not reuse the staging one.
- **Another CA.** `--acme-directory` takes any ACME directory (https; http is accepted only for loopback test servers). If its own certificate comes from a private CA, give that CA with `--acme-ca-file`.
- The admin console follows [the admin TLS rule](#the-admin-console-with-tls).

### Your own certificate files (`--tls=files`)

```sh
sandboxer serve --data-dir /var/lib/sandboxer --public-url https://sandbox.corp.example \
  --tls files --tls-cert /etc/sandboxer/tls/fullchain.pem --tls-key /etc/sandboxer/tls/privkey.pem
```

For a closed network where an internal CA issues the certificate. The listeners are the same as for `acme` (no CA contact, so port 80 only redirects).

- The certificate must cover the public host name and must not have expired; otherwise the server does not start and says why.
- **Renewal.** Replace the two files (a new file, or a swapped symlink). The server compares their content once a minute and loads the new pair without a restart. A new pair that cannot be read, does not match, has expired or does not cover the public host name is rejected: the old certificate stays in use and one warning names the reason. A certificate within two weeks of expiry is warned about once a day.
- Make the files readable by the `sandboxer` user, and keep the key private. Users' browsers must trust your CA.

### Ports below 1024

Ports 443 and 80 are privileged, and the server runs as a normal user (65532 in the container). In every case the process keeps no extra power:

- **systemd:** `AmbientCapabilities=CAP_NET_BIND_SERVICE` (and the same in `CapabilityBoundingSet=`) in the unit; in `deploy/sandboxer.service`, delete the two empty capability lines and uncomment the two lines below them.
- **Docker, port mapping (works everywhere):** let the container listen on high ports and map the host's low ports onto them (`ports: ["443:8443", "80:8080"]` with `--https-listen=0.0.0.0:8443 --http-listen=0.0.0.0:8080`), as `compose.acme.yaml` does.
- **Docker, listening on 443 and 80 inside the container:** Docker's default sets `net.ipv4.ip_unprivileged_port_start=0` in the container, so the non-root server binds `:443` and `:80` even with `cap_drop: [ALL]`. A runtime that raises that sysctl refuses with "permission denied", and `cap_add: [NET_BIND_SERVICE]` does not help a non-root user there (we tried). Use the port mapping, or set `sysctls: {net.ipv4.ip_unprivileged_port_start: 0}` on the service.

A start that fails with "permission denied" on a low port names these options.

### The admin console with TLS

The console listens on `127.0.0.1:8081` and stays plain HTTP on loopback, reached over SSH (see [First administrator](#first-administrator)). With `acme` or `files`, if you move `--admin-listen` to an address that is not loopback, the console speaks HTTPS with the same certificate; list the name users will type in `--admin-host`. A browser that connects by IP address or through an SSH tunnel (`https://localhost:8081/`) gets the certificate of the public name and warns that the name does not match; that is expected. With `proxy` the console is plain HTTP and never published, as in the Compose files.

### Checklist for other proxies

For a proxy that has no example here, check these (the Caddy, nginx and Traefik files in `deploy/` do all of them):

1. **WebSocket upgrade.** Forward `Upgrade` and `Connection`. Wisp is a WebSocket at `/wisp/<id>/`, and the host's own sign-in may be one too. nginx needs `proxy_http_version 1.1` and the two headers; Caddy and Traefik do it by themselves.
2. **Keep the `Host` header.** The server serves only the public URL's host, so a proxy that rewrites `Host` to its upstream name gets `403`.
3. **Send the client address and scheme.** `X-Forwarded-For` (the client address as the proxy saw it) and `X-Forwarded-Proto` (`https`), and list the proxy in `--trusted-proxies`. Without them every client is the proxy, and the admin console treats the connection as plain HTTP.
4. **Long connections.** A Wisp connection stays open for the whole session. Raise read and send time-outs to an hour or more (nginx `proxy_read_timeout`/`proxy_send_timeout`), and do not cap how long a request may take (Traefik's `respondingTimeouts.readTimeout` default of 60 seconds applies to reading the request, so set it to `0`).
5. **No buffering.** Turn buffering off for the upstream (nginx `proxy_buffering off`, Caddy `flush_interval -1`), or streams stall.
6. **Hide the session id in logs.** Mask `/wisp/<id>` in the access log and keep the error log from printing request lines (see [Logs](#logs)).
7. **HTTP versions.** HTTP/2 and HTTP/3 are fine between the browser and the proxy; the server speaks HTTP/1.1 to the proxy.

## First administrator

The server writes a one-time code to `<data-dir>/setup-code` and names the file in its log without printing the code. The console only listens on loopback, so reach it over SSH:

```sh
ssh -L 8081:127.0.0.1:8081 user@server
```

Open `http://127.0.0.1:8081/` (`https://` if you moved the console to a non-loopback address with `acme` or `files`), paste the code and choose the first administrator's name and password (at least 12 characters). With Docker the code is in the volume: `docker run --rm -v sandboxer_sandboxer-data:/data:ro alpine cat /data/setup-code`. The [admin console guide](ADMIN.md) covers the rest.

## Register a host

A host is the application that embeds the sandbox. Create it in the console's **Hosts** screen: an id (lower-case letters, digits and hyphens), a name, the exact `https://` origins it opens the page from, its **sign-in address** (the route that answers the page's authorize round trip) and **connection address** (its `wss://` WebSocket route), both on those origins, and one or more public keys (Ed25519 or P-256, JWK or PEM, each with a `kid`). The page reads the name and the two addresses from the server, and the server lets the page connect only to the connection addresses of enabled hosts. The host side of the launch is described in the [host protocol](../protocol/HOST.md) and implemented by the [SDK](../sdk/README.md). Changes apply at once. Disabling a host, removing a key or deleting a host closes the Wisp connections that depend on it right away.

The host signs a JWT for each user and the page trades it for a proxy session. The proxy never calls the host.

| Header or claim | Required value |
| --- | --- |
| `alg` | `EdDSA` (Ed25519) or `ES256` (raw `R‖S` signature). Anything else, including `none`, HMAC and RSA, is refused, and the algorithm must match the stored key's type. |
| `kid` | A key registered for the host. The key is always read from the console's store. Tokens carrying `jwk`, `jku`, `x5u`, `x5c`, `x5t`, `crit` or `zip` headers are refused. |
| `iss` | The host id. The host must exist and be enabled. |
| `aud` | This proxy's id (`--proxy-id`). |
| `sub`, `sid` | Opaque strings chosen by the host. |
| `iat`, `exp` | NumericDate. The token may live at most 10 minutes (30 seconds of clock leeway). Use a few minutes. |
| `jti` | At least 8 characters, unique per token. A reused `jti` is refused until the token would have expired. |

```text
POST /sessions        Origin: <public URL origin>   Content-Type: application/json
{"token": "<jwt>"}                       -> 201 {"session": "<id>", "expiresAt": "...", "expiresIn": 299}
{"token": "<fresh jwt>", "session": "<id>"}  -> 200 same session, later expiry (extension)
```

The session id is 43 random characters. The page opens `wss://<public host>/wisp/<id>/` (one connection per session; a second attach gets `409`) and sends the id in the `X-Sandboxer-Session` header on guest DNS requests (`GET /dns`). When the token expires without an extension, or the host is disabled, the server closes the connection with close code 1008 and the text `proxy session expired` or `proxy session revoked`. Refusals answer with a short code (`invalid_token`, `expired`, `replayed`, `forbidden_origin` and so on); the real reason is in the server log, without the token.

A signing example for tests is in `internal/session/sessiontest`.

## Upstream proxy (Squid)

Set it in the console's **Network** screen: URL (`http://squid.internal:3128`), and for Basic authentication a user name and password. The password is encrypted at rest and never returned to the browser. Saved settings apply to new connections without a restart.

How it works:

- The server, not the guest, talks to the proxy. For each Wisp stream it opens a `CONNECT host:port` to the upstream proxy. Guest programs have no proxy settings; the proxy address and the credentials exist only in the server. The credentials are never in the guest's environment, command lines or files.
- **Names in a closed network.** The server does not resolve names in this mode, because it could not know what the proxy would resolve them to. The guest's DNS lookup is answered with an address from the SDK's virtual range (`198.18.0.0/15`); the page maps it back and the Wisp `CONNECT` carries the **name**, which the proxy resolves. Numeric destinations still pass the blocked-range rules. Names pass a server-side rule: a name is refused when it is a single label, ends in `localhost`, `local`, `localdomain`, `internal`, `intranet`, `lan`, `home.arpa`, `in-addr.arpa`, `ip6.arpa` or `onion`, or when its last label is a number or starts with `0x` (disguised IPv4 addresses). Everything else is the proxy's ACL to decide.
- **Port 80.** Squid's default configuration refuses `CONNECT` to ports other than 443. The server therefore reads plain HTTP requests on port 80 itself, rewrites each into the proxy form (absolute URL, `Proxy-Authorization`) and sends it over a connection to the proxy, including the following requests on the same keep-alive connection. The `Host` header is replaced by the checked destination.
- **Other ports.** They go through `CONNECT`. A refusal (for example `403 Forbidden` from the ACL) closes the stream and the reason is logged. A `407` from the proxy is logged with its reason (the credentials were rejected, or the proxy requires credentials and none are saved in the console) and the connection is closed; the guest never sees the `407`.
- Non-HTTP traffic (for example `git` over SSH) does not pass an HTTP proxy.

The default `squid.conf` works as is: plain HTTP and HTTPS both pass, and `CONNECT` stays limited to port 443. For Basic authentication use `auth_param basic program /usr/lib/squid/basic_ncsa_auth <file>` with an `apr1` hash (`openssl passwd -apr1`); `{SHA}` hashes are not accepted by that helper.

## Blocking and limits

With direct egress the server resolves a name once, checks every answer, and dials only those checked addresses (no second lookup, so DNS rebinding changes nothing). Blocked always, and not editable in the console: loopback, private, link-local, unique-local, `0.0.0.0/8`, `100.64.0.0/10`, `198.18.0.0/15`, multicast and reserved ranges, IPv4-mapped, NAT64, 6to4 and Teredo forms of those, cloud metadata addresses, and the server's own interface addresses (refreshed while running). The console adds customer ranges, the allowed ports (default 80 and 443) and the per-session limits (default 32 open connections, 50 new connections per second). UDP is off. Refusals, limit hits and dropped clients are logged as one line with the reason, the destination and the session's masked label, never with content.

## Logs

Request logs write the path and query with session ids and tokens replaced by `[session]`, the client address as `ip=`, and, behind a trusted proxy, the proxy's address as `proxy=`. Caddy (`deploy/Caddyfile`), nginx (`deploy/nginx.conf.example`) and Traefik (`deploy/compose.traefik.yaml`, which leaves the request path out of its access log) do the same in their own logs. nginx's error log can carry the request line, so the example limits it to `crit`. If you use another front end, check its access, error and debug logs for `/wisp/<id>`.

## Backup and restore

Back up the whole data directory: `sandboxer.db` (and `sandboxer.db-wal` and `-shm` while it runs) together with `secret.key`, and with `--tls=acme` the `acme*` folders (the account key and the certificates; without them the server orders a new certificate, which counts against the CA's limits). Without the key the saved upstream proxy password cannot be decrypted. Stop the server for a consistent copy:

```sh
docker compose stop sandboxer
docker run --rm -v sandboxer_sandboxer-data:/data:ro -v "$PWD":/backup alpine tar czf /backup/sandboxer-data.tgz -C /data .
docker compose start sandboxer
```

To restore, unpack into an empty volume, give it to user 65532 and start the server on it; the administrators and settings are back. Keep backups as private as `secret.key`: they hold the administrator password hashes, the encrypted proxy password and the ACME private keys.

## Egress IP warning

Guest traffic leaves from the proxy's address, or the upstream proxy's. Other services that trust that address (an allow-listed office or server IP, an internal admin page, a mail relay) will see the AI's traffic as coming from you. Give the proxy its own egress address, and keep it out of any allow-list.

## Source obligation (GPL)

The guest image carries GPL-2.0 binaries such as the Linux kernel and BusyBox, so every deployment distributes GPL code to its users. Each release attaches the corresponding sources:

- `sandboxer-source-<tag>.tar.gz`: this repository at the tag, including the image recipe.
- `sandboxer-sources-upstream-<tag>.tar.gz`: the pinned Linux, BusyBox and unkernel sources and the source index.
- `sandboxer-sources-debian-<tag>.tar.part-*`: the Debian source packages of the exact versions in the image, split into 1.8 GiB parts (`cat sandboxer-sources-debian-<tag>.tar.part-* | tar -x`).

Keep them next to the image you deploy. If you hand the image to others, ship these files with it or give a written offer, valid for three years, to provide them. On a closed network a link to a public site is not equivalent access, so carry the files in.

## Checks

```sh
go test -race ./...
SANDBOXER_SQUID_TEST=1 go test ./internal/proxy -run Squid -v   # needs Docker
npm run check && npm run build
govulncheck ./... && npm audit --omit=dev
```
