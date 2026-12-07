<p align="center"><b>English</b> · <a href="GUEST-AGENT.ko.md">한국어</a></p>

# Guest agent protocol (internal, version 1)

> **This is not the host protocol.** The public protocol between a host application and the sandbox page (launch, control, proxy session) is described in [`HOST.md`](HOST.md). The guest agent protocol is internal: it is spoken only between the sandbox page and the daemon `sandboxer-guest agent` inside the guest, both shipped together in one release. It may change between releases; the version number below changes with it, and the page refuses a daemon that speaks another version. Host applications do not use it.

Machine-readable form: [`guest-agent.v1.schema.json`](guest-agent.v1.schema.json) (JSON Schema 2020-12, with the operation table under `x-ops`). A Go test keeps the schema and the daemon in step: version, frame limits, the list of operations and the error codes.

## Channel

The page starts the daemon once, as root, with `vm.spawn("/opt/sandboxer/bin/sandboxer-guest", ["agent"], { pty: false, user: "root" })`. The daemon reads frames from standard input and writes frames to standard output. Standard error carries one log line per event; the page shows a summary of it in the browser console and keeps the last lines when the daemon exits.

The console channel was chosen over vsock. A vsock listener on the host side can be connected to by any guest process, including the AI's commands. The pipes of a `vm.spawn` process are held only by the process the page started, so no guest account other than root can reach the daemon. The daemon opens no TCP or unix socket in the guest.

Order at start-up: before the page starts the daemon it runs two one-shot root commands with `vm.exec`, `sandboxer-guest storage open` (mounts the data disk on `/home`) and, if the host listed packages, `sandboxer-guest packages install`. Only then does it start the daemon and send `session.start`. These two commands are deliberately not daemon operations: the operation list in `hello` is everything a page of the agent (and so anything the page forwards) can ask for, so keeping disk and package management out of it means no request of the agent can change the package list or the home disk. They run before control passes to the agent.

When the daemon exits (crash, kill, protocol error) every request in flight ends with the local error `exited`; nothing is sent again. The page starts a new daemon and asks it for `session.start`, which keeps the display server if it is still running and starts a new browser (the browser exits with its DevTools pipe, so its tabs are lost). A daemon that finds commands of the agent account left by its dead predecessor kills them. The page does not start a seventh daemon within one minute; it reports the reason instead.

## Frames

A frame is a 4-byte big-endian length followed by that many bytes of UTF-8 JSON (one object). The length is 1 to 4,194,304. An empty or longer frame ends the connection; a frame that is not valid JSON is dropped and logged. Binary data travels as base64 in chunks of at most 49,152 raw bytes.

| Direction | `t` | Fields | Meaning |
| --- | --- | --- | --- |
| daemon to page | `hello` | `version`, `agent`, `ops`, `limits` | First frame. The page checks `version`. |
| page to daemon | `req` | `id`, `op`, `args` | Starts an operation. `id` is a new positive integer. |
| page to daemon | `in` | `id`, `data` or `eof` | A piece of the request's input stream. |
| page to daemon | `cancel` | `id` | Stops a running request; it still ends with `res`. |
| daemon to page | `evt` | `id`, `name`, `data` | Progress: `started`, `stdout`, `stderr`, `data`, `credit`, `ready`. |
| daemon to page | `res` | `id`, `ok`, `result` or `error` | Ends the request, exactly once. |

Requests run concurrently; their frames interleave. Frames of an unknown type are dropped and logged. Unknown fields in `args` are refused (`bad_request`), so a typo cannot silently change what a request does.

### Flow control

Output flows as `evt` frames; the daemon writes as fast as the page reads the console stream. Input is limited by credit: for operations with an input stream the daemon first sends `credit` (`inputWindow`, 262,144 bytes), the page sends at most that many bytes in `in` frames, and the daemon sends `credit` again as it consumes them. Input beyond the credit ends the request with `protocol`. This keeps a multi-megabyte upload from filling the console channel while a small request, such as a click, waits behind it.

## Accounts

