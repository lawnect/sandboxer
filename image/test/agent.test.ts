// 게스트 에이전트 데몬의 프로토콜 수준 시험. 이미지를 고정 SDK로 부팅하고 데몬을 root로 띄운 뒤
// 페이지가 쓰는 것과 같은 클라이언트(web/src/agent)로 exec, 파일, 브라우저 동작과 계정 분리를 확인한다.
// 실행: SANDBOXER_IMAGE=<erofs 이미지 경로> node --test image/test/agent.test.ts
// SANDBOXER_HOME_DISK=1이면 게스트에 두 번째 디스크를 붙여 /home을 데이터 디스크(ext4)로 쓰고, 로그인 유지가 켜진 프로필 자리(/home 안)로
// 브라우저를 띄운다. 실제 배포의 구성이며 모든 시험(계정 분리 포함)이 그 상태에서도 통과해야 한다.
import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, truncateSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { after, before, describe, test } from "node:test";
import { createKernel, domCodeToLinux } from "unkernel/node";
import { AgentClient } from "../../web/src/agent/client.ts";
import { AgentError } from "../../web/src/agent/connection.ts";

const image = process.env.SANDBOXER_IMAGE;
assert.ok(image, "Set SANDBOXER_IMAGE to a built EROFS image");
const launcher = "/opt/sandboxer/bin/sandboxer-guest";
const homeDisk = process.env.SANDBOXER_HOME_DISK === "1";
const keptProfile = "/home/browser/.config/sandboxer-profile";
const memoryProfile = "/run/sandboxer-browser/profile";
const size = { width: 800, height: 600 };
const text = (bytes: Uint8Array) => new TextDecoder().decode(bytes);
const sha = (bytes: Uint8Array) => createHash("sha256").update(bytes).digest("hex");

let vm: Awaited<ReturnType<typeof createKernel>>;
let agent: AgentClient;
const agentLog: string[] = [];
const pagePath = "/opt/sandboxer/share/agent-test/page.html";

const sh = async (command: string, options: { input?: string; timeoutSeconds?: number } = {}) =>
  agent.run({ shell: command, input: options.input, timeoutSeconds: options.timeoutSeconds ?? 60 });
// root나 browser 자격으로 SDK가 직접 돌리는 명령. 에이전트 밖에서 상태를 보는 용도다.
const as = async (user: string, command: string) => {
  const result = await vm.exec("/bin/sh", ["-c", command], { user, signal: AbortSignal.timeout(60_000) });
  return { stdout: String(result.stdout), stderr: String(result.stderr), exitCode: result.exitCode };
};
const code = (error: unknown) => (error instanceof AgentError ? error.code : String(error));
const rejectsWith = async (promise: Promise<unknown>, expected: string) => {
  await assert.rejects(promise, (error: unknown) => {
    assert.ok(error instanceof AgentError, String(error));
    assert.equal(error.code, expected, error.message);
    return true;
  });
};
const spawnDaemon = () => vm.spawn(launcher, ["agent"], { pty: false, user: "root" });
// 페이지와 같이 사이트 로그인 유지(데이터 디스크의 프로필)를 요청에 실어 브라우저를 세운다.
const startSession = (url = "about:blank", options: { signal?: AbortSignal } = {}) =>
  agent.session.start(url, { keepLogins: homeDisk, signal: options.signal ?? AbortSignal.timeout(120_000) });

before(async () => {
  let disks: Array<{ kind: "file"; path: string; snapshot: true }> | undefined;
  if (homeDisk) {
    // 쓰기는 메모리 덮개에 모이고 파일은 그대로다. 1 GiB 희소 파일이 /dev/wdb가 된다.
    const path = join(mkdtempSync(join(process.env.TEST_OUTPUT_DIR ?? tmpdir(), "home-disk-")), "home.img");
    writeFileSync(path, "");
    truncateSync(path, 1 << 30);
    disks = [{ kind: "file", path, snapshot: true }];
  }
  vm = await createKernel({ distro: resolve(image), display: size, cpus: 4, worker: true, memoryMiB: 3072, disks, signal: AbortSignal.timeout(900_000) });
  if (homeDisk) {
    // 페이지가 하는 순서: 에이전트에게 제어를 넘기기 전에 root 명령으로 데이터 디스크를 /home에 붙인다.
    const opened = await vm.exec(launcher, ["storage", "open", "--device", "/dev/wdb", "--keep-logins"], { user: "root", signal: AbortSignal.timeout(300_000) });
    assert.equal(opened.exitCode, 0, String(opened.stderr));
    const state = JSON.parse(String(opened.stdout));
    console.log("storage_open", JSON.stringify({ created: state.created, mounted: state.mounted, fsck: state.fsck?.summary, profileDir: state.profileDir }));
    assert.equal(state.created, true);
    assert.equal(state.mounted, true);
    assert.equal(state.profileDir, keptProfile);
  }
  agent = new AgentClient(spawnDaemon, { log: (level, message) => { agentLog.push(level + " " + message); } });
  await agent.start();
  const started = await startSession("about:blank");
  console.log("session.start", JSON.stringify(started));
  // 게스트 에이전트는 /opt/sandboxer/share/ 아래의 file: URL만 허용하므로 시험 페이지를 root로 그 아래에 배치한다.
  const putPage = async (dest: string, content: string) => {
    const res = await vm.exec("sh", ["-ec", 'umask 022; mkdir -p /opt/sandboxer/share/agent-test; cat > "$1"', "_", dest], {
      user: "root", input: content, signal: AbortSignal.timeout(60_000),
    });
    assert.equal(res.exitCode, 0, String(res.stderr));
  };
  await putPage(pagePath, readFileSync(new URL("./agent-page.html", import.meta.url), "utf8"));
  await putPage("/opt/sandboxer/share/agent-test/page2.html", "<!doctype html><meta charset=utf-8><title>Second page</title><h1>Second</h1>");
}, { timeout: 600_000 });

