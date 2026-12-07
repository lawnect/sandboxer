<p align="center"><b>English</b> · <a href="README.ko.md">한국어</a></p>

# Guest image

From the repository root, set `IMAGE_OUT` to an external directory. The builder needs Go 1.26, curl and a Linux arm64 container engine with the Docker CLI. Source collection uses xz. The SDK boot check uses Node.js 24 and dependencies installed from the root npm lockfile with `npm ci`.

```sh
go run ./cmd/sandboxer-image build --out "$IMAGE_OUT" --level 3
go run ./cmd/sandboxer-image verify --out "$IMAGE_OUT"
node image/test/boot.ts "$IMAGE_OUT/sandboxer-guest-0.1.0-dev.erofs"
SANDBOXER_IMAGE="$IMAGE_OUT/sandboxer-guest-0.1.0-dev.erofs" node --test image/test/agent.test.ts
```

`agent.test.ts` boots the image and drives the guest agent with the page's own client: commands, files, downloads, pasting, the browser operations on a local test page (fill a Korean value, read it back, click, key, scroll, screenshot), daemon restart and shutdown, and the account separation checks. The separation checks run `image/test/probe`, a Go program built for linux/arm64 (set `SANDBOXER_GOARCH` for another architecture and `GO` for the Go command) and run inside the guest as `agent`; it prints one line per attempt it makes against the browser account, the Chromium profile, `/proc/<pid>`, ptrace, `pidfd_getfd`, TCP debugging ports and `sudo`, and the test fails if any attempt succeeds. Set `SANDBOXER_HOME_DISK=1` to run all of it again with a second disk formatted and mounted on `/home` by `sandboxer-guest storage open --keep-logins`, the layout the page uses: the browser then keeps its profile under `/home/browser`, and the separation checks also cover that profile and the refusal of `storage` and `packages` commands run as `agent`.

The builder matches the release's distro entry to the configured name, image ID, size, filename and SHA-256. Pass `--input-cache <directory>` to reuse a read-only base image and content-addressed Debian archives. Missing inputs go into the build's own cache. Both the pinned builder and the extracted guest use HTTPS snapshot sources with archive-keyring signature checks. Each source-index digest must appear in the authenticated InRelease data. The build checks every cached Debian archive against the size and SHA-256 supplied by APT before offline installation.

The CLI cross-compiles itself and the guest launcher as static Linux arm64 executables. The build container runs the image CLI inside the chroot to upgrade packages, apply the installation lists and configure users. Edit `config/packages.txt`, `config/pip.txt` and `config/npm.txt` to select packages. Optional Python tools share a virtual environment under `/opt/guest-python`; npm additions install globally. Debian ships the default set.

The default set includes `e2fsprogs`: `sandboxer-guest storage open` formats the user's home disk with `mke2fs`, checks it with `e2fsck` on every open and grows it with `resize2fs` when the host raises the disk size. The storage test also uses `filefrag` from it.

The image installs Noto CJK and Noto Color Emoji, so Korean, Japanese, Chinese and emoji text draw as real glyphs (the two packages add 88,449,024 bytes to the image). The managed Chromium network policy disables DNS-over-HTTPS and QUIC. A second managed policy turns off browser sign-in and sync, so Chromium never offers to sign in, and saves downloads to the account's `Downloads` folder without asking. Chromium runs as `browser`; the guest agent runs commands and file operations as `agent`. Both accounts have private homes. The SDK's default `user` also lacks sudo. Only root has a sudo rule. The display launcher finds the keyboard and tablet by name, starts Xorg on fbdev with an X cookie and waits for an authenticated X client. The guest agent starts Chromium with a normal window sized from the X display dimensions and a profile in the browser account's private runtime directory.