| Account | What runs as it |
| --- | --- |
| root | The daemon itself, and only for starting and cleaning up: starting the display server, killing leftover processes of a dead daemon, and reaping children. |
| `agent` | Every `exec.start` command and every `files.*` operation. Commands get the account's uid and gid, no supplementary groups, a new process group and a clean environment (`HOME`, `USER`, `LOGNAME`, `SHELL`, `PATH`, `LANG`, `TERM` plus the request's `env`). File operations run in a helper process started with the same credential (`sandboxer-guest fs-helper`), which refuses to run as root, so the kernel decides every permission. |
| `browser` | Chromium, `downloads.*`, `input.paste` and `clipboard.read`. These need the display server's authority file and `~/Downloads`, which belong to this account. |

The daemon never turns an `agent` or `browser` request into a root action. An account without an unprivileged identity makes its operations fail instead of running as root.

## Operations

`args` are objects; unknown fields are refused. Results are objects. Ordering of fields is not significant.

| Operation | Args | Result and events |
| --- | --- | --- |
| `session.start` | `url?`, `keepLogins?` | Starts the display server and the browser if they are not running. `{display, browser, browserPid}`, each of `started` or `running`. `keepLogins` (default false) picks where Chromium keeps its profile: false puts it in memory under `/run` and it is gone when the session ends; true puts it in the browser account's home on the data disk (`/home`) so site logins survive a restart. The request never carries a path: the daemon has the two locations built in. The folder is made by the page's earlier `sandboxer-guest storage open --keep-logins`; if it is missing, is not a folder (a link counts) or is not owned by the browser account the request fails (`not_found` or `io_error`) and no browser starts. A browser that is already running keeps its profile. |
| `session.status` | | `{display, browser, browserPid?}` |
| `exec.start` | `argv` or `shell`, `cwd?`, `env?`, `input?`, `inputBase64?`, `stdin?: "pipe"`, `timeoutSeconds?`, `maxOutputBytes?` | Events `started{pid}`, `stdout{data}`, `stderr{data}`, `credit`. Result `{pid, exitCode, signal, timedOut, truncated, killed, durationMs, stdoutBytes, stderrBytes}`. `shell` runs `/bin/sh -c`. A timeout or kill ends the whole process group with SIGKILL. Output past the cap is dropped and `truncated` is set; the command still runs to its end. At most 8 commands run at once (`busy`). |
| `exec.kill` | `target`, `signal?` | `target` is the request id of the `exec.start`. `{signaled}`; false if it had ended. |
| `files.read` | `path`, `offset?`, `length?` | Events `data`. Result `{size, bytes, eof}`. |
| `files.write` | `path`, `mode?`, `disposition?: overwrite\|create\|append`, `parents?` | Input stream is the body. Result `{bytes, size}`. |
| `files.list`, `files.stat`, `files.mkdir`, `files.remove`, `files.rename` | `path` (and `limit`, `follow`, `mode`, `parents`, `recursive`, `from`, `to`, `overwrite`) | Entries are `{name, type, size, mode, modified, target?}`. |
| `downloads.list`, `downloads.put`, `downloads.get` | `name`, `size` | The browser account's `~/Downloads`. A name that exists gets a number. A refused name fails with `invalid_path`, and a file that does not fit (the upload limit, or 64 MiB of disk kept free) with `too_large`; `downloads.get` of a name that is not there fails with `not_found`. |
| `input.paste` | | Input stream is the text. The guest becomes the clipboard owner itself and sends `ready` once, when the page should press Ctrl+V on the guest keyboard. It knows what each application asks for: it answers the format query and serves the text for the text formats (`UTF8_STRING`, `text/plain;charset=utf-8`, `text/plain`, `TEXT`, `STRING`; larger text goes in INCR parts) and refuses other formats. The request ends after the text was served and a quiet time passed since the last request (a format query counts as a request; 0.3 seconds, or 1.5 seconds when the text was read only once, because a text field reads it twice and a paste that read it once may only be blocked), and then puts back what the user had copied. Before it ends the guest lets go of the clipboard and answers every request the X server had already passed to it, because an application may wait for each answer without a timeout (Chromium 156 does) and a request that is never answered blocks its later clipboard reads. An application that asked only for the formats does not end it, and the page never presses the key again. When no application asks for the text before the deadline (5 seconds plus 1 second per MiB) it fails with `io_error`, a message that lists the requested formats and the waiting time, and the earlier clipboard is left as is. The same list goes to the guest log. |
| `clipboard.read` | | Events `data`: the text on the guest clipboard. |
| `browser.tabs.list`, `.new`, `.close`, `.activate` | `url?`, `tab` | Tabs are `{id, url, title, active}`. `close` waits until the tab is gone and returns `{closed}`. |
| `browser.navigate`, `.back`, `.forward`, `.reload` | `url`, `tab?`, `waitUntil?`, `timeoutSeconds?` | Waits for the main frame's lifecycle event (default `load`, 30 seconds). `{tab, url, title, loaded}`. |
| `browser.screenshot` | `tab?`, `clip?` | Events `data`; result `{format: "png", bytes, width, height}`. |
| `browser.read` | `tab?`, `maxNodes?` | Visible text, links, buttons and inputs from the accessibility tree, in document order, with `ref`s (`e<number>`). No script runs in the page. |
| `browser.click` | `ref` or `x`,`y`, `button?`, `clickCount?` | Scrolls the element into view and clicks its center. |
| `browser.type`, `browser.fill` | `text`, `ref` | `type` sends text as input events (Korean, emoji and any other script work); `fill` selects the old content and replaces it. |
| `browser.key` | `key` | `Enter`, `ArrowDown`, `Control+A`, `Control+Shift+Z`, `Shift++`. |
| `browser.scroll` | `ref` or `deltaX`,`deltaY` | |