after(async () => {
  agent?.close();
  if (vm) console.log("guest stopped", JSON.stringify(await vm.stop()));
  const errors = agentLog.filter((line) => line.startsWith("error"));
  console.log("agent log lines", agentLog.length, "errors", errors.length);
  for (const line of errors) console.log("agent error line", line);
  // 붙여넣기마다 게스트가 받은 선택 요청의 순서(요청 대상과 소유자가 쥔 뒤 지난 시간)를 남긴다.
  for (const line of agentLog.filter((l) => l.includes("input.paste"))) console.log("agent paste line", line);
});

describe("profile location", () => {
  test("Chromium runs with the profile folder the session request chose", async () => {
    // 데몬이 고른 자리는 실행 중인 Chromium의 인자에서 읽는다(상태 파일이나 요청 값이 아니라 실제 프로세스).
    const out = await as("root", "for p in $(pgrep -u browser -f remote-debugging-pipe); do tr '\\0' '\\n' < /proc/$p/cmdline | grep -m1 '^--user-data-dir='; done | head -1");
    assert.equal(out.stdout.trim(), "--user-data-dir=" + (homeDisk ? keptProfile : memoryProfile));
    const owner = await as("root", `stat -c '%U %a' ${homeDisk ? keptProfile : memoryProfile}`);
    assert.match(owner.stdout, /^browser [0-9]+/);
  });

  test("with the data disk, /home is that disk and both homes stay private", { skip: !homeDisk }, async () => {
    const mount = (await as("root", "awk '$2==\"/home\" {print $1, $3}' /proc/mounts")).stdout.trim();
    assert.equal(mount, "/dev/wdb ext4");
    const modes = (await as("root", "stat -c '%n %U %a' /home/agent /home/browser")).stdout.trim().split("\n");
    assert.deepEqual(modes, ["/home/agent agent 700", "/home/browser browser 700"]);
    // 에이전트가 쓴 파일이 데이터 디스크에 닿는다.
    await agent.files.write("/home/agent/on-the-data-disk.txt", "x", { mode: 0o600 });
    assert.equal((await as("root", "df --output=source /home/agent/on-the-data-disk.txt | tail -1")).stdout.trim(), "/dev/wdb");
  });

  test("a request cannot choose a profile path", async () => {
    for (const args of [{ profile: "/etc" }, { userDataDir: "/etc" }, { keepLogins: "yes" }]) await rejectsWith(agent.request("session.start", args), "bad_request");
  });
});

describe("hello", () => {
  test("data and ops are announced by version 1", async () => {
    const hello = await agent.start();
    assert.equal(hello.version, 1);
    for (const op of ["exec.start", "exec.kill", "files.read", "files.write", "browser.navigate", "browser.read", "session.start"]) assert.ok(hello.ops.includes(op), op);
    for (const op of hello.ops) assert.doesNotMatch(op, /cookie|storage|evaluate|cdp|script|indexeddb/i, "op " + op + " exposes a forbidden capability");
    assert.equal(hello.limits.maxFrameBytes, 4 << 20);
  });

  test("unknown or forbidden ops are refused by name", async () => {
    for (const op of ["browser.cdp", "browser.getCookies", "browser.cookies", "browser.evaluate", "browser.storage", "Network.getAllCookies", "Storage.getCookies", "Runtime.evaluate", "exec", "files.chmod", "root.exec"]) {
      await rejectsWith(agent.request(op, {}), "unknown_op");
    }
    await rejectsWith(agent.request("exec.start", { shell: "true", asRoot: true }), "bad_request");
    await rejectsWith(agent.request("exec.start", { shell: "true", user: "root" }), "bad_request");
  });
});

