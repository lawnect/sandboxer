package guestagent

import (
	"bytes"
	"crypto/sha256"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolvePath(t *testing.T) {
	cases := []struct {
		in, want string
		bad      bool
	}{
		{"/etc/hosts", "/etc/hosts", false},
		{"notes.txt", "/home/agent/notes.txt", false},
		{"a/b/../c", "/home/agent/a/b/../c", false}, // 정리하지 않는다: 해석은 커널이 한다
		{"/a/../b", "/a/../b", false},
		{"", "", true},
		{"a\x00b", "", true},
		{"/" + strings.Repeat("x", 4096), "", true},
	}
	for _, c := range cases {
		got, err := ResolvePath("/home/agent", c.in)
		if c.bad {
			if err == nil {
				t.Errorf("%q must be refused", c.in)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("ResolvePath(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	if got, _ := ResolvePath("/home/agent/", "x"); got != "/home/agent/x" {
		t.Errorf("a trailing slash on the home must not double: %q", got)
	}
}

func write(t *testing.T, r *testRig, path string, content []byte, extra map[string]any) reply {
	t.Helper()
	args := map[string]any{"path": path}
	for k, v := range extra {
		args[k] = v
	}
	id := r.start("files.write", args)
	// 크레딧을 받은 뒤 조각으로 보낸다.
	credit, sent := 0, 0
	for {
		for sent < len(content) && credit > 0 {
			n := min(credit, ChunkBytes, len(content)-sent)
			r.sendRaw(map[string]any{"t": "in", "id": id, "data": b64(content[sent : sent+n])})
			sent += n
			credit -= n
		}
		if sent == len(content) {
			r.sendRaw(map[string]any{"t": "in", "id": id, "eof": true})
			break
		}
		m := r.next()
		if num(m["id"]) == float64(id) && m["name"] == "credit" {
			credit += int(num(m["data"].(map[string]any)["bytes"]))
		}
		if m["t"] == "res" && num(m["id"]) == float64(id) {
			t.Fatalf("write ended early: %v", m)
		}
	}
	return r.wait(id)
}

func TestFilesRoundTripAndChunking(t *testing.T) {
	r := newRig(t, nil)
	home := r.srv.cfg.Agent.Home
	content := bytes.Repeat([]byte("한글 abc 0123456789\n"), 40_000) // 약 1.2MB
	rep := write(t, r, "big.bin", content, nil)
	if rep.Err != nil || num(rep.Result["bytes"]) != float64(len(content)) {
		t.Fatalf("write: %+v", rep)
	}
	if b, _ := os.ReadFile(filepath.Join(home, "big.bin")); sha256.Sum256(b) != sha256.Sum256(content) {
		t.Fatal("file contents differ on disk")
	}
	rd := r.call("files.read", map[string]any{"path": "big.bin"})
	if rd.Err != nil || rd.Result["eof"] != true || num(rd.Result["size"]) != float64(len(content)) {
		t.Fatalf("read: %+v", rd.Result)
	}
	if rd.count("data") < len(content)/ChunkBytes {
		t.Errorf("a large read must arrive in chunks, got %d", rd.count("data"))
	}
	if sha256.Sum256(rd.data("data")) != sha256.Sum256(content) {
		t.Error("read contents differ")
	}
	// 범위 읽기
	rd = r.call("files.read", map[string]any{"path": "big.bin", "offset": 10, "length": 25})
	if string(rd.data("data")) != string(content[10:35]) || rd.Result["eof"] != false {
		t.Errorf("range read: %q %v", rd.data("data"), rd.Result)
	}
	rd = r.call("files.read", map[string]any{"path": "big.bin", "offset": len(content) - 3})
	if string(rd.data("data")) != string(content[len(content)-3:]) || rd.Result["eof"] != true {
		t.Errorf("tail read: %q %v", rd.data("data"), rd.Result)
	}
}

func TestFilesDispositionsAndMode(t *testing.T) {
	r := newRig(t, nil)
	home := r.srv.cfg.Agent.Home
	if rep := write(t, r, "a.txt", []byte("one"), map[string]any{"mode": 0o600}); rep.Err != nil {
		t.Fatal(rep.Err)
	}
	if fi, _ := os.Stat(filepath.Join(home, "a.txt")); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", fi.Mode().Perm())
	}
	if rep := write(t, r, "a.txt", []byte("two"), map[string]any{"disposition": "create"}); rep.Err == nil || rep.Err.Code != CodeExists {
		t.Errorf("create over an existing file must fail with exists: %+v", rep)
	}
	if rep := write(t, r, "a.txt", []byte("+three"), map[string]any{"disposition": "append"}); rep.Err != nil {
		t.Fatal(rep.Err)
	}
	if b, _ := os.ReadFile(filepath.Join(home, "a.txt")); string(b) != "one+three" {
		t.Errorf("append: %q", b)
	}
	if rep := write(t, r, "a.txt", []byte("new"), nil); rep.Err != nil {
		t.Fatal(rep.Err)
	}
	if b, _ := os.ReadFile(filepath.Join(home, "a.txt")); string(b) != "new" {
		t.Errorf("overwrite: %q", b)
	}
	if rep := write(t, r, "deep/er/f.txt", []byte("x"), map[string]any{"parents": true}); rep.Err != nil {
		t.Errorf("parents: %+v", rep.Err)
	}
	if rep := write(t, r, "nodir/f.txt", []byte("x"), nil); rep.Err == nil || rep.Err.Code != CodeNotFound {
		t.Errorf("a missing parent must be not_found: %+v", rep)
	}
	if rep := write(t, r, "x", []byte("x"), map[string]any{"disposition": "weird"}); rep.Err == nil || rep.Err.Code != CodeBadRequest {
		t.Errorf("unknown disposition: %+v", rep)
	}
	if rep := write(t, r, "x", []byte("x"), map[string]any{"mode": 99999}); rep.Err == nil || rep.Err.Code != CodeBadRequest {
		t.Errorf("mode out of range: %+v", rep)
	}
}

func TestFilesListStatMkdirRemoveRename(t *testing.T) {
	r := newRig(t, nil)
	home := r.srv.cfg.Agent.Home
	if rep := r.call("files.mkdir", map[string]any{"path": "d/e/f"}); rep.Err == nil {
		t.Error("mkdir without parents must fail when the parent is missing")
	}
	if rep := r.call("files.mkdir", map[string]any{"path": "d/e/f", "parents": true}); rep.Err != nil {
		t.Fatal(rep.Err)
	}
	os.WriteFile(filepath.Join(home, "d/b.txt"), []byte("bb"), 0o644)
	os.WriteFile(filepath.Join(home, "d/a.txt"), []byte("a"), 0o644)
	os.Symlink("a.txt", filepath.Join(home, "d/link"))
	rep := r.call("files.list", map[string]any{"path": "d"})
	entries, _ := rep.Result["entries"].([]any)
	var names []string
	types := map[string]string{}
	for _, e := range entries {
		m := e.(map[string]any)
		names = append(names, m["name"].(string))
		types[m["name"].(string)] = m["type"].(string)
	}
	if strings.Join(names, ",") != "a.txt,b.txt,e,link" || types["e"] != "dir" || types["link"] != "symlink" || types["a.txt"] != "file" {
		t.Errorf("list: %v %v", names, types)
	}
	if rep := r.call("files.list", map[string]any{"path": "d", "limit": 2}); rep.Result["truncated"] != true || len(rep.Result["entries"].([]any)) != 2 {
		t.Errorf("limited list: %+v", rep.Result)
	}
	st := r.call("files.stat", map[string]any{"path": "d/b.txt"})
	if st.Err != nil || num(st.Result["size"]) != 2 || st.Result["type"] != "file" || num(st.Result["mode"]) != 0o644 {
		t.Errorf("stat: %+v", st)
	}
	if st := r.call("files.stat", map[string]any{"path": "d/link"}); st.Result["type"] != "symlink" || st.Result["target"] != "a.txt" {
		t.Errorf("lstat of a link: %+v", st.Result)
	}
	if st := r.call("files.stat", map[string]any{"path": "d/link", "follow": true}); st.Result["type"] != "file" {
		t.Errorf("stat following a link: %+v", st.Result)
	}
	if st := r.call("files.stat", map[string]any{"path": "d/none"}); st.Err == nil || st.Err.Code != CodeNotFound {
		t.Errorf("missing file: %+v", st)
	}
	if rep := r.call("files.rename", map[string]any{"from": "d/a.txt", "to": "d/b.txt"}); rep.Err == nil || rep.Err.Code != CodeExists {
		t.Errorf("rename over an existing file must fail: %+v", rep)
	}
	if rep := r.call("files.rename", map[string]any{"from": "d/a.txt", "to": "d/b.txt", "overwrite": true}); rep.Err != nil {
		t.Errorf("rename with overwrite: %+v", rep.Err)
	}
	if rep := r.call("files.remove", map[string]any{"path": "d"}); rep.Err == nil {
		t.Error("removing a non-empty directory without recursive must fail")
	}
	if rep := r.call("files.remove", map[string]any{"path": "d", "recursive": true}); rep.Err != nil {
		t.Errorf("recursive remove: %+v", rep.Err)
	}
	if _, err := os.Stat(filepath.Join(home, "d")); err == nil {
		t.Error("directory still exists")
	}
	if rep := r.call("files.remove", map[string]any{"path": "d"}); rep.Err == nil || rep.Err.Code != CodeNotFound {
		t.Errorf("removing a missing path must be not_found: %+v", rep)
	}
	if rep := r.call("files.remove", map[string]any{"path": "/", "recursive": true}); rep.Err == nil {
		t.Error("removing / must be refused")
	}
}

func TestFilesErrorsKeepTheKernelsReason(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file permissions")
	}
	r := newRig(t, nil)
	home := r.srv.cfg.Agent.Home
	os.WriteFile(filepath.Join(home, "secret"), []byte("x"), 0o000)
	rd := r.call("files.read", map[string]any{"path": "secret"})
	if rd.Err == nil || rd.Err.Code != CodePermissionDenied || !strings.Contains(rd.Err.Message, "secret") {
		t.Errorf("unreadable file: %+v", rd)
	}
	os.Mkdir(filepath.Join(home, "dir"), 0o755)
	if rd := r.call("files.read", map[string]any{"path": "dir"}); rd.Err == nil || rd.Err.Code != CodeIsDirectory {
		t.Errorf("reading a directory: %+v", rd)
	}
	if rd := r.call("files.read", map[string]any{"path": "missing"}); rd.Err == nil || rd.Err.Code != CodeNotFound {
		t.Errorf("reading a missing file: %+v", rd)
	}
	if rd := r.call("files.read", map[string]any{"path": "dir/../secret", "offset": -1}); rd.Err == nil {
		t.Errorf("negative offset: %+v", rd)
	}
	for _, bad := range []string{"", "a\x00b"} {
		if rd := r.call("files.read", map[string]any{"path": bad}); rd.Err == nil || rd.Err.Code != CodeInvalidPath {
			t.Errorf("path %q: %+v", bad, rd)
		}
	}
}

func TestFilesReadRefusesOverTheLimit(t *testing.T) {
	r := newRig(t, func(c *Config) { c.MaxReadBytes = 1000 })
	os.WriteFile(filepath.Join(r.srv.cfg.Agent.Home, "f"), bytes.Repeat([]byte("x"), 5000), 0o644)
	rd := r.call("files.read", map[string]any{"path": "f"})
	if rd.Err == nil || rd.Err.Code != CodeTooLarge {
		t.Fatalf("an over-limit read must be too_large: %+v", rd)
	}
	if len(rd.data("data")) != 0 {
		t.Error("no data may be sent before the refusal")
	}
	if rd := r.call("files.read", map[string]any{"path": "f", "length": 1000}); rd.Err != nil || len(rd.data("data")) != 1000 {
		t.Errorf("a ranged read within the limit must pass: %+v", rd.Err)
	}
}
