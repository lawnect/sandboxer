<p align="center"><b>English</b> · <a href="HOST.ko.md">한국어</a></p>

# Host protocol (version 1)

The host protocol is how an application that embeds the sandbox (the **host**) learns who is using it, runs commands, files and browser actions in the user's sandbox, and gives the sandbox network access. It is spoken between the host's server and the **sandbox page** (the page this project serves, running in the user's browser) over one WebSocket carrying JSON text messages. The host server never talks to the guest directly: the page is the only party inside the browser, and it relays the requests to the guest agent.

Machine-readable form: [`host.v1.schema.json`](host.v1.schema.json) (JSON Schema 2020-12; every message, with the operation table under `x-ops`). The same message tables and checks, as TypeScript, are in [`host.v1.ts`](host.v1.ts); the page and the reference [SDK](../sdk/README.md) both use that file, and tests keep it and the schema in step. A host can use the SDK or implement this document directly.

The guest agent protocol ([`GUEST-AGENT.md`](GUEST-AGENT.md)) is a different, internal protocol and is not covered here.

## Parties and trust

| Party | Role |
| --- | --- |
| Host server | Knows the user from its own sign-in. Answers the launch round trip, owns the WebSocket, signs proxy grants, and sends requests. |
| Sandbox page | Runs in the user's browser, boots the guest, relays requests, and shows the top bar. It stores no host secrets. |
| Sandbox server | Serves the page and the guest image, and the network proxy. It never calls the host. |

The host's own sign-in is the only authority on who the user is. The sandbox page sees only an opaque `subject`, a display name and a disk key; it never sees the host's user id or e-mail address.

## Launch

A host opens the sandbox in a new browser window at `https://<sandbox>/#host=<host id>` (for example from a button: `window.open(url, '_blank')`). `<host id>` is the id registered in the [admin console](../docs/ADMIN.md).

1. **Host information.** The page asks its own server for `GET /hosts/<host id>` and receives `{ id, name, authorizeUrl, websocketUrl, proxySessions }`. Unknown, disabled or incomplete hosts are refused with a clear message. The host's display name comes from here, not from the link.
2. **Confirm.** The page asks the user before anything goes to the host: "<host name> is asking to use your sandbox" with **Cancel** and **Confirm**. The name is the registered one from step 1. Cancel ends here (the page closes the window if a script opened it, and otherwise shows that the sandbox was not started); Confirm is remembered for this window in `sessionStorage`, so a reload or **Open again** in the same window does not ask again.
3. **State.** The page makes a random `state` (16 to 128 characters from `A-Za-z0-9_-`) and keeps it in `sessionStorage` for this window only. It is used once and expires after 10 minutes.
4. **Authorize.** The page navigates to `authorizeUrl?state=<state>&redirect=<page address>`. The host recognizes the user from its own session (showing its own sign-in first if needed) and answers `302` to `redirect#host=<host id>&code=<code>&state=<state>`. `redirect` must be the page's own address (`/` or `/ko/`); the host accepts only a configured sandbox origin and never follows another one.
5. **Check and clean.** The page compares `state` with the stored value (and consumes it), and replaces the address with `#host=<host id>` before doing anything else, so the one-time `code` is not left in history or sent anywhere. A return that carries a `state` this window did not start is refused without contacting the host.
6. **Connect.** The page opens `websocketUrl` (`wss://…`; the browser sends `Origin: <page origin>`) and sends `hello`. The host checks the `Origin`, consumes the `code`, and answers `welcome` or `reject`.
7. **Network.** The page posts `proxyGrant` to the sandbox server's `POST /sessions` and gets a proxy session id for the network (see [Proxy grant](#proxy-grant)).
8. **Boot.** The page boots the guest, sends `ready`, and the host may send requests.

The `code` is one-time (the SDK default lifetime is 60 seconds). It never travels in a link a user could share: it exists only in the redirect, which the page reads and clears.

## Messages

All messages are JSON objects with a `t` field. Unknown fields and unknown types are refused: a host closes the connection with code `1002` after a malformed first message, and the page ends the session with a clear message when the host sends something it cannot read. A message is at most 8 MiB. Text frames only.

### Page to host

| `t` | Fields | Meaning |
| --- | --- | --- |
| `hello` | `protocolVersion`, `code`, `capabilities` | First message of a new session. `capabilities` lists what this page does for the host: `exec`, `files`, `browser`, `control`. This page offers all four. |
| `resume` | `protocolVersion`, `resumeToken` | First message when reconnecting an existing session instead of `hello`. |
| `ready` | | The guest is up and requests can be sent. Sent again after every reconnect. |
| `state` | `control`, `visibility` | `control` is `user` or `agent`; `visibility` is `visible`, `hidden` or `frozen`. Sent on every change and after every reconnect. |
| `progress` | `id`, `name`, `data?` | An event of request `id`: `started`, `stdout`, `stderr`, `data` and so on. Binary data is base64 in `data.data`, in pieces of at most 48 KiB. |
| `result` | `id`, `ok`, `result?` or `error?` | Ends request `id`, exactly once. `error` is `{ code, message }`. |
| `proxyGrantRequest` | | Asks for a fresh `proxyGrant` (sent when half of the current proxy session's remaining time has passed). |
| `closed` | `reason` | The page ends the session (`guest_stopped`, `guest_error`, `superseded`, `stolen` and so on). `reason` is a short lowercase identifier. |

### Host to page

| `t` | Fields | Meaning |
| --- | --- | --- |
| `welcome` | `protocolVersion`, `sessionId`, `subject`, `displayName`, `proxyGrant`, `resumeToken`, `diskKey`, `settings` | Answers `hello`. See below. |
| `reject` | `reason` | Answers `hello` or `resume` and closes the connection. `invalid_code`, `unsupported_version`, `invalid_resume`, `unavailable`. |
| `resumed` | `resumeToken` | Answers `resume`. The new token replaces the old one. |
| `request` | `id`, `op`, `args`, `input?` | Asks for an operation (see [Requests](#requests)). `input` is base64, at most 4 MiB of raw bytes. |
| `cancel` | `id` | Stops request `id`; it still ends with `result`. |
| `proxyGrant` | `proxyGrant` | A fresh grant. The page trades it for a longer proxy session. |
| `closed` | `reason` | The host ends the session. The page stops the guest and shows that it ended. |

### `welcome`

| Field | Meaning |
| --- | --- |
| `sessionId` | Opaque id of this host session (1 to 128 characters of `A-Za-z0-9_-`). |
| `subject` | Opaque, stable name for this user at this host, derived from a host secret. Contains neither the user id nor the e-mail address. |
| `displayName` | Shown in the top bar. 1 to 100 characters. The page draws it as text only. |
| `proxyGrant` | A JWT the host signed (see [Proxy grant](#proxy-grant)). |
| `resumeToken` | One-time token to reconnect this session. |
| `diskKey` | 32 random-looking bytes as 43 base64url characters, the same for the same (host, subject). The page never writes it to storage; it stays in memory in the launch context. The page encrypts the user's disks with it (AES-256-GCM per 64 KiB block, the block key derived from it with HKDF), so a session from a host is always encrypted and the host cannot turn that off. A different key for the same (host, subject) does not open the existing disks: the page tells the user that the saved data cannot be opened and offers a reset. The disk names are a hash of (host id, `subject`), so changing `subjectSecret` also starts users on new, empty disks. |
| `settings` | Host-chosen settings, see [Settings](#settings). Every field is optional; `{}` is valid. The AI cannot change them. |

### Settings

| Field | Type and range | Default | Meaning |
| --- | --- | --- | --- |
| `packages` | `{ debian?, pip?, npm? }`, each a list of at most 500 names of 1 to 128 characters | none | Packages the host wants available. The page installs the ones that are missing as root before the AI gets control, skips the ones already installed, and installs them again after an image update. The first start waits for the install, so the guest screen stays blank until it ends; a failure is shown to the user and the sandbox still starts. |
| `keepLogins` | boolean | `false` | Keep the browser profile (site logins) on the user's disk. Off, the profile lives in memory and ends with the session. |
| `syncIntervalSeconds` | integer, 2 to 600 | `15` | How often the page saves the guest's writes to browser storage. A tab that dies loses at most this much recent work. |
| `diskSizeMiB` | integer, 1024 to 65536 | `4096` | Size limit of the data disk. It can grow on a later start but never shrinks. Only written blocks use browser storage. |

A value outside its range, a field of another type or a field that is not listed makes the whole `welcome` invalid: the SDK refuses to send it (the user is told the host is unavailable) and the page refuses to use it.

## Sessions

### Reconnect

When the WebSocket drops, the page reconnects with `resume` and the latest `resumeToken`. Every successful resume returns a **new** token and the old one stops working; a token that was already used is refused (`invalid_resume`) and does not disturb the live connection. The page retries with growing waits and gives up after 90 seconds, then ends the session and tells the user. The host keeps a session without a connection for a grace period (the SDK default is 120 seconds) and then ends it with `connection_lost`.

Requests in flight when the connection drops end with `connection_lost` on the host side; the host resends what it still needs. After reconnecting, the page sends `state` and `ready` again.

### One sandbox per user

If the same user opens the sandbox again while a window already holds it, the new window asks the holder to take the new session over (a browser `Web Locks` lock named by a hash of host and subject, and a `BroadcastChannel` between same-origin windows). The holder reconnects its WebSocket with the new session's `resumeToken` and the new window closes. The host sees a normal `resume` for the new session, and the holder sends `closed` with reason `superseded` on the old session's connection. The new window's own connection ends with WebSocket close code `4001` (replaced by a newer connection of the same session) and the window closes. Request ids start again at 1 in the new session. If the holder does not answer within a few seconds (a frozen or crashed window), the new window takes the lock and boots its own sandbox; the host then ends the old session with `superseded`.

A host that sees two live sessions for one subject keeps the newest and ends the older with `closed` and reason `superseded`.

### Closing

Either side sends `closed { reason }`. Reasons are short identifiers; the page shows a sentence for the ones it knows (`host_ended`, `time_limit`, `server_shutdown`, `guest_stopped`, `guest_error`, `superseded`, `stolen`) and a general sentence for any other.

## Requests

The host sends `request { id, op, args, input? }`. `id` is a positive integer the host chooses, unique within the session. The page runs the operation in the guest and answers with zero or more `progress` messages and exactly one `result`.

| Operation | Capability | Notes |
| --- | --- | --- |
| `session.status` | | Display and browser state. |
| `exec.start` | `exec` | Runs a command as the `agent` account. Events: `started`, `stdout`, `stderr`. |
| `files.read`, `files.write`, `files.list`, `files.stat`, `files.mkdir`, `files.remove`, `files.rename` | `files` | As the `agent` account. `files.write` takes the bytes in `input` (more than 4 MiB: write in pieces with `disposition: "append"`). |
| `browser.tabs.list`, `browser.tabs.new`, `browser.tabs.close`, `browser.tabs.activate`, `browser.navigate`, `browser.back`, `browser.forward`, `browser.reload`, `browser.screenshot`, `browser.read`, `browser.click`, `browser.type`, `browser.fill`, `browser.key`, `browser.scroll` | `browser` | Through the guest agent's allowlist; no cookie, storage or script access. |

The arguments and results are the guest agent's, listed in [`GUEST-AGENT.md`](GUEST-AGENT.md#operations) and typed in [`host.v1.ts`](host.v1.ts). The page answers an operation outside this list with `unknown_op`.

Error codes in `result.error.code`: `bad_request`, `unknown_op`, `busy`, `not_found`, `permission_denied`, `exists`, `is_directory`, `not_directory`, `invalid_path`, `too_large`, `io_error`, `timeout`, `cancelled`, `protocol`, `exec_failed`, `browser_unavailable`, `browser_error`, `not_allowed`, `stale_ref`, `not_visible`, `internal`, `exited`, `not_ready`, `connection_lost`, `session_closed`. The first group comes from the guest agent; `not_ready`, `connection_lost` and `session_closed` are made by the host side of the SDK.

A request id the page already received in this session is ignored, with a warning in the browser console; a host that wants to repeat an operation uses a new id.

## Control

Control is explicit and visible in the page's top bar.

- The user takes control by typing or using the pointer in the sandbox: the page sets `control` to `user` at once and sends `state`.
- While `control` is `user`, the page **holds new requests** in arrival order, including screenshots and reads. Requests already running continue.
- The user gives control back with the top bar's button; the page sets `control` to `agent`, sends `state`, and releases the held requests in the order they arrived.
- The host sees `state` and decides what to do: wait, apply a time limit, or end the session. The SDK's `session.exec()` and friends simply wait; `waitSeconds` limits how long.

## Visibility

`visibility` is `visible`, `hidden` (the window is covered or in a background tab) or `frozen` (the browser paused the page). A hidden or frozen window may run slowly or not at all, so a host may want to time-limit requests while the state is not `visible`. The page shows the state in the top bar.

## Proxy grant

A `proxyGrant` is a JWT the host signs with a private key whose public key is registered for the host in the admin console. The sandbox server uses it only to open a network proxy session for this user; it never contacts the host.

| Header or claim | Value |
| --- | --- |
| `alg`, `kid` | `EdDSA` (Ed25519) or `ES256`, and the registered key id. |
| `iss` | The host id. |
| `aud` | The sandbox server's proxy id (`--proxy-id`). |
| `sub` | The session `subject`. |
| `sid` | A stable id for this (host, subject). Every grant for the same user carries the same `sid`, so an extension names the same proxy session. |
| `iat`, `exp` | Issue and expiry. At most 10 minutes apart. The SDK default is 5 minutes. |
| `jti` | Unique per token. |

The page posts the grant to `POST /sessions` and opens the network with the returned session id. When half of the remaining time has passed it sends `proxyGrantRequest`; the host answers with a fresh `proxyGrant` (the `welcome` one is the first), and the page posts it with the session id to extend the same session. A host that stops sending grants ends the user's network access at the end of the last one: the server closes the Wisp connection, the page shows that network access ended, and requests and the session continue. The details of the exchange are in the [operations guide](../docs/OPERATIONS.md#register-a-host).

## Deriving `subject`, `diskKey` and `sid`

A host may choose any derivation that meets these properties; the SDK uses the following. All use a host secret of at least 32 bytes.

| Value | Property | SDK derivation |
| --- | --- | --- |
| `subject` | Opaque, stable for (host, user), does not reveal the user id, cannot be computed without the secret. | `base64url(HMAC-SHA-256(subjectSecret, "sandboxer/subject/v1\0" + hostId + "\0" + userId))` |
| `diskKey` | 32 bytes, stable for (host, subject), different secret from `subject`'s. Losing the secret loses access to data encrypted with it. | `base64url(HKDF-SHA-256(diskKeySecret, salt "sandboxer/disk-key/v1", info hostId + "\0" + subject, 32 bytes))` |
| `sid` | Stable for (host, subject). | first 16 bytes of `HMAC-SHA-256(subjectSecret, "sandboxer/sid/v1\0" + hostId + "\0" + subject)` as base64url |

## Security notes

- The sandbox page and the host exchange only opaque values. Strings from the host (display name, reasons, settings) are drawn as text; the page is served under a strict Content Security Policy and Trusted Types.
- The host checks the WebSocket `Origin` against its configured sandbox origins and refuses anything else. It follows a `redirect` only when it is exactly a configured sandbox page.
- The sandbox server allows the page to connect only to the `websocketUrl` origins of registered hosts.
- A `code` works once and for a short time; a `resumeToken` works once and is replaced at each use; neither appears in logs the SDK writes.
- The AI never sees `diskKey`, `resumeToken` or `proxyGrant`: they live in the host server and the page, not in the sandbox.

## Versions

`protocolVersion` is 1. A host that receives another version answers `reject` with `unsupported_version`; the page does the same for `welcome` and shows a clear message. A change that adds a message or a field in a way old receivers cannot ignore is a new version.