```text
/opt/sandboxer/bin/sandboxer-guest agent
/opt/sandboxer/bin/sandboxer-guest display start
/opt/sandboxer/bin/sandboxer-guest input text
/opt/sandboxer/bin/sandboxer-guest clipboard read
/opt/sandboxer/bin/sandboxer-guest clipboard hold --since N
/opt/sandboxer/bin/sandboxer-guest files list | put <name> <size> | get <name>
```

The page starts `agent` once as root and talks to it over the console pipes ([protocol](../protocol/GUEST-AGENT.md)). The daemon runs `display start` as root, starts Chromium as `browser` (`session.start`), runs commands and files as `agent`, and runs the last three commands as the browser account on the page's behalf (`input.paste`, `clipboard.read`, `downloads.*`); `fs-helper` is its own helper for file operations and refuses to run as root. `input text` reads text from standard input, becomes the clipboard owner itself over the X protocol (the image has no `xclip`) and prints `ready` once. The page then presses Ctrl+V on the guest keyboard. The command answers every selection request by its target: the format list for `TARGETS`, the text for a text format (`UTF8_STRING`, `text/plain;charset=utf-8`, `text/plain`, `TEXT`, and `STRING` when the text fits ISO 8859-1; large text goes in INCR parts) and a refusal for anything else. It ends after a text request was served and a quiet time passed since the last request (0.3 seconds, or 1.5 seconds when the text was read only once), then lets go of the clipboard, answers every request the X server had already passed to it (an application such as Chromium 156 waits for each answer without a timeout, so one that is never answered blocks its later clipboard reads) and puts back what the user had copied, as a detached process that owns the clipboard until another application takes it. A format query alone does not end it, and nothing presses the key again. If no application asks for the text before the deadline (5 seconds plus 1 second per MiB), it fails with the requested formats and the waiting time on standard error, and does not put the earlier clipboard back, so a very late request cannot paste it by mistake. The requests of a successful paste go to the agent log too. Pressing the key is the page's job, because a second keyboard from the guest side collided with the modifiers the page holds. `clipboard read` prints the guest clipboard as UTF-8 (it reads over the same X connection code, with INCR). `clipboard hold --since N` is the detached owner that `input text` starts to put the earlier text back: it owns the clipboard with that text, unless another application took it after server time `N`, and ends when another application takes it. `files` lists, writes and reads the `Downloads` folder. It writes through a temporary name, refuses unsafe names, never overwrites, and reads only regular files that are not still downloading.

The builder runs mkfs.erofs with label `kwroot` and checks the resulting filesystem with fsck.erofs. The manifest records configuration hashes, image identity, and installed binary and source package versions. Entry `i` in `chunks.json` hashes the bytes starting at `i * chunkSize`, with a short final chunk at EOF. Development uses zstd level 3. Pass `--level 19` for release compression. The CLI serializes build, verify and collection operations in one output directory and publishes SHA256SUMS last.

## Software lists from the admin console

```sh
go run ./cmd/sandboxer-image build --out "$IMAGE_OUT" --packages-from ../sandboxer-data
```

`--packages-from` takes the admin console's data directory. The console keeps its Debian, pip and npm lists as `software/*.txt` files there, and the build adds them to the lists in `config/`. Names are checked again with the console's rules, a name that is already in the recipe is kept once, and a bad list stops the build before it starts. The console runs this same command for its image builds with `--builder docker`.

## Corresponding sources

```sh
go run ./cmd/sandboxer-image sources --out "$IMAGE_OUT" --limit 5
go run ./cmd/sandboxer-image sources --out "$IMAGE_OUT"
```

The first command fetches and verifies a sample of exact Debian source versions and all listed upstream inputs. The second fetches the entire collection. The output index lists all required packages and records the versions verified during this run. The total counts source payload bytes and excludes indexes, metadata and filesystem overhead.

The upstream inputs include Linux, unkernel kernel patches and build scripts, BusyBox and its distribution recipe, and the two display helpers inherited from the base image. Ship the full collection, project source and image recipe with a distributed image. Include corresponding sources and notices for custom pip or npm additions.