Operations that act on a tab bring it to the front first, so input and screenshots hit a visible page.

## Browser safety

Chromium runs with `--remote-debugging-pipe`. The two pipe ends are passed to the child as descriptors 3 and 4 and are held by the daemon only; there is no `--remote-debugging-port`. The daemon does not forward DevTools messages. It sends a fixed set of methods, each checked before it is written to the pipe:

- Only these methods are used: `Browser.getVersion` (the start-up handshake), `Target` (list, attach, create, close, activate), `Page` (navigate, history, screenshot, lifecycle, layout), `Accessibility.getFullAXTree`, `DOM` (focus, scroll into view, content quads), `Input`, and one fixed `Runtime.evaluate` of `document.visibilityState` to find the tab in front.
- `Network`, `Storage`, `DOMStorage`, `IndexedDB`, `CacheStorage`, `Fetch`, `Debugger`, `Security`, `Extensions`, `Browser.*` setters and any other method are refused, including every cookie method. Any other `Runtime.evaluate` expression is refused.
- Navigation and new tabs accept `http`, `https`, `file` and `about:blank` only. `javascript:`, `data:`, `chrome:`, `devtools:`, `view-source:` and `blob:` are refused.
- No operation reads cookies, local storage, session storage or page scripts. `browser.read` returns what the page shows.

Refused requests end with `not_allowed` and write nothing to the pipe. The operation list in `hello` is the complete set of things a page of the agent can ask for; a name outside it is `unknown_op`.

## Errors

`error` is `{code, message}`. The message is an English sentence with the real reason: the kernel's error text and the path for files, the browser's message for browser errors.

| Code | Meaning |
| --- | --- |
| `bad_request` | Invalid or unknown arguments. |
| `unknown_op` | The operation does not exist. |
| `busy` | The concurrency cap is reached. |
| `not_found`, `exists`, `is_directory`, `not_directory`, `invalid_path` | File and tab lookups. `exists` also covers a directory that is not empty. |
| `permission_denied` | The kernel refused the account. |
| `too_large` | A read, a text or a line beyond its limit. |
| `io_error` | Another file system or helper failure. |
| `timeout`, `cancelled` | The request's time ran out, or it was cancelled. |
| `protocol` | Input beyond the credit or a bad frame sequence. |
| `exec_failed` | The command could not be started. |
| `browser_unavailable`, `browser_error` | No browser is running, or Chromium refused. |
| `not_allowed` | Refused by the allowlist (method or URL scheme). |
| `stale_ref`, `not_visible` | An element reference no longer exists, or the element has no box. |
| `internal` | A bug. The daemon logs it with a stack. |

`exited` is not sent by the daemon: the page's client uses it for requests that were in flight when the daemon stopped.

## Logging

A command is logged when it starts and when it ends (pid, account, exit status, signal, time). Every request that fails is logged with its id, operation, error code and message (a warning for coded failures such as a refused path, an error for internal failures and panics). Start-up, display and browser start and exit, and every dropped frame are logged too. The same lines go to standard error and to `/run/sandboxer-agent/agent.log` (root only). The page forwards them to the browser console as `Guest agent: …` with the matching level.