describe("exec", () => {
  test("runs as the agent account with a clean environment", async () => {
    const result = await sh("id -un; id -u; env | sort; pwd");
    const out = text(result.stdout);
    assert.equal(result.exitCode, 0);
    assert.match(out, /^agent\n1001\n/);
    assert.match(out, /^HOME=\/home\/agent$/m);
    assert.match(out, /^USER=agent$/m);
    assert.doesNotMatch(out, /XAUTHORITY|DISPLAY|DBUS_SESSION|SANDBOXER/);
    assert.match(out, /\/home\/agent\n$/);
  });

  test("argv, cwd, env, stdin and the exit code", async () => {
    const result = await agent.run({ argv: ["sh", "-c", 'echo "$GREETING" "$1"; cat; exit 3', "x", "한글 인자"], env: { GREETING: "안녕" }, cwd: "/tmp", input: "from stdin" });
    assert.equal(result.exitCode, 3);
    assert.equal(text(result.stdout), "안녕 한글 인자\nfrom stdin");
    await rejectsWith(agent.run({ argv: ["no-such-command-xyz"] }), "not_found");
    await rejectsWith(agent.run({ shell: "true", cwd: "/no/such/dir" }), "not_found");
  });

  test("a timeout kills the whole process group", async () => {
    const started = Date.now();
    const result = await agent.run({ shell: "sleep 300 & echo $! > /tmp/child.pid; sleep 300; wait", timeoutSeconds: 1 });
    assert.equal(result.timedOut, true);
    assert.equal(result.killed, true);
    assert.equal(result.signal, "KILL");
    assert.ok(Date.now() - started < 15_000);
    const pid = text((await sh("cat /tmp/child.pid")).stdout).trim();
    await delay(300);
    assert.equal((await sh(`kill -0 ${pid} 2>&1`)).exitCode, 1, "the background child must be gone");
  });

  test("a running command is killed by id and the group goes with it", async () => {
    let pid = 0;
    const job = agent.exec({ shell: "sleep 300 & sleep 300; wait" }, { onStarted: (p) => { pid = p; } });
    await delay(1000);
    assert.ok(pid > 0);
    assert.equal(await job.kill(), true);
    const result = await job.done;
    assert.equal(result.killed, true);
    assert.equal(result.timedOut, false);
    assert.equal(result.signal, "KILL");
    await delay(300);
    const left = text((await sh("ps -eo pid,args | grep '[s]leep 300' | wc -l")).stdout).trim();
    assert.equal(left, "0");
    assert.equal(await job.kill(), false, "killing a finished command does nothing");
  });

  test("output is streamed as it arrives", async () => {
    const stamps: number[] = [];
    const job = agent.exec({ shell: "echo one; sleep 1; echo two" }, { onStdout: () => stamps.push(Date.now()) });
    await job.done;
    assert.equal(stamps.length, 2);
    assert.ok(stamps[1] - stamps[0] >= 700, "the first line must not wait for the end of the command");
  });

  test("the output cap truncates and still lets the command finish", async () => {
    const result = await agent.run({ shell: "head -c 3000000 /dev/zero | tr '\\0' x", maxOutputBytes: 1_000_000 });
    assert.equal(result.truncated, true);
    assert.equal(result.stdout.length, 1_000_000);
    assert.equal(result.exitCode, 0);
  });

  test("a large stdin goes through the credit window intact", async () => {
    const data = new Uint8Array(3 * 1024 * 1024).map((_, i) => (i * 13 + (i >> 9)) & 0xff);
    const out: Uint8Array[] = [];
    const job = agent.exec({ shell: "sha256sum | cut -d' ' -f1", stdin: "pipe" }, { onStdout: (b) => out.push(b), input: data });
    const done = await job.done;
    assert.equal(done.exitCode, 0);
    assert.equal(text(Buffer.concat(out)).trim(), sha(data));
  });

  test("concurrent commands are capped", async () => {
    const hello = await agent.start();
    const max = hello.limits.maxExec;
    const jobs = Array.from({ length: max }, () => agent.exec({ shell: "sleep 300" }));
    await delay(1500);
    await rejectsWith(agent.run({ shell: "true" }), "busy");
    for (const job of jobs) await job.kill();
    await Promise.all(jobs.map((job) => job.done));
    assert.equal((await sh("true")).exitCode, 0);
  });
});

