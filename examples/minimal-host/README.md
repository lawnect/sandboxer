<p align="center"><b>English</b> · <a href="README.ko.md">한국어</a></p>

# Minimal host

A small host application that shows the whole path. Its user page has a fake sign-in and one large **Start sandbox** button in the middle that opens the sandbox in a new window; while the sandbox is on, one line under the button says whether the AI is using it, you are in control, or the window is disconnected. A separate **Developer tools** page at `/developer` sends commands, file listings and browser actions to the signed-in user's sandbox the way an AI agent would from the host server; the user page does not link to it. It uses the reference [SDK](../../sdk/README.md) and the [host protocol](../../protocol/HOST.md). It is an example: the sign-in takes any user name and keeps no passwords.

## Run it

You need Node 24, Go 1.26 and a guest image (see the [image recipe](../../image/README.md)). From the repository root, after `npm ci`:

```sh
npm run dev -w examples/minimal-host -- --image-dir "$IMAGE_OUT"
```

One command builds the sandbox page and server, starts the sandbox server in development mode with an admin console, registers the example host there (with its sign-in and connection addresses and a freshly generated signing key), and starts the example host. It prints three addresses:

```text
Sandbox page   http://127.0.0.1:18120
Example host   http://127.0.0.1:18122   (open this, sign in with any name, choose Start sandbox)
Admin console  http://127.0.0.1:18121/admin/   (name admin, password …)
```

Open the example host, type a name, choose **Start sandbox**, choose **Confirm** when the new window says that Example Host is asking to use your sandbox, and wait for it to show **Ready**. The host page now shows that the AI is using the sandbox. Then open `/developer` on the example host: run `uname -a`, list `/home/agent`, open an address in the sandbox browser and take a screenshot. Click inside the sandbox window and the top bar says that you have control; the next request from the developer tools waits until you choose **Give back to AI**. Open a second sandbox for the same name and the first window takes it over. Press Ctrl+C to stop everything.

| Option | Meaning |
| --- | --- |
| `--image-dir` | The guest image folder (or `SANDBOXER_IMAGE_DIR`). |
| `--mode dev\|serve` | `dev` (default) is the development server, which needs no network sessions. `serve` is the production server: the guest boots through a proxy session opened with the host's signed grant, which is what a real deployment does. |
| `--port-base` | First of three ports: sandbox page, admin console, example host (default 18120). |
| `--rebuild` | Build the page again even if `web/dist` exists. |

The admin console address shows the host that was registered; its sign-in and connection addresses are the example host's `/sandbox/authorize` and `/sandbox/ws`. In your own deployment you register your host there yourself (see [the operations guide](../../docs/OPERATIONS.md#register-a-host)).

## Run only the host

To point the example host at a sandbox server you already run:

```sh
SANDBOX_URL=https://sandbox.example.com HOST_ID=example-host \
SIGNING_KID=example-1 SIGNING_KEY_FILE=signing-key.pem \
SUBJECT_SECRET=… DISK_KEY_SECRET=… \
npm run host -w examples/minimal-host
```

Register the host in the console with the id, the example host's origin, `…/sandbox/authorize` and `…/sandbox/ws` as the addresses, and the public key that matches `signing-key.pem`.

## How it uses the SDK

| File | Role |
| --- | --- |
| `src/server.ts` | The host: sign-in, `GET /sandbox/authorize` (calls `host.authorize`), the WebSocket (`host.attach`), and the `/api/sandbox…` routes that call `session.exec`, `files.list`, `browser.navigate`, `browser.screenshot`. Each route reaches only the signed-in user's sandbox. |
| `web/` | The user page (`index.html`) and the developer tools (`developer.html`). Text from the server is shown as text only. |
| `src/dev.ts` | The one-command launcher: build, start, register through the admin console's API. |
| `src/cli.ts` | The `dev` and `host` commands. |

## Tests

The host e2e tests in `web/test/host/` drive this host: `npm run test:host` (see the [local commands](../../README.md#checks)).
