<p align="center"><b>English</b> · <a href="ADMIN.ko.md">한국어</a></p>

# Admin console

The admin console is a separate page and listener for the deployment's administrators. It keeps hosts, the software lists for image builds, network settings, the image list, administrator accounts and an audit log in one SQLite database. It is off unless the server gets `--data-dir`. See the [plan](PLAN.md#admin-console) for scope and the [local start](../README.md#admin-console) for the commands.

## Start

Build the page first with `npm run build`, then add `--data-dir` to the development server:

```sh
go run ./cmd/sandboxer dev --image-dir "$IMAGE_OUT" --data-dir ../sandboxer-data
```

The console listens on `127.0.0.1:8081`, apart from the sandbox page on `127.0.0.1:8080`. On the first start the server creates the data directory and a one-time setup code in `<data-dir>/setup-code` (mode 0600). The log names the file but never prints the code. Open the console, paste the code, and choose the first administrator's name and password. The file is deleted when the administrator is created.

| Flag | Meaning |
| --- | --- |
| `--data-dir` | Turns the console on and keeps its data here. |
| `--admin-listen` | Console address. Default `127.0.0.1:8081`. |
| `--admin-host` | Extra `Host` names the console accepts, comma separated. Loopback names are always accepted. |
| `--builder docker` | Lets the console build images. Needs `docker` and `go` in `PATH`. |
| `--builder-dir` | Source checkout that holds `image/` and `cmd/`. Default `.`. |

Without an image in `--image-dir` the server runs the console alone and logs a warning. Build an image from the console (needs `--builder docker`) or with `sandboxer-image`, then restart so the sandbox page can use it.

## Reaching it from another machine

The console only listens on loopback by default. From another machine, forward the port over SSH instead of opening it:

```sh
ssh -L 8081:127.0.0.1:8081 user@server
```

