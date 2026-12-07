package guestagent

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestHelloListsOpsAndLimits(t *testing.T) {
	r := newRig(t, nil)
	rep := r.call("nope.nothing", nil)
	if rep.Err == nil || rep.Err.Code != CodeUnknownOp {
		t.Fatalf("unknown op must be refused, got %+v", rep)
	}
	ops := New(Config{}, nil).Ops()
	for _, want := range []string{"exec.start", "exec.kill", "files.read", "files.write", "browser.navigate", "browser.read", "session.start"} {
		found := false
		for _, op := range ops {
			found = found || op == want
		}
		if !found {
			t.Errorf("op %s is missing from the registry", want)
		}
	}
	// 쿠키·저장소·임의 스크립트 동작은 이름으로도 열려 있지 않다.
	for _, op := range ops {
		for _, banned := range []string{"cookie", "storage", "evaluate", "cdp", "script", "indexeddb"} {
			if strings.Contains(strings.ToLower(op), banned) {
				t.Errorf("op %q exposes a forbidden capability", op)
			}
		}
	}
}

func TestBadRequestsAreRefused(t *testing.T) {
	r := newRig(t, nil)
	cases := []struct {
		name string
		args any
	}{
		{"neither argv nor shell", map[string]any{}},
		{"both argv and shell", map[string]any{"argv": []string{"true"}, "shell": "true"}},
		{"unknown field", map[string]any{"shell": "true", "bogus": 1}},
		{"empty argv0", map[string]any{"argv": []string{""}}},
		{"bad env name", map[string]any{"shell": "true", "env": map[string]string{"A=B": "x"}}},
		{"env with NUL", map[string]any{"shell": "true", "env": map[string]string{"A": "x\x00y"}}},
		{"negative timeout", map[string]any{"shell": "true", "timeoutSeconds": -1}},
		{"timeout over the limit", map[string]any{"shell": "true", "timeoutSeconds": 99999}},
		{"output over the limit", map[string]any{"shell": "true", "maxOutputBytes": 1 << 40}},
		{"input and stdin pipe", map[string]any{"shell": "true", "input": "x", "stdin": "pipe"}},
	}
	for _, c := range cases {
		rep := r.call("exec.start", c.args)
		if rep.Err == nil || rep.Err.Code != CodeBadRequest {
			t.Errorf("%s: expected bad_request, got %+v", c.name, rep)
		}
	}
	rep := r.call("exec.start", map[string]any{"argv": []string{"definitely-not-a-command-xyz"}})
	if rep.Err == nil || rep.Err.Code != CodeNotFound {
		t.Errorf("missing command must be not_found, got %+v", rep)
	}
}

func TestExecRunsWithCleanEnvironment(t *testing.T) {
	t.Setenv("SANDBOXER_TEST_SECRET", "leak")
	r := newRig(t, nil)
	rep := r.call("exec.start", map[string]any{"shell": "echo out; echo err >&2; pwd; env", "env": map[string]string{"EXTRA": "한글"}})
	if rep.Err != nil || num(rep.Result["exitCode"]) != 0 || rep.Result["signal"] != nil {
		t.Fatalf("unexpected result: %+v", rep)
	}
	out := string(rep.data("stdout"))
	if string(rep.data("stderr")) != "err\n" {
		t.Errorf("stderr = %q", rep.data("stderr"))
	}
	if strings.Contains(out, "SANDBOXER_TEST_SECRET") || strings.Contains(out, "leak") {
		t.Error("the daemon's environment leaked into the command")
	}
	for _, want := range []string{"EXTRA=한글", "PATH=" + defaultPath, "USER=agent", "HOME=", "LANG=C.UTF-8"} {
		if !strings.Contains(out, want) {
			t.Errorf("environment lacks %q:\n%s", want, out)
		}
	}
	if rep.count("started") != 1 {
		t.Error("expected one started event")
	}
}

func TestExecArgvCwdAndExitCode(t *testing.T) {
	r := newRig(t, nil)
	home := r.srv.cfg.Agent.Home
	if err := os.MkdirAll(home+"/sub", 0o755); err != nil {
		t.Fatal(err)
	}
	rep := r.call("exec.start", map[string]any{"argv": []string{"sh", "-c", "pwd; exit 7"}, "cwd": "sub"})
	if rep.Err != nil || num(rep.Result["exitCode"]) != 7 {
		t.Fatalf("unexpected: %+v", rep)
	}
	got := strings.TrimSpace(string(rep.data("stdout")))
	if !strings.HasSuffix(got, "/sub") {
		t.Errorf("relative cwd must resolve against the agent home, pwd=%q", got)
	}
	rep = r.call("exec.start", map[string]any{"shell": "true", "cwd": "no-such-dir"})
	if rep.Err == nil {
		t.Errorf("a missing cwd must fail the start, got %+v", rep)
	}
}