describe("files", () => {
  const dir = "/tmp/agent-files";
  test("round trip with Korean names and a multi megabyte body", async () => {
    await agent.files.mkdir(dir, { parents: true });
    const body = new Uint8Array(5 * 1024 * 1024 + 123).map((_, i) => (i * 31 + (i >> 8)) & 0xff);
    const wrote = await agent.files.write(dir + "/큰 파일.bin", body, { mode: 0o640 });
    assert.equal(wrote.size, body.length);
    const read = await agent.files.read(dir + "/큰 파일.bin");
    assert.equal(read.eof, true);
    assert.equal(sha(read.data), sha(body));
    const stat = await agent.files.stat(dir + "/큰 파일.bin");
    assert.equal(stat.size, body.length);
    assert.equal(stat.mode & 0o777, 0o640);
    assert.equal(text((await sh(`stat -c %U:%G:%a '${dir}/큰 파일.bin'`)).stdout).trim(), "agent:agent:640");
    const range = await agent.files.read(dir + "/큰 파일.bin", { offset: 1000, length: 5000 });
    assert.equal(sha(range.data), sha(body.subarray(1000, 6000)));
    assert.equal(range.eof, false);
  });

  test("dispositions, rename, list and remove", async () => {
    await agent.files.write(dir + "/a.txt", "one");
    await rejectsWith(agent.files.write(dir + "/a.txt", "two", { disposition: "create" }), "exists");
    await agent.files.write(dir + "/a.txt", "+two", { disposition: "append" });
    assert.equal(text((await agent.files.read(dir + "/a.txt")).data), "one+two");
    await agent.files.rename(dir + "/a.txt", dir + "/b.txt");
    await rejectsWith(agent.files.stat(dir + "/a.txt"), "not_found");
    const listing = await agent.files.list(dir);
    assert.deepEqual(listing.entries.map((e) => e.name), ["b.txt", "큰 파일.bin"]);
    await rejectsWith(agent.files.remove(dir), "exists");
    await agent.files.remove(dir, true);
    await rejectsWith(agent.files.list(dir), "not_found");
  });

  test("permission errors come from the kernel and carry the path", async () => {
    for (const path of ["/home/browser", "/home/browser/.bashrc", "/run/sandboxer-browser/profile", "/run/sandboxer-display/authority", "/root"]) {
      await assert.rejects(agent.files.read(path).catch(async (error) => { if (error.code === "is_directory") return agent.files.list(path); throw error; }), (error: unknown) => {
        assert.ok(error instanceof AgentError);
        assert.equal(error.code, "permission_denied", path + ": " + error.message);
        assert.ok(error.message.includes(path.split("/").pop()!), error.message);
        return true;
      });
    }
    await rejectsWith(agent.files.write("/etc/agent-should-not-write", "x"), "permission_denied");
    await rejectsWith(agent.files.mkdir("/opt/new-dir"), "permission_denied");
    await rejectsWith(agent.files.remove("/etc/hostname"), "permission_denied");
    await rejectsWith(agent.files.read(""), "invalid_path");
    await rejectsWith(agent.files.read("a\u0000b"), "invalid_path");
  });
});

