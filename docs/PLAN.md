<p align="center"><b>English</b> · <a href="PLAN.ko.md">한국어</a></p>

# Sandboxer — plan

Revision 6. S0 is complete. The M0 skeleton and CI commands pass locally; hosted CI has not run. The M1 image builds and boots, the required tools run, and a five-version source sample has been verified. Full source collection is pending. The M2 page is built and its headless tests pass. The manual input-method check with real macOS and Windows keyboards has not been run, and Keyboard Lock was exercised only through the page's call sequence because headless Chromium cannot enter full screen. The M3 guest agent is built: the protocol-level tests, the account separation checks run inside the guest and the page's headless tests pass locally (see [Guest agent](#guest-agent)). The M5 storage layer is built (encrypted home and system disks, `/home` persistence, sync, reset, capacity, image update) and its headless tests pass; it runs against a development key and a typed receiver because M4 does not exist yet, so the host's `welcome` is not wired.

## What it is

Sandboxer is a Linux sandbox that runs inside the user's own browser, on the
user's own machine. It boots a real Linux kernel compiled to WebAssembly
([unkernel](https://github.com/pithings/unkernel)) with Debian 13, Chromium,
Python 3 and Node.js inside.

A host (any web application that integrates Sandboxer) opens it in a new window
and drives it over a WebSocket. The host's AI agent can run shell commands, read
and write files, and operate the browser inside the sandbox. The user watches
the screen live and can take over with the mouse and keyboard at any time.

## Principles

- **Runs on the user's machine.** CPU, memory and storage are the user's.
  Sandboxer has no accounts and no server-side state besides the proxy.
- **Host-agnostic.** No host-specific code. Hosts integrate only through the
  published protocol (`protocol/`).
- **One sandbox per browser profile, host and host user.** A host never sees
  another host's sandbox, and a launch for one host user never opens another
  user's disk.
- **One window per sandbox.** A second launch for the same host user hands
  over to the running window instead of booting a second copy.
- **Only configured hosts.** A deployment lists the hosts it accepts. The page
  never connects to a URL it was handed at launch.
- **Secrets live on servers.** The page is public code in the user's browser
  and holds no keys.
- **The host is trusted with what the user puts in the sandbox.** Its AI can
  see pages the user signs in to. Sandboxer limits how far that reaches (see
  Security) but does not hide the sandbox from the host the user chose.
- **No fingerprint spoofing.** Sites that refuse emulated or virtual browsers
  are out of reach.
- **Open licence, complete sources.** All of our code is MIT. Third-party
  parts keep their licences, and their sources are published with every
  release.
- **Measure before building.** Nothing past the spike (S0) starts until the
  browser-tab numbers are in.

## Components

| Part | Language | Role |
| --- | --- | --- |
| Server (`cmd/sandboxer`) | Go | One binary per deployment. Serves the page and the image (Range, COOP/COEP, CSP), runs the Wisp proxy for the guest's TCP and DNS, and serves the admin console. Accepts only proxy sessions opened with a host-signed JWT. Direct egress or through an upstream HTTP proxy such as Squid. Blocks internal ranges and unsafe ports. Settings in SQLite. |
| Guest agent (`cmd/sandboxer-guest`) | Go (static, linux/arm64) | Runs in the guest, started once as root by the page. Starts the display and Chromium, runs commands as `agent`, does file operations in a helper that runs as `agent`, and drives Chromium over a DevTools pipe only the daemon holds, through a method allowlist. Talks to the page over the console channel (`vm.spawn` with pipes), chosen over vsock because any guest process can connect to a host vsock listener; never over loopback TCP or a unix socket, which guest web pages can reach. Does not depend on the guest's Node.js or Python. Protocol: [`protocol/GUEST-AGENT.md`](../protocol/GUEST-AGENT.md). |
| Image tool (`cmd/sandboxer-image`) | Go | Builds the guest image: Debian 13 (pinned snapshot) + Chromium (Debian package) + Python 3 / pip / venv + Node.js / npm + display stack + guest agent. Outputs an EROFS image labelled `kwroot`, a chunk hash list, a package manifest and the source bundle. |
| Page and admin console (`web/`) | Svelte 5 + TypeScript | The sandbox page boots unkernel, shows the guest display, forwards mouse, keyboard and IME text, runs the launch round trip, talks to the host, keeps per-user disks, caches image chunks. The admin console is served by the server. |
| `protocol/` | JSON Schema | Host protocol: message reference and JSON Schemas, versioned. |
| `sdk/` | TypeScript | Reference host library. |
| `examples/minimal-host/` | TypeScript | Smallest working host, used by the end-to-end tests. |

### Stack

- Go for everything that runs outside the user's browser: server, guest
  agent, image tool, tests of those.
- TypeScript only where the code runs in a browser or must call the unkernel
  JavaScript SDK: Svelte components of the page and the admin console, the
  host SDK, the minimal host, browser end-to-end tests.
- No other languages in the repository. Shell is limited to one-line commands
  in CI and documentation.
- UI: Svelte 5, Vite, Tailwind CSS 4, shadcn-svelte (lyra style,
  `--radius: 0`), Fluent UI System Icons, English and Korean strings, theme
  tokens only, strict CSP (`script-src 'self'`, `style-src 'self'`, Trusted
  Types). npm for the JavaScript dependencies.

## Launch and connect

The launch code never travels in a link. The page fetches it from the host
with an OAuth-style round trip, so a link cannot attach someone else's host
account to the user's browser. The messages, fields and limits are specified in
the [host protocol](../protocol/HOST.md).

1. The host opens `https://<sandboxer>/#host=<host-id>` in a new window.
   `<host-id>` must be registered in the [admin console](ADMIN.md), whose entry
   gives the host's `authorizeUrl`, WebSocket URL, public keys and display name.
   The page reads the public part from the sandbox server (`GET /hosts/<id>`).
2. The page creates a random `state`, keeps it in `sessionStorage`, and
   navigates the window to `authorizeUrl?state=…&redirect=<sandboxer origin>`.
3. The host identifies its user from its own first-party session (sign-in if
   needed), issues a one-time code (single use, about a minute), and redirects
   back to `https://<sandboxer>/#host=<id>&code=…&state=…`.
4. The page checks `state`, removes the fragment with `history.replaceState`,
   connects to the host's WebSocket and sends
   `hello { code, protocolVersion, capabilities }`.
5. The host answers
   `welcome { sessionId, subject, displayName, proxyGrant, resumeToken, diskKey, settings }`
   or `reject { reason }`. `subject` is an opaque stable id the host derives
   from its user (for example an HMAC of the user id; never a raw id or email).
6. The page takes a Web Lock named after a hash of (host id, `subject`).
   - Free: boot (or resume) the VM with that user's disk, show
     "host name · displayName", report `ready`.
   - Held by another window: hand the new session to it over a
     `BroadcastChannel`; the running window adopts it (switches its WebSocket
     to the new session) and the new window closes. If the holder does not
     answer within a few seconds, the new window takes the lock over (`steal`).
7. If the WebSocket drops, the page reconnects with `resumeToken` (rotated on
   every use, short-lived). A failed resume ends the session; the host starts a
   new launch.

The page does not rely on `window.opener`. Deployments must send
`Cross-Origin-Opener-Policy` and `Cross-Origin-Embedder-Policy` headers (the
emulator needs cross-origin isolation), so static hosts that cannot set
headers are not supported.

## Security

| Check | How |
| --- | --- |
| The page talks to the real host | Only the `wss://` and `authorizeUrl` of the host's console entry, which must be on the host's allowed origins. TLS proves the server. |
| The session belongs to the user at this browser | OAuth-style round trip with `state`; the host uses its own first-party session. No codes in links. |
| One window per user, no cross-user hand-over | Lock key is (host, `subject`), taken after `welcome`. Hand-over only between windows of the same key. |
| A launch cannot open someone else's data | Disks keyed by (host, `subject`). Database names are hashes of that pair. |
| Only allowed hosts use the proxy | Host-signed JWT, exchanged for a proxy session (see Network). |
| The AI cannot read stored credentials directly | AI commands run as a separate user without `sudo` (no exceptions) and without access to the Chromium profile. Chromium runs as its own user. Only the guest agent holds the DevTools pipe (`--remote-debugging-pipe`); there is no debugging port. The agent sends Chromium a fixed list of methods and refuses cookie, storage, network and arbitrary script methods before anything is written to the pipe. The daemon is root only to start, clean up and start the display; every command and file operation runs as `agent`, the browser's operations as `browser`. The guest tests try each of these from the `agent` account. |
| The user's control is real | While the user has control, the page holds all agent requests, including screenshots and snapshots, until control is handed back. |
| Site logins do not linger | "Keep site logins" is off by default: the browser profile lives in memory and is gone when the session ends. |
| A copy of the page cannot read the data | Browser storage is per origin. |
| Page injection | Strict CSP and Trusted Types; every host-supplied string is treated as text. |

The `Referer` header is not used.

## Network

The development server (`sandboxer dev`) listens on IPv4 loopback and needs no session. The production server (`sandboxer serve`, see the [operations guide](OPERATIONS.md)) opens Wisp and guest DNS only for a proxy session. It ends TLS in one of three ways, chosen with `--tls`: behind a reverse proxy that it trusts only at configured addresses for the client address and scheme (`proxy`, the default), by getting its own certificate from an ACME CA such as Let's Encrypt (`acme`), or from a certificate and key file, for example from a private CA, that it reloads without a restart (`files`). Wisp permits TCP ports 80 and 443 by default and rejects UDP. The upstream proxy, extra blocked ranges, allowed ports and per-session limits below are edited in the [admin console](ADMIN.md) and apply to new Wisp connections without a restart. The proxy sessions below are implemented on both sides: the page trades the host's `proxyGrant` for a session, extends it at half of the remaining time, and puts the session id in the Wisp address and the guest DNS header.

- **Proxy sessions.** Browser WebSockets cannot send headers and the emulator
  keeps one Wisp URL for the whole boot, so a token cannot live in a header or
  be rotated in the URL. Instead:
  1. The host signs a JWT: EdDSA (Ed25519) or ES256, `kid` for rotation,
     claims `iss` (host id), `aud` (proxy id), `sub` (`subject`), `sid`,
     `iat`, `exp` (a few minutes) and `jti`. The proxy pins the algorithms;
     `alg: none` and HMAC are rejected.
  2. The page posts it to the proxy (`POST /sessions`). The proxy verifies it
     offline with the host's public keys from the admin console's store — no
     outbound call — rejects reused `jti`, and returns a random proxy session
     id.
  3. The Wisp URL (`/wisp/<id>/`) carries only that id. One Wisp connection per proxy session; a second attach is refused.
  4. To extend, the page posts a fresh JWT for the same session before expiry.
     Expiry or revocation closes the connection.
  5. Proxy and front-end logs mask session ids in paths and query strings.
- **Egress.** Direct, or through an upstream HTTP proxy (`upstreamProxy`,
  e.g. Squid). With an upstream proxy the server, not the guest, speaks to it:
  for each Wisp stream the server opens a `CONNECT` to the proxy. Guest
  programs need no proxy settings (nothing to set in Chromium, apt, pip, npm or
  curl), and the proxy address and credentials exist only on the server. This
  works with Squid's default configuration (plain HTTP and HTTPS). Destination
  policy is then the upstream proxy's ACL, plus the blocked ranges and name
  rules in our proxy. Basic authentication to the upstream proxy is supported;
  NTLM and Kerberos are not planned yet.
  - Closed-network names: in this mode the server does not resolve names. Guest
    DNS gets an address from the SDK's virtual range, the page maps it back to
    the name, and Wisp carries the **name** in the `CONNECT`, which the proxy
    resolves. Numeric destinations still pass the blocked ranges; names pass the
    server's name rules (single-label names, internal suffixes such as
    `.local` or `.internal`, and names whose last label is a number are
    refused). The rest is the proxy's ACL.
  - Port 80: Squid's default refuses `CONNECT` to it, so the server reads the
    guest's plain HTTP requests and rewrites each into proxy form (absolute URL,
    `Proxy-Authorization`), including the next requests on a keep-alive
    connection. Other ports go through `CONNECT`. A refusal or a `407` closes
    the stream and its reason is logged.
  - Non-HTTP traffic (for example `git` over SSH) does not pass an upstream
    proxy.
- **Blocking (direct egress).** Names are resolved once by the proxy; every
  resulting address is checked and the connection is pinned to it. Blocked:
  loopback, private, link-local, ULA, `0.0.0.0/8`, `100.64.0.0/10`,
  `198.18.0.0/15`, multicast, IPv4-mapped and NAT64 forms of those, cloud
  metadata, the proxy's own addresses and configured customer ranges. Port
  allow-list (25 and other abuse ports closed). UDP off by default.
  Per-session rate and connection limits. Abuse logs without content.
- **Egress identity.** The guest leaves from the proxy's IP. Deployment docs
  warn that external services which trust that IP will see the AI's traffic.

## Display, input and control

- The page fits the guest framebuffer to the window: the window's aspect ratio, the largest size whose area is within one million pixels (unkernel's documented limit), width and height multiples of 8, never below 640 × 400. The size is fixed at boot (a 1440 × 900 window gets 1296 × 768). **Display stack: Xorg on fbdev with evdev input** (chosen in S0:
  all four candidates worked; Xorg fbdev had the shortest click latency).
- IME text (Korean and others) is taken from the browser's composition events
  and delivered into the focused window (S0 path: guest clipboard and paste;
  the user's guest clipboard is restored afterwards). The guest command puts the
  text on the clipboard and reports `ready` once; the page presses Ctrl+V on
  the same evdev keyboard as every other key, because a second keyboard from the
  guest side collided with the modifiers the page holds. The guest owns the
  clipboard itself over the X protocol instead of through `xclip`, because
  `xclip` does not say what an application asked for, so the end of a paste had
  to be guessed from time. With the owner in our hands each selection request
  names its target: the guest answers the format query, serves the text for a
  text format (in INCR parts when it is large) and refuses the rest. A paste
  ends when the text has been served and no request has come for a quiet time
  (format queries count as requests): 0.3 s, or 1.5 s when the text was read
  only once. Chromium reads the text twice when it pastes into a text field
  (the second read follows the first by 60 ms at the median and by 0.3 s at the
  latest in our runs), so a paste that has read it once may only be blocked on
  other work. Ending it then let go of the clipboard under it and the character
  was lost, or the blocked paste woke up during the next paste and took that
  paste's text, so a character came twice. A format query alone does not end a
  paste. There is no pressing the key again: a late text request after a slow
  start gets the text, and never the user's earlier clipboard, which is put
  back only after the text was served. Before the command exits it lets go of
  the clipboard and answers every request the X server had already passed to
  it, because Chromium 156 has no timeout on a selection request, so one
  request that dies unanswered blocks all of its later clipboard reads. It also
  does not wait for the server's reply to each answer and follows each answer
  with a harmless ClientMessage, which it repeats every 20 ms while no request
  comes: with a reply wait after every answer, 1.9% of single-character pastes
  lost the character (xclip 0.7%), without it 0.4%, and with the extra message
  1 in 2,800 (1,400 pastes per run). If no
  application asks for the text before the deadline the paste fails with the
  requested formats and the waiting time in the message and in the guest log. Acceptance
  covers the composition preview, the address bar and no lost, doubled or
  foreign characters under host load.
  Headless tests drive composition through the browser's own IME commands, which
  prove the page's event handling but not a real input method, so the check
  with the real macOS and Windows input methods stays by hand.
- Cmd works as Ctrl in the guest on macOS. In full screen the page asks for
  Keyboard Lock so the browser's reserved shortcuts (Ctrl/Cmd+W, T, N…) reach
  the guest; in a normal window the browser keeps some of them, and the top
  bar says so. The clipboard moves text in both directions. Files go in and
  out through the guest `Downloads` folder (upload by button or drop, download
  from a list that also shows what the guest browser saved).
- The page uses the guest agent for everything except the user's own input: text that keys cannot make (`input.paste`), clipboard reads, files, and the AI's commands and browser operations. The user's own keys, pointer and shortcuts stay on evdev. The AI's `browser.*` operations use DevTools input events inside Chromium and never touch evdev.
- Control is explicit. User input takes control at once; the page shows who
  is in control and lets the user hand it back.
- A hidden or occluded window may be throttled or frozen by the browser
  (Chrome freezes hidden CPU-heavy tabs in Energy Saver). The page reports
  `state: hidden | frozen`, the host applies time limits and resumes, and the
  launch opens a side-by-side popup. Measured in S0.

## Preinstalled software

The AI has no `sudo`, so the software it can use is chosen by administrators:

- **Deployment image.** The deployer lists extra Debian packages (and pip /
  npm packages) in the image build config or in the admin console; they are
  baked into the image (the console's lists are added to the recipe lists by
  `sandboxer-image build --packages-from <data-dir>`). Fastest at start-up. The default set includes Noto CJK and Noto Color Emoji
  (88,449,024 bytes) so Korean, Japanese, Chinese and emoji text draws, and a
  managed Chromium policy turns off browser sign-in and sync.
- **Host list.** A host's administrator keeps a package list on the host;
  `welcome.settings` carries it. The page runs `sandboxer-guest packages
  install` as root before the AI gets control (see Storage), from the
  configured repositories through the proxy, and again after an image update.
  The AI cannot change the list.
- The deployment's admin console edits the deployment list; hosts offer
  their own admin screen for the host list.

## Admin console

Served by the server on its own listener, for the deployment's
administrators; see [Admin console](ADMIN.md) for use. Screens:

- Sign-in: a one-time setup code written to a file in the data directory
  creates the first administrator; the console listens on loopback until an
  address is set.
- Hosts: host id, allowed origins, public keys (`kid`), enabled.
- Preinstalled software: Debian, pip and npm lists for the image build.
- Network: upstream proxy (address, credentials), blocked ranges, allowed
  ports, per-session limits.
- Images: images in the image directory, source bundle status, and builds
  with `--builder docker`.
- Administrators and an audit log of every change and sign-in.

What takes effect when: network settings apply to new Wisp connections right
away. The software lists apply to the next image build. Hosts and keys are
stored and audited, and the signed session exchange (M4, M6) reads them. A host's sign-in and connection addresses are part of its entry; the sandbox server serves them to the page and allows the page to connect to the connection address.

## Image and caching

- The SDK reads the image lazily with Range requests and does not keep it
  between sessions. `web/` adds a service worker chunk cache (OPFS, keyed by
  image hash and chunk index) verified against the image's chunk hash list.
  A chunk that fails verification is downloaded again, and chunks of other
  images are removed. Measured on the headless test profile (final run): a first start
  downloads 253,493,248 bytes of image by the first paint, a second start
  downloads 0 bytes, and a start after one stored chunk is tampered with
  downloads 262,144 bytes in one request (the tampered chunk is rejected and
  fetched again). Other runs of the same test downloaded 254,803,968 bytes on
  the first start and 524,288 bytes after the tampering (two
  requests: the tampered chunk and one more chunk).
- Files read at start-up are laid out first and covered by the prefetch
  header. Images are served from the page's own origin with Range support.
- Chromium gets security updates often. Images are rebuilt on a schedule and
  on Debian security advisories; the page warns when its image is older than
  the newest published one.

## Storage

- Each host user (host id + `subject`) has two data disks in IndexedDB. The
  database names carry a hash of the pair, never the host or user name: a
  **home** disk (`sbx-<pair>-home`) and a **system** disk
  (`sbx-<pair>-system-<image id>`). The pair hash is one function
  (`pairHash`, 16 bytes of SHA-256 over host id and `subject` with their lengths)
  that also names the host window lock and the `data-slot` of the page, so the
  disk names, the window lock and the tests agree. A Web Lock on the pair lets
  one window use the disks at a time. The page keeps it until its guest has
  stopped. A development page waits 4 seconds for it and then reports that the
  sandbox is open elsewhere. A page opened from a host takes the lock over: the
  host flow has already made it the owner, and waiting for a window that does
  not answer would only delay the new window. The old guest may still be
  running, so the disk itself decides who writes: the window that opens a disk
  for the guest writes a new owner mark in the disk's metadata, and every write
  transaction checks that mark in the same transaction. After a takeover the
  old guest's writes fail and nothing it queued is stored, so two guests never
  write one disk. The old window learns that it lost the lock and ends.
- **Where the storage settings come from.** The page reads one launch context.
  From a host it is `welcome` (`diskKey`, `subject`, `displayName`,
  `settings`); without a host it is fixed development values that the tests
  can override. `welcome.settings` carries `keepLogins`, `syncIntervalSeconds`
  (2 to 600, default 15), `diskSizeMiB` (1024 to 65536, default 4096) and
  `packages`; the protocol validates them, so the page uses them as given.
- **Only `/home` persists.** The system disk is named after the image id and
  the page deletes the ones of other images when it starts, so an image update
  never mixes with old system files. Packages installed during a session are
  gone after an image update; user files stay. The page tells the user when the
  server publishes a newer image than the one the page runs.
- **Home disk.** `sandboxer-guest storage open` formats it as ext4 (label
  `sbxhome`) only when its first MiB is all zero. It is a one-shot root command
  the page runs with `vm.exec` before it starts the agent daemon, not a daemon
  operation. A file system it does not recognise or a read
  error is never overwritten; the page shows a "can't open" notice instead.
  Every open runs `e2fsck -p` (and `e2fsck -f -y` if that fails), mounts the
  disk on `/home` and runs `resize2fs` after a size increase. The agent and
  browser homes are mode 700. The browser profile stays in memory under
  `/run` unless the host turns on "Keep site logins" (`settings.keepLogins`,
  off by default), which puts it in `/home/browser`. The page sends the setting
  with the daemon's `session.start` (`keepLogins`), and the daemon, which starts
  Chromium, picks one of its two built-in profile folders; a request never
  carries a path. `storage open --keep-logins` prepares the kept folder (and
  removes a kept profile when the setting is off). The daemon refuses to start
  the browser if that folder is missing, is a link or is not owned by the browser
  account.
- **Sync and crash recovery.** The page calls `vm.sync()` every
  `settings.syncIntervalSeconds` (default 15, range 2 to 600), when the tab
  becomes hidden and before it closes. A killed tab is not a clean shutdown: the
  data up to the last sync survives, the ext4 journal replays on the next open
  and the open check must find a clean file system. The default is 15 seconds
  because that bounds what a crash can lose to a few seconds of typing and
  downloads while an idle guest has nothing to write.
- **Quota.** All hosts share the Sandboxer origin's quota. The page calls
  `navigator.storage.persist()` and, if the browser refuses, marks the storage
  button and says in its tooltip and in the panel that the browser may clear
  the data (no banner covers the guest). The storage panel shows the sandbox disk
  and the browser's `estimate()` usage and offers "Save now" and "Reset
  sandbox". A full sandbox disk (less than 4 MiB available) or a full browser
  quota shows a notice. `settings.diskSizeMiB` caps the home disk: default
  4096 (4 GiB), range 1024 to 65536. IndexedDB stores only written blocks, so
  the cap costs nothing until used. 4 GiB holds downloads, a browser profile and
  installed packages, and stays well below what a browser lets one origin use
  (Chrome allows up to 60% of the free disk). The cap can grow but never shrink.
- **Reset.** "Reset sandbox" asks the user to type their display name, stops the
  VM, deletes every disk of the pair and reloads the page.
- **Host package list.** `welcome.settings.packages` (Debian, pip, npm names)
  goes to `sandboxer-guest packages install`, a one-shot root command the page
  runs after mounting `/home` and before it starts the agent daemon and sends
  `session.start`. It installs what is missing, skips what is installed, and
  installs them again after an image update (the marker lives on the system
  disk). The AI cannot change the list: the command is not a daemon operation,
  so nothing an agent request can reach touches it, and run by the `agent`
  account it refuses ("requires root"). The guest screen stays blank while the
  packages install, because the display starts afterwards.
- **The data disk is encrypted** with a key held by the host (per
  `subject`, sent in `welcome.diskKey`, never stored by the page). A session
  from a host is always encrypted because the protocol always carries a key;
  only a development page can turn encryption off, for the tests' plaintext
  control. Encryption
  is a block-level wrapper in the page: AES-256-GCM per 64 KiB block, a fresh
  96-bit IV on every write, the disk id and block number as additional data.
  The guest kernel has no device-mapper, so dm-crypt is not an option. S0
  measured 1.0–1.17× the plain read and write time. Losing the host key loses
  the disk.
  - **Layout.** Slot 0 is a 4 KiB header: `SBXDISK1`, format version, cipher id,
    block size, a random 32-byte disk id and a metadata block sealed with the
    key, so a wrong key shows before any data is read. Block *i* lives in slot
    *i* + 1. A slot is 68 KiB: the 12-byte IV, the 64 KiB ciphertext and the
    16-byte GCM tag, then zeros up to the 4 KiB boundary. IV and tag sit next to
    the ciphertext, so one IndexedDB record stores all three atomically. The
    overhead is 6.25%. A slot of all zeros is a block that was never written (or
    was discarded) and reads as zeros; blocks of zeros are stored that way.
  - **Keys.** The block key is HKDF-SHA-256 of the host key with the disk id as
    salt and the role (`home` or `system`) as info. It is a non-extractable
    `CryptoKey`. The host key never leaves the page's memory (the decoded bytes are
    wiped once the `CryptoKey` exists; the base64url text stays in the launch
    context for the life of the page). A development page with no host uses a
    fixed key and shows "development only"; with encryption off it keeps the
    same layout without sealing.
  - **Failures.** A wrong key is found from the header before the VM boots and
    the page shows "can't open data" with a recommendation to reset. A changed
    block fails only the read that needs it, with an I/O error in the guest,
    and the neighbours stay readable. Nothing crashes.
  - **Limit.** Per-block authentication stops edits and moving blocks around.
    It does not stop restoring an older copy of a block or zeroing one.
    Defending against that needs a Merkle tree and a host-held counter; it is
    not part of M5.

## User's machine

- Browsers with JSPI. Chrome and Edge 137+ are tier 1. Firefox 153+ (two
  CPUs by default) and Safari 27+ get a tier after S0.
- Memory is set explicitly (the SDK falls back to 512 MiB on devices that
  report 4 GB or less) and the page tells the user when the machine is too
  small. The minimum is stated after S0.

## Licensing and sources

- The copyright notice is in [LICENSE](../LICENSE).
- All of our code is MIT.
- Third-party parts keep their own licences (the unkernel kernel GPL-2.0, its
  SDK MIT, Debian packages, Chromium). Because the page ships GPL-2.0
  binaries, the GPL source obligations below apply to every deployment.
- The page links to the sources of the exact version it runs (our code and
  the third-party source bundle).
- Complete corresponding source for what the page ships: the unkernel source
  at the pinned version, the Linux tarball and patches, busybox source, the
  build scripts, and Debian source packages for the exact versions in the
  image (stored once per package version and referenced by manifest).
  `/usr/share/doc/*/copyright` stays in the image.
- Every deployment distributes GPL-2.0 binaries to its users. On-premises
  bundles ship the source bundle (or a written offer kept for three years);
  a link to GitHub is not "equivalent access" on a closed network.
- Outside contributions are accepted under MIT (inbound = outbound) with a
  Developer Certificate of Origin sign-off.
- No public deployment before M6.
- unkernel is pre-release and its worker mode is experimental: the version is
  pinned, its source archived with each release, and upstream changes are
  tracked.

## Guest agent

- **Channel.** The page starts `sandboxer-guest agent` as root with `vm.spawn` and pipes. A vsock listener on the host side accepts connections from any guest process, including the AI's commands; the spawn pipes belong only to the daemon, so nothing in the guest can reach it.
- **Accounts.** The daemon uses root to start the display server, clean up and reap. Commands get `agent`'s uid and gid, no supplementary groups, a new process group and a clean environment. File operations run in a helper that refuses to run as root, so the kernel decides each permission. Chromium, `~/Downloads`, pasting and clipboard reads belong to `browser`.
- **Browser.** Operations are high level: tabs, navigation with load waits, screenshots, a page summary read from the accessibility tree (no script runs in the page), clicks and typing by reference or point, key chords, scrolling and field filling. `fill` selects and replaces through input events, so frameworks see real events and Korean text works.
- **Restart.** A daemon that dies fails the requests in flight and is started again; the new daemon kills commands the dead one left and starts a new browser, so open tabs are lost. The page gives up after repeated crashes and reports the reason.
- **Checks.** Go unit tests cover the frame codec, the allowlist, command timeouts, kills and output caps, path handling and the browser operations against a fake DevTools peer. A Node 24 test boots the image with the pinned SDK and drives every operation through the page's client. A Go probe built for the guest runs as `agent` and prints a table of the attempts it makes on the browser account, the profile, `/proc`, ptrace, `pidfd_getfd`, TCP debugging ports and `sudo`; any success fails the test.

## Known limits

- The guest agent does not hold requests itself. The page holds them (the request gate, `web/src/host/gate.ts`): while the user has control, new agent requests, including screenshots and reads, wait in arrival order and run when control is handed back. A request already running when the user takes control keeps running and is not paused.
- A window cannot be made hidden or frozen in headless Chromium, so the tests drive the page's hidden and frozen handling with the same document events the browser sends; a window the operating system really freezes was not measured here.
- Background processes a command leaves behind keep running until the daemon next starts, which kills them, or the guest stops. A timeout or kill ends the command's whole process group.
- Files move through the guest agent as base64 inside JSON frames, which costs a third more bytes on the console channel than the raw pipes the page used before.

- `python3 -m venv` did not finish within three minutes in the emulator.
- Wisp carries no half-close.
- Sites that block virtual or emulated browsers stay blocked.
- The sync before a tab closes is best effort: a closing page cannot wait for
  IndexedDB, so the interval bounds what a crash or a close can lose.
- Chromium writes its cookie store about every 30 seconds. With "Keep site
  logins" on, a login made in the last half minute before the tab is killed
  may be missing at the next start.
- Disk encryption does not detect an older copy of a block or a block set to
  zero (see Storage).

## S0 results (browser tab, Chromium 157, 4 guest CPUs, 3 GiB)

| Measure | Result | Pass number |
| --- | --- | --- |
| Guest Chromium first paint, image with Chromium baked in | 17.2 s first, 14.3 s repeat (apt install instead: 290 s) | ≤ 20 s on repeat start |
| Image bytes on repeat start | 253 MB (no chunk cache yet) | ≤ 10 MB (M2) |
| Tab memory with a heavy page | 2.0 GB | ≤ 2.5 GB |
| Click latency, Xorg fbdev | 137 ms median | ≤ 200 ms |
| Longest stall, hidden window with a Web Lock | 21–27 s (Energy Saver always on; 211–269 s without the lock) | ≤ 30 s, to be re-measured one guest at a time with a visible control |
| 1 GB written to IndexedDB and synced | 33.9 s | — |

The hidden-window figures were taken with six guests running at once and no
visible control, so absolute stalls are not yet attributable. Firefox and
Safari were not measured.

The first development UI measured pointer-down to an address bar focus repaint at 462.5 ms (light), 609.3 ms (dark) and 238.0 ms (narrow), one sample per layout. The S0 median above measured a guest button changing color.

Using the same twelve-click button test in a 1440 px viewport, the original UI measured 199.4 ms at 1200 × 800. Two runs of the revised display measured 167.9 and 168.5 ms at 960 × 640 with the same four guest CPUs and 3072 MiB of memory.

M2 restores the guest size to the window (the largest size within one million pixels) and measured the same twelve-click test again with four guest CPUs and 3072 MiB. Each figure is one run's median in milliseconds, three runs per window size on a quiet host:

| Window | Guest size | Click median per run | Animation changes in 5 s |
| --- | --- | --- | --- |
| 960 × 684 | 960 × 640 | 121.3, 95.9, 99.6 | 162, 165, 162 |
| 1200 × 844 | 1200 × 800 | 136.9, 140.3, 189.0 | 109, 112, 112 |
| 1440 × 900 | 1296 × 768 | 128.2, 103.0, 170.4 (full-suite runs: 101.1, 178.5) | 104 to 105 |

A single run changes a lot (127.9 to 227.1 ms at 1296 × 768 across runs, the high end while the host was busy), so compare the spread, not one number. No structural reduction of the click latency was found. What was measured: the page path from input to the next drawn frame is short; Chromium flags, the Chromium window size, how often the page asks for frames and the Xorg shadow framebuffer did not change the guest's frame rate; the guest CPUs were idle. The guest draws about 33 frames a second at 960 × 640 and about 21 to 22 at one million pixels, so frames per second times pixels stays near 20.5 million pixels a second, which points at the guest's frame production, not at the page. A smaller guest size is the only lever found.

## M5 results (storage, Chromium 157, headless)

The full storage suite ran three times on the final build on a host that was also running other work. The table gives the last run and the range over the three runs; each value is one measurement, not a median.

| Measure | Last run | Range over three runs |
| --- | --- | --- |
| First disk creation, system / home (encrypted; the system disk includes filling it from the 547-block template) | 12 ms / 1 ms | 12–13 ms / 1 ms |
| Reopening an existing disk, system / home | 1 ms / 0 ms | 1 ms / 0 ms |
| Start to Ready, same image, host package already installed | 3.1 s | 1.9–3.1 s |
| First start with one host package installed by `packages install` | 24.6 s | 22.1–24.6 s |
| Start after an image update (home kept, system layer new, package installed again) | 29.2 s | 23.5–29.2 s |
| 1,000,000,000 bytes written in the guest and synced, encryption on | 13.7 s (5.7 s write, 8.0 s sync) | 10.4–13.7 s (an earlier run: 13.5 s). S0 measured 33.9 s for the same size with the SDK's own IndexedDB disk and no encryption |
| The same file read and hashed, warm / after reopening the page | 3.9 s / 13.8 s, hash unchanged | 3.9–4.1 s / 10.0–13.8 s |
| Stored for that file | 15,353 records, 1,068,994,560 bytes | 15,350–15,353 records (6.25% block overhead; the rest is file system data) |
| Plaintext marker in IndexedDB records and browser files | 0 of 114 records and 0 files; unencrypted control: 46 of 116 records and 1 file | same |
| Killed browser after a save | files up to the save present, `e2fsck -fn` clean | same |

The numbers are logged by `web/test/storage.spec.ts`. The cold read includes AES-GCM opening of about 15,000 blocks and IndexedDB reads. No run with encryption off was timed, so the encryption share of the write time is not separated here; S0 measured 6.4 s plain against 7.4 s encrypted for 256 MB at the block layer, which is the only comparison available.

## Milestones

| # | Milestone | Done when |
| --- | --- | --- |
| S0 | Browser-tab spike (go / no-go): the official Debian image plus Chromium, in a Chrome tab (worker mode, 4 CPUs) | Recorded: tab memory, time to first page, download on first and repeat start, 1 GB IndexedDB write, disk encryption cost, display path chosen, Korean text path, a hidden and an occluded window over 10 minutes. Pass numbers agreed before M1. |
| M0 | Repository skeleton: LICENSE, README, CONTRIBUTING, SECURITY, third-party notices, Go module and npm workspace, CI | CI green |
| M1 | Image pipeline (Go) with chunk hashes, manifest and complete source bundle | Image boots under the unkernel CLI; `python3`, `node`, `npm`, `chromium` run; sizes recorded |
| M2 | Web page: boot, display, input, IME, shortcuts, clipboard, files, chunk cache, COOP/COEP, CSP | Headless e2e boots and types into a page inside; manual IME check passes on macOS and Windows; repeat start uses the cache |
| M3 | Guest agent: separate AI user, DevTools pipe, tools | Protocol-level tests for exec, files and browser pass; the AI user cannot read the Chromium profile |
| M4 | Protocol, SDK, minimal host: launch round trip, (host, subject) lock and hand-over, disk keying, resume, control, proxy session exchange (development proxy) | e2e through the minimal host; a link with a foreign code is refused; same host and different users at once get separate windows and disks; hand-over and resume work |
| M5 | Storage: persistence scope, sync, crash recovery, reset, quota, image update | Reopening restores `/home` and (if kept) logins; an image update keeps `/home` and drops the old system layer; killing the tab loses no synced data |
| M6 | Proxy hardening, upstream proxy, deployment artifacts, release workflow with source bundles, security review | Proxy rejects missing, forged, expired and reused JWTs; blocking tests (ranges, rebinding, ports) pass; works through Squid; a release produces image, hashes, manifest and sources |
| M7 | Admin console (screens above) | Every setting above is editable in the console and takes effect without a restart (software lists with the next image build); changes are audited |

## Not planned

Syncing a sandbox across devices, several users sharing one sandbox, mobile
layouts, anti-bot evasion.

## Open questions

- Hidden-window re-measurement (one guest at a time, visible control).
- Firefox and Safari tiers.