func TestExecTimeoutKillsTheWholeGroup(t *testing.T) {
	r := newRig(t, nil)
	pidFile := r.srv.cfg.Agent.Home + "/child.pid"
	start := time.Now()
	rep := r.call("exec.start", map[string]any{
		"shell":          "sleep 60 & echo $! > " + pidFile + "; wait",
		"timeoutSeconds": 0.5,
	})
	if rep.Err != nil || rep.Result["timedOut"] != true || rep.Result["killed"] != true || rep.Result["signal"] != "KILL" {
		t.Fatalf("expected a timeout kill, got %+v", rep)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("timeout took %s", time.Since(start))
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	waitGone(t, pid)
}

// waitGone은 프로세스가 사라질 때까지 기다린다.
func waitGone(t *testing.T, pid int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if err := syscall.Kill(pid, 0); err != nil {
			return
		}
		// 좀비는 신호에 응답하므로 부모가 수거할 때까지 기다린다.
	}
	t.Fatalf("process %d is still alive", pid)
}

func TestExecKillByID(t *testing.T) {
	r := newRig(t, nil)
	id := r.start("exec.start", map[string]any{"shell": "sleep 60 & sleep 60; wait"})
	// started 이벤트를 기다린 뒤 죽인다.
	for {
		m := r.next()
		if num(m["id"]) == float64(id) && m["name"] == "started" {
			break
		}
	}
	kill := r.call("exec.kill", map[string]any{"target": id})
	if kill.Err != nil || kill.Result["signaled"] != true {
		t.Fatalf("kill: %+v", kill)
	}
	rep := r.wait(id)
	if rep.Err != nil || rep.Result["killed"] != true || rep.Result["signal"] != "KILL" || rep.Result["timedOut"] != false {
		t.Fatalf("expected a killed command, got %+v", rep)
	}
	// 끝난 명령에 다시 신호하면 아무것도 하지 않는다.
	again := r.call("exec.kill", map[string]any{"target": id})
	if again.Err != nil || again.Result["signaled"] != false {
		t.Fatalf("second kill: %+v", again)
	}
	if bad := r.call("exec.kill", map[string]any{"target": id, "signal": "USR1"}); bad.Err == nil {
		t.Error("an unlisted signal must be refused")
	}
}

func TestExecCancelFrameKills(t *testing.T) {
	r := newRig(t, nil)
	id := r.start("exec.start", map[string]any{"shell": "sleep 60"})
	for {
		m := r.next()
		if num(m["id"]) == float64(id) && m["name"] == "started" {
			break
		}
	}
	r.sendRaw(map[string]any{"t": "cancel", "id": id})
	rep := r.wait(id)
	if rep.Err != nil || rep.Result["killed"] != true {
		t.Fatalf("cancel must kill the command, got %+v", rep)
	}
}

func TestExecOutputIsCapped(t *testing.T) {
	r := newRig(t, nil)
	rep := r.call("exec.start", map[string]any{"shell": "head -c 300000 /dev/zero | tr '\\0' x", "maxOutputBytes": 100000})
	if rep.Err != nil || rep.Result["truncated"] != true || num(rep.Result["stdoutBytes"]) != 100000 {
		t.Fatalf("expected a truncated result, got %+v", rep.Result)
	}
	if len(rep.data("stdout")) != 100000 {
		t.Errorf("delivered %d bytes, want 100000", len(rep.data("stdout")))
	}
	if num(rep.Result["exitCode"]) != 0 {
		t.Errorf("a capped command must still finish by itself: %+v", rep.Result)
	}
	// 상한 안이면 잘리지 않는다.
	rep = r.call("exec.start", map[string]any{"shell": "echo hi"})
	if rep.Result["truncated"] != false {
		t.Errorf("small output must not be truncated: %+v", rep.Result)
	}
}

func TestExecConcurrencyLimit(t *testing.T) {
	r := newRig(t, func(c *Config) { c.MaxExec = 2 })
	var ids []int64
	for i := 0; i < 2; i++ {
		ids = append(ids, r.start("exec.start", map[string]any{"shell": "sleep 60"}))
	}
	// 둘 다 자리를 잡을 때까지 기다린다.
	started := 0
	for started < 2 {
		m := r.next()
		if m["name"] == "started" {
			started++
		}
	}
	rep := r.call("exec.start", map[string]any{"shell": "true"})
	if rep.Err == nil || rep.Err.Code != CodeBusy {
		t.Fatalf("a third command must be refused as busy, got %+v", rep)
	}
	for _, id := range ids {
		r.call("exec.kill", map[string]any{"target": id})
		r.wait(id)
	}
	if rep := r.call("exec.start", map[string]any{"shell": "true"}); rep.Err != nil {
		t.Fatalf("a slot must free up after the commands end: %+v", rep)
	}
}