describe("downloads, clipboard and pasting", () => {
  test("uploads to the browser account's Downloads and reads them back", async () => {
    const body = new Uint8Array(2 * 1024 * 1024 + 7).map((_, i) => (i * 17) & 0xff);
    const name = await agent.downloads.put("올린 파일.bin", body, body.length);
    assert.equal(name, "올린 파일.bin");
    const listed = await agent.downloads.list();
    const entry = listed.find((f) => f.name === name);
    assert.ok(entry && entry.size === body.length);
    const parts: Uint8Array[] = [];
    await agent.downloads.get(name, (b) => parts.push(b));
    assert.equal(sha(Buffer.concat(parts)), sha(body));
    assert.equal((await as("browser", `stat -c %U:%a '/home/browser/Downloads/${name}'`)).stdout.trim().split(":")[0], "browser");
    // 같은 이름은 번호가 붙는다.
    assert.notEqual(await agent.downloads.put(name, body.subarray(0, 10), 10), name);
    // 화면이 종류별 문장을 고르도록 이름 거절과 없는 파일은 코드로 나뉜다.
    await rejectsWith(agent.downloads.put("../escape", new Uint8Array(1), 1), "invalid_path");
    await rejectsWith(agent.downloads.get("missing.bin", () => {}), "not_found");
    assert.equal((await as("root", "ls /home/browser/escape /home/agent/escape 2>&1; true")).stdout.includes("No such file"), true);
  });

  test("a pasted text reaches the focused field through the guest clipboard", async () => {
    await agent.browser.navigate("file://" + pagePath);
    const page = await agent.browser.read();
    const field = page.nodes.find((n) => n.role === "textbox" && n.name === "Name")!;
    await agent.browser.click({ ref: field.ref! });
    let presses = 0;
    const press = () => {
      const key = domCodeToLinux("ControlLeft")!;
      const v = domCodeToLinux("KeyV")!;
      vm.evdev!.key(key, true); vm.evdev!.key(v, true); vm.evdev!.key(v, false); vm.evdev!.key(key, false);
      presses++;
    };
    await agent.input.paste("붙여넣은 한글 text", press);
    // ready는 한 번이고 키도 한 번 눌린다. 다시 누르기가 없으므로 글자가 겹치지 않는다.
    assert.equal(presses, 1);
    await delay(500);
    const after = await agent.browser.read();
    assert.equal(after.nodes.find((n) => n.role === "textbox" && n.name === "Name")?.value, "붙여넣은 한글 text");
  });

  test("the guest clipboard can be read back after a copy", async () => {
    const page = await agent.browser.read();
    const field = page.nodes.find((n) => n.role === "textbox" && n.name === "Name")!;
    await agent.browser.click({ ref: field.ref! });
    await agent.browser.key("Control+A");
    const press = (down: boolean) => { vm.evdev!.key(domCodeToLinux("ControlLeft")!, down); };
    press(true); vm.evdev!.key(domCodeToLinux("KeyC")!, true); vm.evdev!.key(domCodeToLinux("KeyC")!, false); press(false);
    let copied = "";
    for (let i = 0; i < 10 && !copied; i++) { await delay(300); copied = await agent.clipboard.read(); }
    assert.equal(copied, "붙여넣은 한글 text");
  });

  // 붙여넣기용 키 누르기: 호스트 페이지처럼 게스트 키보드로 Ctrl+V를 누른다.
  const pasteKey = () => {
    const key = domCodeToLinux("ControlLeft")!;
    const v = domCodeToLinux("KeyV")!;
    vm.evdev!.key(key, true); vm.evdev!.key(v, true); vm.evdev!.key(v, false); vm.evdev!.key(key, false);
  };
  // 포커스된 칸의 글을 전부 골라 복사한다.
  const copyAll = async () => {
    const key = domCodeToLinux("ControlLeft")!;
    for (const code of ["KeyA", "KeyC"]) {
      const k = domCodeToLinux(code)!;
      vm.evdev!.key(key, true); vm.evdev!.key(k, true); vm.evdev!.key(k, false); vm.evdev!.key(key, false);
      await delay(300);
    }
  };

  test("pasting puts back what the user had copied", async () => {
    // 앞 시험이 복사한 글이 이용자의 클립보드다. 붙여넣은 뒤에도 그 글이 남아 있어야 한다.
    assert.equal(await agent.clipboard.read(), "붙여넣은 한글 text");
    const page = await agent.browser.read();
    const field = page.nodes.find((n) => n.role === "textbox" && n.name === "Name")!;
    await agent.browser.click({ ref: field.ref! });
    await agent.browser.key("Control+A"); // 선택한 채 붙여넣으면 글이 바뀐다
    await agent.input.paste("바꿔 넣은 글", pasteKey);
    await delay(300);
    const after = await agent.browser.read();
    assert.equal(after.nodes.find((n) => n.role === "textbox" && n.name === "Name")?.value, "바꿔 넣은 글");
    // 되돌리기는 글자를 준 뒤에 하고, 끝난 시점에 이미 소유권이 넘어가 있다.
    assert.equal(await agent.clipboard.read(), "붙여넣은 한글 text");
  });

  test("a paste into the address bar lands there once", async () => {
    // 주소창은 페이지 안의 칸과 다른 경로(브라우저 화면)라 요청 순서가 다르다. 글자가 한 번만 들어갔는지 주소창 글을 복사해 읽는다.
    const key = (code: string, ctrl: boolean) => {
      const control = domCodeToLinux("ControlLeft")!;
      const k = domCodeToLinux(code)!;
      if (ctrl) vm.evdev!.key(control, true);
      vm.evdev!.key(k, true); vm.evdev!.key(k, false);
      if (ctrl) vm.evdev!.key(control, false);
    };
    key("KeyL", true); // 주소창으로 초점
    await delay(500);
    await agent.input.paste("주소창에 붙인 한글", pasteKey);
    await delay(500);
    key("KeyA", true);
    await delay(300);
    key("KeyC", true);
    let copied = "";
    for (let i = 0; i < 20 && copied !== "주소창에 붙인 한글"; i++) { await delay(500); copied = await agent.clipboard.read(); }
    assert.equal(copied, "주소창에 붙인 한글");
    key("Escape", false);
    key("Escape", false);
  });

  test("a paste that the application never reads fails with the requested formats and keeps the clipboard", async () => {
    // 게스트 키보드로 Ctrl+V를 누르지 않으면 앱은 아무것도 요청하지 않는다. 기한이 지나면 이유와 함께 실패한다.
    const started = Date.now();
    await assert.rejects(agent.input.paste("읽히지 않는 글", () => {}), (error: unknown) => {
      assert.ok(error instanceof AgentError, String(error));
      assert.match(error.message, /no application read the pasted text/);
      assert.match(error.message, /no request at all/);
      assert.match(error.message, /ready@/);
      return true;
    });
    assert.ok(Date.now() - started >= 4000, "the paste gave up before its deadline");
    // 글자를 못 준 채 끝나면 이전 클립보드를 되돌리지 않는다(늦은 요청이 이전 글을 받는 일을 막는다). 소유자도 없다.
    assert.equal(await agent.clipboard.read(), "");
  });

  test("a text larger than one X request reaches a reader whole, in INCR parts", async () => {
    // 한 번에 보낼 수 없는 큰 글은 조각으로 나눠 준다. 읽는 쪽은 게스트의 clipboard read(같은 X 연결 코드)다.
    const big = "가나다라마바사 ".repeat(30000); // 약 660 KB
    let reading: Promise<string> | undefined;
    await agent.input.paste(big, () => { reading = agent.clipboard.read(); });
    assert.ok(reading, "the paste never became ready");
    const got = await reading;
    assert.equal(got.length, big.length);
    assert.equal(got === big, true);
  });

  test("a text larger than one X request is pasted into Chromium and copied back whole", async () => {
    const big = "가나다라마바사 ".repeat(12500); // 약 300 KB: 속성 하나에 들어가지 않아 INCR로 간다
    const page = await agent.browser.read();
    const memo = page.nodes.find((n) => n.role === "textbox" && n.name === "Memo")!;
    await agent.browser.click({ ref: memo.ref! });
    await agent.input.paste(big, pasteKey);
    await delay(1000);
    await copyAll(); // 큰 글이 든 칸을 에이전트(CDP)로 다시 건드리지 않고 게스트 키보드로만 누른다
    let copied = "";
    // 큰 글이 든 칸을 Chromium이 복사하는 데는 시간이 걸린다(게스트 CPU가 느리다). 90초까지 기다린다.
    for (let i = 0; i < 90 && copied.length < big.length; i++) { await delay(1000); copied = await agent.clipboard.read(); }
    assert.equal(copied.length, big.length);
    assert.equal(copied === big, true);
  });
});

