package guestagent

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lawnect/sandboxer/internal/guest/storage"
)

// runFakeChromium은 시험에서 Chromium 대신 도는 프로세스다. 받은 인자를 파일에 적고,
// DevTools 파이프(fd 3에서 읽고 fd 4에 씀)에서 오는 요청마다 빈 결과로 답한 뒤, 파이프가 닫히면 끝난다.
func runFakeChromium(argsFile string, args []string) int {
	if err := os.WriteFile(argsFile, []byte(strings.Join(args, "\n")), 0o600); err != nil {
		return 2
	}
	in, out := os.NewFile(3, "devtools-in"), os.NewFile(4, "devtools-out")
	var acc []byte
	buf := make([]byte, 4096)
	for {
		n, err := in.Read(buf)
		acc = append(acc, buf[:n]...)
		for {
			i := bytes.IndexByte(acc, 0)
			if i < 0 {
				break
			}
			var m struct {
				ID int64 `json:"id"`
			}
			_ = json.Unmarshal(acc[:i], &m)
			acc = acc[i+1:]
			reply, _ := json.Marshal(map[string]any{"id": m.ID, "result": map[string]any{}})
			_, _ = out.Write(append(reply, 0))
		}
		if err != nil {
			return 0
		}
	}
}

// sessionRig는 화면 서버가 이미 떠 있고 Chromium이 가짜인 데몬이다. 프로필 자리를 시험하려는 것이다.
type sessionRig struct {
	*testRig
	argsFile string
	kept     string // 로그인 유지가 켜졌을 때의 프로필 폴더(시험용 위치)
	runDir   string // 메모리 프로필이 놓이는 BrowserDir
}

func newSessionRig(t *testing.T) *sessionRig {
	t.Helper()
	// 화면 크기를 읽는 xdpyinfo를 시험용으로 대신한다. 실행 파일은 이 시험이 임시 폴더에 쓴다.
	bin := t.TempDir()
	script := "#!/bin/sh\necho '  dimensions:    800x600 pixels (211x159 millimeters)'\n"
	if err := os.WriteFile(filepath.Join(bin, "xdpyinfo"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s := &sessionRig{argsFile: filepath.Join(t.TempDir(), "args"), kept: filepath.Join(t.TempDir(), "kept-profile"), runDir: t.TempDir()}
	s.testRig = newRig(t, func(c *Config) {
		c.Paths.BrowserDir = s.runDir
		c.Paths.KeptProfile = s.kept
		c.DisplayRunning = func(context.Context) bool { return true }
		c.BrowserCommand = func(flags []string, url string) []string {
			return append(append([]string{exe, "fake-chromium", s.argsFile}, flags...), "--", url)
		}
	})
	return s
}

// userDataDir는 가짜 Chromium이 받은 --user-data-dir 값이다.
func (s *sessionRig) userDataDir(t *testing.T) string {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		data, err := os.ReadFile(s.argsFile)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if v, ok := strings.CutPrefix(line, "--user-data-dir="); ok {
				return v
			}
		}
	}
	t.Fatal("the browser did not record its arguments")
	return ""
}

func TestSessionStartKeepsTheProfileInMemoryByDefault(t *testing.T) {
	s := newSessionRig(t)
	rep := s.call("session.start", map[string]any{"url": "about:blank"})
	if rep.Err != nil || rep.Result["browser"] != "started" {
		t.Fatalf("session.start: %+v", rep)
	}
	if got, want := s.userDataDir(t), filepath.Join(s.runDir, "profile"); got != want {
		t.Fatalf("profile = %s, want %s", got, want)
	}
}

func TestSessionStartWithKeepLoginsUsesTheProfileUnderHome(t *testing.T) {
	s := newSessionRig(t)
	if err := os.MkdirAll(s.kept, 0o700); err != nil {
		t.Fatal(err)
	}
	// 이전 세션이 남긴 잠금 파일은 새 Chromium이 옛 프로세스에 붙지 않도록 치운다. 로그인 유지 쪽 폴더에서도 같다.
	lock := filepath.Join(s.kept, "SingletonLock")
	if err := os.Symlink("old-host-1234", lock); err != nil {
		t.Fatal(err)
	}
	rep := s.call("session.start", map[string]any{"keepLogins": true})
	if rep.Err != nil || rep.Result["browser"] != "started" {
		t.Fatalf("session.start: %+v", rep)
	}
	if got := s.userDataDir(t); got != s.kept {
		t.Fatalf("profile = %s, want %s", got, s.kept)
	}
	if _, err := os.Lstat(lock); err == nil {
		t.Fatal("the stale SingletonLock must be removed from the kept profile")
	}
}

func TestSessionStartWithKeepLoginsRefusesAnUnusableProfileFolder(t *testing.T) {
	cases := map[string]func(t *testing.T, s *sessionRig){
		"missing": func(t *testing.T, s *sessionRig) {},
		"a file": func(t *testing.T, s *sessionRig) {
			if err := os.WriteFile(s.kept, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"a link to a folder": func(t *testing.T, s *sessionRig) {
			target := t.TempDir()
			if err := os.Symlink(target, s.kept); err != nil {
				t.Fatal(err)
			}
		},
	}
	want := map[string]string{"missing": CodeNotFound, "a file": CodeIO, "a link to a folder": CodeIO}
	for name, prepare := range cases {
		t.Run(name, func(t *testing.T) {
			s := newSessionRig(t)
			prepare(t, s)
			rep := s.call("session.start", map[string]any{"keepLogins": true})
			if rep.Err == nil || rep.Err.Code != want[name] {
				t.Fatalf("session.start: %+v", rep)
			}
			if rep.Err.Message == "" || !strings.Contains(rep.Err.Message, s.kept) {
				t.Fatalf("the error must name the folder: %q", rep.Err.Message)
			}
			// 거절했으면 Chromium을 띄우지 않았다.
			if _, err := os.Stat(s.argsFile); err == nil {
				t.Fatal("the browser must not start with an unusable profile folder")
			}
			if status := s.call("session.status", map[string]any{}); status.Result["browser"] != false {
				t.Fatalf("status: %+v", status)
			}
		})
	}
}

func TestSessionStartRejectsAProfilePathInTheRequest(t *testing.T) {
	// 프로필은 두 자리 중 고르는 것뿐이다. 경로나 알 수 없는 필드는 받지 않는다.
	s := newSessionRig(t)
	for _, args := range []map[string]any{{"profile": "/etc"}, {"userDataDir": "/etc"}, {"keepLogins": "yes"}} {
		rep := s.call("session.start", args)
		if rep.Err == nil || rep.Err.Code != CodeBadRequest {
			t.Errorf("session.start %v: %+v", args, rep)
		}
	}
	if _, err := os.Stat(s.argsFile); err == nil {
		t.Fatal("the browser must not start")
	}
}

func TestProfileLocationsMatchTheStoragePackage(t *testing.T) {
	// 저장소 열기가 준비하는 폴더와 데몬이 쓰는 폴더는 같은 상수에서 나온다. 메모리 쪽 자리도 같아야 한다.
	cfg := Config{}.withDefaults()
	if cfg.Paths.KeptProfile != storage.KeptProfile {
		t.Fatalf("kept profile = %s, storage = %s", cfg.Paths.KeptProfile, storage.KeptProfile)
	}
	if got := filepath.Join(cfg.Paths.BrowserDir, "profile"); got != storage.MemoryProfile {
		t.Fatalf("memory profile = %s, storage = %s", got, storage.MemoryProfile)
	}
}
