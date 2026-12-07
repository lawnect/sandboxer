import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { resolve } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { createKernel, type DisplayFrame } from "unkernel/node";
import { AgentClient } from "../../web/src/agent/client.ts";

const image = process.argv[2];
assert.ok(image, "Supply a built EROFS image");
const size = { width: 800, height: 600 };
const vm = await createKernel({
  distro: resolve(image),
  display: size,
  cpus: 4,
  worker: true,
  memoryMiB: 3072,
  signal: AbortSignal.timeout(300_000),
});

async function run(file: string, args: string[], { user, status = 0, input }: {user?: string; status?: number; input?: string} = {}) {
  const result = await vm.exec(file, args, {
    user,
    input,
    signal: AbortSignal.timeout(60_000),
  });
  console.log(
    JSON.stringify({ user: user ?? "SDK default", file, args, ...result }),
  );
  assert.equal(result.signal, null);
  assert.equal(result.exitCode, status);
  return result.stdout.trim();
}

async function shell(command: string, user: string) {
  return run("/bin/sh", ["-ec", command], { user });
}

function pagePixels(frame: DisplayFrame | null) {
  if (!frame || frame.width !== size.width || frame.height !== size.height)
    return false;
  // 포인터와 창 테두리를 피해 양쪽 절반의 가운데 픽셀을 읽는다.
  const pixel = (x: number) => {
    const i = 4 * (Math.floor(frame.height / 2) * frame.width + x);
    return Array.from(frame.data.subarray(i, i + 3));
  };
  const colors = [pixel(200), pixel(600)];
  if (colors[0].join() !== "26,103,179" || colors[1].join() !== "211,121,45") {
    return false;
  }
  return colors;
}

let agent: AgentClient | undefined;
try {
  assert.equal(vm.distro?.label, "kwroot");
  assert.equal(vm.distro?.fs, "erofs");
  console.log("distro", vm.distro);
  assert.equal(await run("id", ["-un"]), "user");
  await shell(
    "tr '\\0' ' ' </proc/1/cmdline; echo; readlink -f /sbin/init",
    "root",
  );
  for (const tool of ["python3", "node", "npm", "chromium"]) {
    const output = await run(tool, ["--version"], { user: "agent" });
    assert.match(output, /\d+\.\d+/);
  }
  for (const user of ["agent", "browser", "user"]) {
    assert.equal(await run("id", ["-un"], { user }), user);
    assert.equal(await run("id", ["-Gn"], { user }), user);
    await run("sudo", ["-n", "true"], { user, status: 1 });
  }
  for (const user of ["agent", "browser"]) {
    assert.equal(
      await run("stat", ["-c", "%U:%G:%a", `/home/${user}`], { user }),
      `${user}:${user}:700`,
    );
  }
  await run("ls", ["-A", "/home/browser"], { user: "agent", status: 2 });
  await shell(
    "test -x /usr/local/sbin/kw-init && test -x /opt/sandboxer/bin/sandboxer-guest && test -r /usr/share/doc/chromium/copyright",
    "root",
  );

  // 한·중·일 글자와 이모지를 그릴 글꼴, 로그인 권유를 끄는 관리 정책이 이미지에 들어 있는지 본다.
  for (const [name, charset] of [["Korean", "d64d"], ["Chinese", "4e2d"], ["Japanese", "3042"], ["emoji", "1f600"]]) {
    assert.match(await run("fc-list", [`:charset=${charset}`, "family"], { user: "browser" }), /Noto/, `no Noto font covers ${name}`);
  }
  const policy = JSON.parse(await run("cat", ["/etc/chromium/policies/managed/browser.json"], { user: "browser" }));
  assert.equal(policy.BrowserSignin, 0);
  assert.equal(policy.SyncDisabled, true);
  assert.equal(policy.PromptForDownloadLocation, false);

  const html = await readFile(
    new URL("./display.html", import.meta.url),
    "utf8",
  );
  // 게스트 에이전트는 내장 정적 페이지 디렉터리(/opt/sandboxer/share/) 아래의 file: URL만 허용한다.
  await run("sh", ["-ec", 'umask 022; cat > /opt/sandboxer/share/boot-display.html'], {
    user: "root",
    input: html,
  });
  await run("sh", ["-ec", 'umask 022; cat > /opt/sandboxer/share/display.css'], {
    user: "root", input: await readFile(new URL("./display.css", import.meta.url), "utf8"),
  });
  // 화면과 브라우저는 에이전트 데몬의 session.start가 세운다. 데몬은 root로 한 번 띄운다.
  agent = new AgentClient(() => vm.spawn("/opt/sandboxer/bin/sandboxer-guest", ["agent"], { pty: false, user: "root" }), {
    log: (level, message) => console.log("agent", level, message),
  });
  const hello = await agent.start();
  console.log("agent hello", JSON.stringify({ agent: hello.agent, ops: hello.ops.length }));
  await agent.session.start("file:///opt/sandboxer/share/boot-display.html", { signal: AbortSignal.timeout(120_000) });
  await shell(
    "export DISPLAY=:0 XAUTHORITY=/run/sandboxer-display/authority; for n in $(seq 1 60); do if xdpyinfo >/dev/null 2>&1; then exit 0; fi; sleep 0.5; done; exit 1",
    "browser",
  );
  await shell(
    "grep -E 'FBDEV\\(0\\).*using /dev/fb0|FBDEV\\(0\\).*hardware:|FBDEV\\(0\\).*framebuffer' /run/sandboxer-display/server.log",
    "root",
  );
  const deadline = Date.now() + 120_000;
  let colors;
  while (Date.now() < deadline) {
    colors = pagePixels(vm.frame());
    if (colors) break;
    await delay(250);
  }
  assert.ok(colors, "Chromium did not paint the two reference colors");
  await shell(
    "ps -C chromium -o user= | grep -x '[[:space:]]*browser[[:space:]]*'",
    "root",
  );
  console.log("paint", JSON.stringify({ ...size, colors }));
  // 데몬이 띄운 명령은 agent 자격이고 데몬이 연 브라우저 탭 목록이 읽힌다.
  const who = await agent.run({ argv: ["id", "-un"] });
  assert.equal(new TextDecoder().decode(who.stdout).trim(), "agent");
  const tabs = await agent.browser.tabs();
  assert.equal(tabs.length, 1);
  assert.equal(tabs[0].url, "file:///opt/sandboxer/share/boot-display.html");
  console.log("agent", JSON.stringify({ exec: "agent", tabs: tabs.length }));
  console.log("PASS guest image checks");
} catch (error) {
  const diagnostic = await vm
    .exec(
      "sh",
      [
        "-c",
        "ls -l /dev/fb0 /dev/input; cat /run/sandboxer-display/start.log /run/sandboxer-display/server.log /run/sandboxer-browser/start.log 2>/dev/null | tail -100",
      ],
      { user: "root", signal: AbortSignal.timeout(8000) },
    )
    .catch(String);
  console.error("guest diagnostics", diagnostic);
  throw error;
} finally {
  agent?.close();
  console.log("guest stopped", await vm.stop());
}