describe("browser", () => {
  const url = "file://" + pagePath;
  const find = (nodes: { role: string; name?: string; ref?: string; value?: string }[], role: string, name: string) => {
    const node = nodes.find((n) => n.role === role && n.name === name);
    assert.ok(node, `no ${role} named ${name}`);
    return node;
  };
  const png = (data: Uint8Array) => {
    assert.deepEqual([...data.subarray(0, 8)], [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);
    const view = new DataView(data.buffer, data.byteOffset);
    return { width: view.getUint32(16), height: view.getUint32(20) };
  };

  test("tabs: list, new, activate, close", async () => {
    const first = await agent.browser.tabs();
    assert.ok(first.length >= 1);
    assert.equal(first.filter((t) => t.active).length, 1);
    const id = await agent.browser.newTab(url);
    let tabs = await agent.browser.tabs();
    assert.equal(tabs.length, first.length + 1);
    assert.equal(tabs.find((t) => t.id === id)?.active, true);
    await agent.browser.activateTab(first[0].id);
    tabs = await agent.browser.tabs();
    assert.equal(tabs.find((t) => t.id === first[0].id)?.active, true);
    assert.equal(tabs.find((t) => t.id === id)?.active, false);
    await agent.browser.closeTab(id);
    assert.equal((await agent.browser.tabs()).length, first.length);
    await rejectsWith(agent.browser.read({ tab: "NOSUCHTAB" }), "not_found");
  });

  test("navigate waits for the load and reports the final page", async () => {
    const state = await agent.browser.navigate(url);
    assert.equal(state.loaded, true);
    assert.equal(state.url, url);
    assert.equal(state.title, "Agent test page");
    await rejectsWith(agent.browser.navigate("javascript:document.cookie"), "not_allowed");
    await rejectsWith(agent.browser.navigate("chrome://settings"), "not_allowed");
    await rejectsWith(agent.browser.navigate("data:text/html,<script>1</script>"), "not_allowed");
    await rejectsWith(agent.browser.navigate("view-source:" + url), "not_allowed");
  });

  test("read lists visible text, links, buttons and inputs with references", async () => {
    const page = await agent.browser.read();
    assert.equal(page.url, url);
    const roles = new Set(page.nodes.map((n) => n.role));
    for (const role of ["heading", "textbox", "button", "link"]) assert.ok(roles.has(role), role);
    assert.ok(page.nodes.some((n) => n.role === "text" && /Visible paragraph/.test(n.name ?? "")));
    const link = find(page.nodes, "link", "Next page");
    assert.match((link as { url?: string }).url ?? "", /page2\.html$/);
    for (const node of page.nodes.filter((n) => n.role !== "text")) assert.match(node.ref ?? "", /^e\d+$/);
    // 페이지가 저장소에 둔 비밀은 읽기 결과 어디에도 없다.
    assert.doesNotMatch(JSON.stringify(page), /storage-secret-456|session-secret-789/);
  });

  test("fill a Korean value, read it back, click, key, type and screenshot", async () => {
    await agent.browser.navigate(url);
    const before = await agent.browser.screenshot();
    const dims = png(before.data);
    assert.deepEqual(dims, { width: before.width, height: before.height });
    assert.equal(dims.width > 100 && dims.height > 100, true);
    let page = await agent.browser.read();
    const name = find(page.nodes, "textbox", "Name");
    const memo = find(page.nodes, "textbox", "Memo");
    assert.deepEqual(await agent.browser.fill(name.ref!, "홍길동 Kim"), { characters: 7 });
    page = await agent.browser.read();
    assert.equal(find(page.nodes, "textbox", "Name").value, "홍길동 Kim");
    // 다시 채우면 이전 값을 바꾼다.
    await agent.browser.fill(name.ref!, "이순신");
    assert.equal(find((await agent.browser.read()).nodes, "textbox", "Name").value, "이순신");
    await agent.browser.type("!!", { ref: name.ref });
    assert.equal(find((await agent.browser.read()).nodes, "textbox", "Name").value, "이순신!!");
    await agent.browser.key("Control+A");
    await agent.browser.key("Delete");
    assert.equal(find((await agent.browser.read()).nodes, "textbox", "Name").value ?? "", "");
    await agent.browser.fill(name.ref!, "최종 값");
    await agent.browser.click({ ref: find((await agent.browser.read()).nodes, "button", "Greet").ref! });
    const greeted = await agent.browser.read();
    assert.ok(greeted.nodes.some((n) => /Hello 최종 값/.test(n.name ?? "")), "the click handler must show the greeting");
    assert.equal(greeted.title, "greeted");
    await agent.browser.fill(memo.ref!, "첫 줄");
    await agent.browser.key("Enter");
    await agent.browser.type("둘째 줄");
    assert.equal(find((await agent.browser.read()).nodes, "textbox", "Memo").value, "첫 줄\n둘째 줄");
    const shot = await agent.browser.screenshot();
    png(shot.data);
    assert.notEqual(sha(shot.data), sha(before.data), "the screenshot must show the filled page");
    const clip = await agent.browser.screenshot({ clip: { x: 0, y: 0, width: 200, height: 120 } });
    assert.deepEqual(png(clip.data), { width: 200, height: 120 });
    console.log("screenshots", JSON.stringify({ before: [before.width, before.height, before.bytes], after: [shot.width, shot.height, shot.bytes], clip: [clip.width, clip.height, clip.bytes] }));
    await rejectsWith(agent.browser.screenshot({ clip: { x: 0, y: 0, width: 0, height: 10 } }), "bad_request");
  });

  test("click by coordinates and scroll", async () => {
    await agent.browser.navigate(url);
    const page = await agent.browser.read();
    const bottom = find(page.nodes, "button", "Bottom");
    await agent.browser.scroll({ ref: bottom.ref! });
    const clicked = await agent.browser.click({ ref: bottom.ref! });
    assert.ok(clicked.x > 0 && clicked.y > 0 && clicked.y < 600, "the element must have been scrolled into view: " + JSON.stringify(clicked));
    const after = await agent.browser.read();
    assert.ok(after.nodes.some((n) => /bottom pressed/.test(n.name ?? "")));
    await agent.browser.scroll({ deltaY: -5000 });
    const point = await agent.browser.click({ x: 400, y: 300 });
    assert.deepEqual(point, { x: 400, y: 300 });
    await rejectsWith(agent.browser.click({ ref: "e999999" }), "stale_ref");
    await rejectsWith(agent.browser.click({ ref: "nonsense" }), "bad_request");
  });

  test("back, forward and reload follow the history", async () => {
    await agent.browser.navigate(url);
    const link = find((await agent.browser.read()).nodes, "link", "Next page");
    await agent.browser.click({ ref: link.ref! });
    await delay(1000);
    let state = await agent.browser.reload();
    assert.match(state.url, /page2\.html$/);
    state = await agent.browser.back();
    assert.equal(state.url, url);
    state = await agent.browser.forward();
    assert.match(state.url, /page2\.html$/);
    await rejectsWith(agent.browser.forward(), "not_found");
  });

  test("a page cannot reach the daemon and the daemon never exposes page secrets", async () => {
    // 페이지에 비밀이 있어도 허용된 동작의 결과에는 나오지 않는다(읽기는 접근성 트리뿐이고 임의 스크립트 실행 동작은 없다).
    await agent.browser.navigate(url);
    const page = JSON.stringify(await agent.browser.read({ maxNodes: 2000 }));
    assert.doesNotMatch(page, /storage-secret-456|session-secret-789/);
    const hello = await agent.start();
    assert.equal(hello.ops.filter((op) => op.startsWith("browser.")).length, 15);
  });
});

describe("account separation (checked inside the guest)", () => {
  test("every attempt from the agent account is refused", async () => {
    const goarch = process.env.SANDBOXER_GOARCH ?? "arm64";
    const out = join(mkdtempSync(join(process.env.TEST_OUTPUT_DIR ?? tmpdir(), "probe-")), "probe");
    execFileSync(process.env.GO ?? "go", ["build", "-trimpath", "-o", out, "./image/test/probe"], { env: { ...process.env, GOOS: "linux", GOARCH: goarch, CGO_ENABLED: "0" }, stdio: "inherit" });
    await agent.files.mkdir("/tmp/probe-bin", { parents: true });
    await agent.files.write("/tmp/probe-bin/probe", readFileSync(out), { mode: 0o755 });
    await startSession();
    const status = await agent.session.status();
    assert.equal(status.browser, true);
    const result = await agent.run({ argv: ["/tmp/probe-bin/probe", String(status.browserPid)], timeoutSeconds: 60 });
    const lines = text(result.stdout).trim().split("\n").map((line) => JSON.parse(line));
    console.log("isolation_probe_stderr", text(result.stderr).trim() || "(empty)");
    console.log("ISOLATION TABLE");
    for (const row of lines) console.log(row.summary ? "summary " + JSON.stringify(row) : `${row.ok ? "PASS" : "FAIL"} | ${row.name} | expect ${row.expect} | ${row.outcome}`);
    const summary = lines.at(-1);
    assert.equal(summary.summary, true);
    assert.equal(summary.failed, 0, "some account separation checks failed");
    assert.ok(summary.checks >= 30, "the probe ran only " + summary.checks + " checks");
    assert.equal(result.exitCode, 0);
  });

  test("the daemon holds no socket and the guest has no listener it could use", async () => {
    // root가 데몬의 열린 파일을 본다: 파이프(콘솔 채널)와 로그뿐이고 소켓이 없다.
    const pid = (await as("root", "pgrep -fx '/opt/sandboxer/bin/sandboxer-guest agent'")).stdout.trim().split("\n")[0];
    assert.match(pid, /^\d+$/);
    const fds = (await as("root", `for f in /proc/${pid}/fd/*; do readlink "$f"; done`)).stdout.trim().split("\n");
    console.log("daemon_open_files", JSON.stringify(fds));
    assert.ok(fds.length >= 3);
    assert.equal(fds.filter((target) => target.startsWith("socket:")).length, 0, "the daemon must hold no socket: " + fds.join(", "));
    // 게스트 전체에 TCP 수신 소켓이 없다.
    const listening = (await as("root", "cat /proc/net/tcp /proc/net/tcp6 | awk 'NR>1 && $4==\"0A\"' | wc -l")).stdout.trim();
    assert.equal(listening, "0");
  });

  test("the browser account cannot read the agent account either", async () => {
    await agent.files.write("/home/agent/private.txt", "agent only", { mode: 0o600 });
    const read = await as("browser", "cat /home/agent/private.txt");
    assert.notEqual(read.exitCode, 0);
    assert.match(read.stderr, /Permission denied/);
    assert.notEqual((await as("browser", "ls /home/agent")).exitCode, 0);
  });

  test("files and exec use no root path: results are owned by the agent account", async () => {
    await agent.files.write("/tmp/owned-by-agent", "x");
    assert.equal(text((await sh("stat -c %U /tmp/owned-by-agent; id -u")).stdout).trim(), "agent\n1001");
    const status = text((await sh("grep -E '^(Uid|Gid|CapEff|NoNewPrivs):' /proc/self/status")).stdout);
    assert.match(status, /Uid:\t1001\t1001\t1001\t1001/);
    assert.match(status, /CapEff:\t0000000000000000/);
  });
});

describe("daemon lifecycle", () => {
  const daemonPid = async () => Number((await as("root", "pgrep -fx '/opt/sandboxer/bin/sandboxer-guest agent'")).stdout.trim().split("\n")[0]);
  const chromiumCount = async () => Number((await as("root", "ps -eo user,comm | grep -c '^browser .*chrom' || true")).stdout.trim());

  test("a killed daemon fails its in-flight requests and the client brings it back with a fresh browser", async () => {
    await agent.browser.navigate("about:blank");
    const oldPid = await daemonPid();
    assert.ok(oldPid > 0);
    const inFlight = agent.run({ shell: "sleep 300" });
    // 거부가 kill 명령의 응답보다 먼저 와도 처리되지 않은 거부로 번지지 않게, 기다리기 전에 받는 쪽을 먼저 건다.
    const failed = rejectsWith(inFlight, "exited");
    await delay(800);
    await as("root", `kill -9 ${oldPid}`);
    await failed;
    // 다음 요청이 새 데몬을 띄운다. 브라우저는 새로 세워야 하므로 연결 훅 역할로 session.start를 부른다.
    const result = await agent.run({ shell: "id -un" });
    assert.equal(text(result.stdout).trim(), "agent");
    const started = await startSession();
    assert.equal(started.browser, "started");
    assert.equal((await agent.browser.tabs()).length >= 1, true);
    const newPid = await daemonPid();
    assert.notEqual(newPid, oldPid);
    // 죽은 데몬이 띄운 sleep과 Chromium이 남아 있지 않다.
    await delay(500);
    assert.equal(text((await sh("ps -eo args | grep -c '[s]leep 300' || true")).stdout).trim(), "0");
    assert.equal(await chromiumCount() > 0, true);
    // Chromium 주 프로세스(실행 파일 줄이 DevTools 파이프 인자를 가진 것)는 정확히 하나여야 한다. dbus-run-session 감싸개 줄은 세지 않는다.
    const mains = (await as("root", "ps -eo args | grep -E '^/usr/lib/chromium/chromium ' | grep -- '--remote-debugging-pipe' | grep -vc -- '--type=' || true")).stdout.trim();
    console.log("chromium_main_processes_after_restart", mains);
    assert.equal(mains, "1");
  });

  test("closing the client ends the daemon, its commands and the browser", async () => {
    const running = agent.exec({ shell: "sleep 300" });
    await delay(500);
    agent.close();
    await running.done.catch(() => {});
    for (let i = 0; i < 40 && (await daemonPid()) > 0; i++) await delay(250);
    assert.equal(Number.isNaN(await daemonPid()) || (await daemonPid()) === 0, true, "the daemon must end when its input closes");
    for (let i = 0; i < 40 && (await chromiumCount()) > 0; i++) await delay(250);
    assert.equal(await chromiumCount(), 0, "no Chromium process may outlive the daemon");
    assert.equal((await as("root", "ps -eo args | grep -c '[s]leep 300' || true")).stdout.trim(), "0");
  });
});
