<p align="center"><b>English</b> · <a href="README.ko.md">한국어</a></p>

# SDK

`@sandboxer/sdk` is the reference host library for Node servers. It answers the sandbox page's launch round trip, owns the WebSocket, derives the opaque `subject` and the disk key, signs proxy grants, and gives the host a `Session` to run commands, files and browser actions in the user's sandbox. It implements the [host protocol](../protocol/HOST.md); a host in another language can implement that document directly.

The package ships TypeScript source (`exports: ./src/index.ts`) and needs Node 24 or later, which strips types by itself. Its only runtime dependency is [`ws`](https://github.com/websockets/ws). The [minimal host](../examples/minimal-host/README.md) is a complete example.

## Set up

Register the host in the [admin console](../docs/ADMIN.md): an id, the exact origin the page is opened from, the **sign-in address** (your authorize route), the **connection address** (your WebSocket route) and the public key of the signing key.

```ts
import { readFileSync } from 'node:fs';
import { createServer } from 'node:http';
import { AuthorizeError, createHost } from '@sandboxer/sdk';

const host = createHost({
  hostId: 'docs-site',                                  // the id registered in the console
  sandboxOrigins: ['https://sandbox.example.com'],      // where your users open the sandbox
  subjectSecret: process.env.SUBJECT_SECRET!,           // 32 bytes or more; derives subject
  diskKeySecret: process.env.DISK_KEY_SECRET!,          // 32 bytes or more; derives the disk key
  signing: { kid: 'docs-2026', privateKey: readFileSync('signing-key.pem') }, // Ed25519 or P-256
});

const server = createServer(app);                       // your HTTP server
host.attach(server, { path: '/sandbox/ws' });           // the connection address

// The sign-in address: GET /sandbox/authorize?state=…&redirect=…
function authorize(request, response) {
  const user = signedInUser(request);                   // your own sign-in
  if (!user) return redirectToSignIn(response);
  try {
    const location = host.authorize({
      user: { id: user.id, displayName: user.name },    // the id never leaves your server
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

Open the sandbox from your page with `window.open('https://sandbox.example.com/#host=docs-site', '_blank')`. When the page has booted, the host gets a session:

```ts
host.on('session', (session) => {
  session.on('ready', async () => {
    const out = await session.exec({ shell: 'uname -a' });
    console.log(out.stdout.toString());
  });
});

// or, from a request of your own:
const session = host.sessionForUser(user.id);
await session?.whenReady({ timeoutSeconds: 120 });
await session?.files.write('/home/agent/notes.txt', 'hello');
const shot = await session?.browser.screenshot();       // { data: Buffer, width, height }
```

## `createHost(options)`

| Option | Meaning |
| --- | --- |
| `hostId` | The id registered in the console (lowercase letters, digits, hyphens). |
| `sandboxOrigins` | Origins of the sandbox page. The WebSocket `Origin` and the authorize `redirect` must match one exactly. |
| `subjectSecret`, `diskKeySecret` | Secrets of at least 32 bytes. Changing `subjectSecret` changes every user's subject; losing `diskKeySecret` loses access to disks encrypted with it. Keep them apart. |
| `signing` | `{ kid, privateKey }` for Ed25519 or P-256 (PEM or Node key object). Register the public key with the same `kid`. |
| `proxyAudience` | The server's `--proxy-id`. Default: the host name of the first sandbox origin. |
| `codeTtlSeconds` (60), `proxyGrantTtlSeconds` (300), `resumeGraceSeconds` (120), `pingIntervalSeconds` (20) | Timing. |
| `settings(user)` | Per-user [settings](../protocol/HOST.md#settings), such as `{ packages: { pip: ['pandas'] }, keepLogins: true, syncIntervalSeconds: 10 }`. A value outside its range makes the `welcome` invalid and the session is refused. The AI cannot change them. |
| `log(level, message, fields)` | Replaces the default `console` logging. Messages carry reasons, never codes or tokens. |

`host.authorize({ user, state, redirect })` returns the address to send the user back to (302). It throws `AuthorizeError` (`invalid_state`, `invalid_redirect`) for a request it will not answer. `host.attach(server, { path })` serves the WebSocket; `host.handleUpgrade` is the same for a router of your own. `host.sessions()`, `host.sessionForUser(id)`, `host.on('session', …)` and `host.close()` complete the host.

## `Session`

| Member | Meaning |
| --- | --- |
| `id`, `subject`, `user`, `settings`, `createdAt` | Identity of the session. `subject` is the opaque name; `user` is what you gave `authorize`. |
| `whenReady({ timeoutSeconds?, signal? })` | Resolves when the guest accepts requests. |
| `exec(args, { onStdout?, onStderr?, signal?, waitSeconds? })` | Runs `{ argv }` or `{ shell }` as the `agent` account and returns `{ exitCode, stdout, stderr, … }`. |
| `files.read`, `write`, `list`, `stat`, `mkdir`, `remove`, `rename` | File operations. `write` splits bodies above 4 MiB. |
| `browser.tabs`, `newTab`, `closeTab`, `activateTab`, `navigate`, `back`, `forward`, `reload`, `screenshot`, `read`, `click`, `type`, `fill`, `key`, `scroll` | Browser operations. `read` lists text and controls with `ref`s that `click` and `fill` take. |
| `request(op, args, options)` | Any operation of the protocol, for what the helpers do not cover. |
| `control`, `visibility`, `connected`, `isReady`, `isClosed` | Current state: who controls (`user` or `agent`), whether the window is `visible`, `hidden` or `frozen`. |
| `waitForAgentControl({ timeoutSeconds? })` | Resolves when the user gives control back. Requests need no such wait: the page holds them while the user has control and runs them in order afterwards. `waitSeconds` limits how long you wait. |
| `proxyGrants` | Set to `false` to stop extending the user's network access; it ends when the last grant expires. |
| `close(reason?)` | Ends the session. The page stops the guest and says so. |
| events | `ready`, `state`, `control`, `connected`, `disconnected`, `closed` (`{ reason, by }`). |

Failures reject with `SandboxError`; `code` is one of the protocol's [error codes](../protocol/HOST.md#requests). A request in flight when the connection drops ends with `connection_lost`; send it again if you still need it. When the same user opens the sandbox again, the earlier session closes with reason `superseded`.

## What the SDK keeps from you

The `subject` is an HMAC of the user id under `subjectSecret`; the disk key comes from `diskKeySecret` with HKDF per (host, subject); neither contains the user id or e-mail. Codes work once and for a minute; resume tokens work once and change at each use; none of them, nor proxy grants, appear in the SDK's log lines. The formulas are in the [protocol](../protocol/HOST.md#deriving-subject-diskkey-and-sid).

## Checks

`npm run test:unit` runs the SDK tests (`sdk/test/`): key derivation, grant signing and verification, the code and resume rules, request flow and cancellation, control and visibility reports, newer sessions replacing older ones, and the protocol tables against the schema. `npm run check` type-checks the package.