Then browse to `http://127.0.0.1:8081/` locally. To serve it on a real address, set `--admin-listen` and list the public name with `--admin-host`; the server warns at start when the address is not loopback. With `--tls=acme` or `--tls=files` the console then speaks HTTPS with the same certificate as the page. With `--tls=proxy` (the default) put TLS in front of it. Session cookies get the `Secure` flag over TLS, or when the request comes from a proxy listed in `--trusted-proxies` (default: loopback only) and that proxy sends `X-Forwarded-Proto: https`; the sign-in rate limit and the audit log record the client address the same way (see [TLS](OPERATIONS.md#tls)).

## Sign-in and sessions

- Passwords need at least 12 characters and are stored as argon2id hashes. There is no password recovery: another administrator can change a password, and the last administrator cannot be deleted.
- **SSO (OpenID Connect).** Configure an OpenID Connect provider (Google Workspace, Entra ID, Okta, Keycloak, etc.) on the **Administrators** page or via environment variables (`SANDBOXER_OIDC_ISSUER`, `SANDBOXER_OIDC_CLIENT_ID`, `SANDBOXER_OIDC_CLIENT_SECRET`, `SANDBOXER_OIDC_LABEL`, `SANDBOXER_OIDC_SCOPES`, `SANDBOXER_OIDC_GROUPS_CLAIM`, `SANDBOXER_ADMIN_EMAILS`, `SANDBOXER_ADMIN_GROUPS`, `SANDBOXER_PASSWORD_LOGIN`). Settings provided via environment variables take precedence and are read-only in the console.
  - Register `https://<admin-host>/admin/api/v1/sso/callback` as the redirect URI (using the public hostname in `--admin-host`) and `https://<admin-host>/` as the post-logout redirect URI.
  - Only accounts with a verified email matching `Allowed users` (exact email or `@domain`) and/or `Allowed groups` can sign in; when both are set, both must match.
  - Turning off `Password sign-in` restricts public addresses to SSO only, while loopback access over SSH still accepts passwords for recovery.
  - The SSO client secret is encrypted with AES-256-GCM using `secret.key` and never sent back to the browser.
- A session lasts 12 hours and ends after 2 hours without use. The cookie is `HttpOnly` and `SameSite=Strict`. Every change request carries a CSRF token in the `X-CSRF-Token` header, and the `Origin` must match the console.
- After 10 failed sign-ins from one address or 20 for one name within 15 minutes, further attempts are refused until the window passes.
- Changing a password ends the account's other sessions.

## Screens

- **Overview.** The image in use, host count, open network sessions and the latest changes.
- **Hosts.** A host has an id, a name, one or more exact `https://` origins, a sign-in address and a connection address, public keys and an enabled switch. The sign-in address is the host's authorize route and the connection address is its `wss://` WebSocket route (see the [host protocol](../protocol/HOST.md#launch)); both must be on one of the host's origins, and plain `http://` and `ws://` are accepted only for loopback names in development. The console shows what is wrong in plain words (an empty address, the wrong scheme, a site outside the allowed addresses). A host with an empty address cannot be opened; edit it and fill both in. Keys are Ed25519 or P-256 public keys in JWK or PEM form, each with a `kid` that is unique within the host. The console shows the key type and a SHA-256 fingerprint. Hosts and keys are stored and audited here. `sandboxer serve` reads them to check the JWTs of proxy sessions (see the [operations guide](OPERATIONS.md#register-a-host)); disabling a host or removing a key closes the connections that depend on it.
- **Software.** Debian, pip and npm package lists. Names are checked against a strict pattern, so options, URLs and paths are refused. The lists are added to the recipe's default lists for every image build.
- **Network.** An upstream HTTP proxy with optional basic authentication, extra blocked ranges, allowed destination ports and per-session limits (open connections and new connections per second). Saved settings apply to new connections right away; open connections keep running. The proxy password is encrypted with AES-256-GCM and never sent back to the browser. Blocking of internal and private ranges and the abuse-port rule cannot be switched off here.
- **Images.** The images in `--image-dir` with size, build time, package count, source bundle state and checksum. With `--builder docker`, one build at a time can be started. The log streams into the page, and the image in use is replaced only after a build succeeds. A notice appears when the software lists changed after the image in use was built.
- **Administrators.** Add, change a password for, or delete administrators, and configure OpenID Connect SSO. You cannot delete your own account.
- **Audit log.** Every change, sign-in and failed sign-in with time, administrator, address and target. Secrets are never written to it. You can search it and filter by type.

## Data directory

| File | Content |
| --- | --- |
| `sandboxer.db` | SQLite database: settings, hosts, keys, administrators, sessions, build history and the audit log. |
| `secret.key` | 32-byte key (mode 0600) for encrypted secrets (proxy password and SSO client secret). |
| `setup-code` | One-time setup code, present only until the first administrator exists. |

Back up `sandboxer.db` and `secret.key` together, with the server stopped (see the [operations guide](OPERATIONS.md#backup-and-restore)). If the database is restored without its key, the saved proxy password and SSO client secret cannot be decrypted and must be entered again; the server logs this, connects to the proxy without credentials, and refuses SSO sign-ins until the secret is re-entered.

## Failures and logs

Every refused or failed request writes one server log line with the real reason, the route and the address. Pages show a plain sentence instead of internal codes. Look in the server log first when a screen reports a problem.

## Checks

```sh
go test -race ./...
npm run check
npm run build
npm run test:admin
```

`npm run test:admin` builds the server, starts the console on ports 18090–18099 with a temporary data directory, and drives it with fresh headless Chromium profiles. Set `CHROMIUM_EXECUTABLE` and `TEST_OUTPUT_DIR` as for the [other browser tests](../README.md#checks). `npm run capture:admin` saves screenshots of every screen (light, dark and narrow) to the directory in `SANDBOXER_CAPTURE_DIR`; set `SANDBOXER_CAPTURE_IMAGE_SOURCE` to an image directory to show a real image.