func TestExecStdinPipeRespectsCredit(t *testing.T) {
	r := newRig(t, nil)
	payload := bytes.Repeat([]byte("0123456789abcdef"), 70_000) // 약 1.1MB: 창(256KiB)보다 훨씬 크다
	id := r.start("exec.start", map[string]any{"shell": "cat", "stdin": "pipe", "maxOutputBytes": 4 << 20})
	credit := 0
	sent := 0
	var got []byte
	done := false
	var res map[string]any
	for !done {
		// 크레딧이 허락한 만큼만 보낸다.
		for sent < len(payload) && credit > 0 {
			n := min(credit, ChunkBytes, len(payload)-sent)
			r.sendRaw(map[string]any{"t": "in", "id": id, "data": base64.StdEncoding.EncodeToString(payload[sent : sent+n])})
			sent += n
			credit -= n
			if sent == len(payload) {
				r.sendRaw(map[string]any{"t": "in", "id": id, "eof": true})
			}
		}
		m := r.next()
		if num(m["id"]) != float64(id) {
			continue
		}
		switch m["t"] {
		case "evt":
			d, _ := m["data"].(map[string]any)
			switch m["name"] {
			case "credit":
				credit += int(num(d["bytes"]))
			case "stdout":
				b, _ := base64.StdEncoding.DecodeString(d["data"].(string))
				got = append(got, b...)
			}
		case "res":
			done = true
			res, _ = m["result"].(map[string]any)
			if m["ok"] != true {
				t.Fatalf("exec failed: %v", m)
			}
		}
	}
	if sha256.Sum256(got) != sha256.Sum256(payload) {
		t.Fatalf("echoed %d bytes, sent %d: contents differ", len(got), len(payload))
	}
	if num(res["exitCode"]) != 0 {
		t.Errorf("cat must exit 0: %v", res)
	}
}

func TestInputBeyondGrantedWindowIsAProtocolError(t *testing.T) {
	r := newRig(t, nil)
	id := r.start("exec.start", map[string]any{"shell": "cat", "stdin": "pipe"})
	for {
		m := r.next()
		if num(m["id"]) == float64(id) && m["name"] == "credit" {
			break
		}
	}
	// 허락된 창(256KiB)을 한 번에 넘겨 보낸다.
	big := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("x"), inputWindow+1))
	r.sendRaw(map[string]any{"t": "in", "id": id, "data": big})
	rep := r.wait(id)
	if rep.Err == nil || rep.Err.Code != CodeProtocol {
		t.Fatalf("expected a protocol error, got %+v", rep)
	}
}

func TestShutdownKillsRunningCommands(t *testing.T) {
	r := newRig(t, nil)
	pidFile := r.srv.cfg.Agent.Home + "/p"
	id := r.start("exec.start", map[string]any{"shell": "echo $$ > " + pidFile + "; sleep 60"})
	for {
		m := r.next()
		if num(m["id"]) == float64(id) && m["name"] == "started" {
			break
		}
	}
	// 입력이 끝나면(페이지가 사라지면) 데몬은 자식을 모두 끝내고 돌아온다.
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(pidFile); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	r.stop()
	waitGone(t, pid)
}

func TestAccountsNeverBecomeRoot(t *testing.T) {
	for _, a := range []Account{{Name: "x", UID: 0, GID: 0}, {Name: "x", UID: -1, GID: -1}, {Name: "x", UID: 1000, GID: -1}} {
		if _, err := a.credential(); err == nil {
			t.Errorf("account %+v must not produce a credential", a)
		}
	}
	cred, err := Account{Name: "agent", UID: 1001, GID: 1001}.credential()
	if err != nil || cred.Uid != 1001 || cred.Gid != 1001 || cred.Groups == nil || len(cred.Groups) != 0 {
		t.Errorf("credential must clear supplementary groups: %+v %v", cred, err)
	}
	// 자격을 만들 수 없는 계정이면 요청은 root로 돌지 않고 실패한다.
	r := newRig(t, func(c *Config) { c.Agent = Account{Name: "agent", Home: t.TempDir(), UID: 0, GID: 0} })
	for _, op := range []struct {
		name string
		args any
	}{{"exec.start", map[string]any{"shell": "true"}}, {"files.stat", map[string]any{"path": "/"}}} {
		rep := r.call(op.name, op.args)
		if rep.Err == nil {
			t.Errorf("%s must not run without an unprivileged account: %+v", op.name, rep)
		}
	}
}
