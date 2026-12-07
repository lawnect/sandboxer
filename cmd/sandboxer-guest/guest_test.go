package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lawnect/sandboxer/internal/guestagent"
)

func TestValidateName(t *testing.T) {
	long := strings.Repeat("가", 86) // 258바이트
	for name, ok := range map[string]bool{
		"report.pdf":             true,
		"홍길동 변호사 계약서.docx":       true,
		".bashrc":                true,
		"a b (1).txt":            true,
		strings.Repeat("a", 255): true,
		"":                       false,
		".":                      false,
		"..":                     false,
		"../etc/passwd":          false,
		"a/b":                    false,
		`a\b`:                    false,
		"a\x00b":                 false,
		"a\nb":                   false,
		"a\x7fb":                 false,
		"a\u0085b":               false,
		"invoice‮fdp.exe":        false,
		"bad\xffutf8":            false,
		uploadPrefix + "1":       false,
		strings.Repeat("a", 256): false,
		long:                     false,
	} {
		if err := validateName(name); (err == nil) != ok {
			t.Errorf("%q: error %v, want ok=%v", name, err, ok)
		}
	}
}

func TestNumberedName(t *testing.T) {
	for _, c := range []struct {
		name string
		n    int
		want string
	}{
		{"a.txt", 0, "a.txt"},
		{"a.txt", 1, "a (1).txt"},
		{"archive.tar.gz", 2, "archive.tar (2).gz"},
		{"noext", 3, "noext (3)"},
		{".bashrc", 1, ".bashrc (1)"},
	} {
		if got := numberedName(c.name, c.n); got != c.want {
			t.Errorf("%s %d: %q, want %q", c.name, c.n, got, c.want)
		}
	}
}

func useFreeSpace(t *testing.T, free int64) {
	t.Helper()
	old := freeBytes
	freeBytes = func(string) (int64, error) { return free, nil }
	t.Cleanup(func() { freeBytes = old })
}

func TestPutListGetRoundTrip(t *testing.T) {
	useFreeSpace(t, 1<<40)
	dir := filepath.Join(t.TempDir(), "Downloads")
	body := []byte("가나다 hello")
	name, err := putFile(dir, "a.txt", int64(len(body)), bytes.NewReader(body))
	if err != nil || name != "a.txt" {
		t.Fatal(name, err)
	}
	// 같은 이름은 덮어쓰지 않고 번호를 붙인다.
	second, err := putFile(dir, "a.txt", 3, strings.NewReader("two"))
	if err != nil || second != "a (1).txt" {
		t.Fatal(second, err)
	}
	var got bytes.Buffer
	if err := getFile(dir, "a.txt", &got); err != nil || !bytes.Equal(got.Bytes(), body) {
		t.Fatal(got.String(), err)
	}
	files, err := listFiles(dir)
	if err != nil || len(files) != 2 {
		t.Fatal(files, err)
	}
	sizes := map[string]int64{}
	for _, f := range files {
		sizes[f.Name] = f.Size
	}
	if sizes["a.txt"] != int64(len(body)) || sizes["a (1).txt"] != 3 {
		t.Fatal(sizes)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), uploadPrefix) {
			t.Fatal("temporary file left behind:", e.Name())
		}
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0700 {
		t.Fatal(info, err)
	}
}

func TestPutRefusesBadInput(t *testing.T) {
	useFreeSpace(t, 1<<40)
	dir := t.TempDir()
	for _, c := range []struct {
		name string
		size int64
		body string
	}{
		{"short.txt", 10, "abc"},
		{"long.txt", 2, "abcdef"},
		{"../escape.txt", 1, "a"},
		{"dir/file.txt", 1, "a"},
		{"neg.txt", -1, ""},
	} {
		if _, err := putFile(dir, c.name, c.size, strings.NewReader(c.body)); err == nil {
			t.Errorf("%s: accepted", c.name)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatal("files left behind:", entries)
	}
	if _, err := os.Stat(filepath.Join(dir, "..", "escape.txt")); err == nil {
		t.Fatal("wrote outside the downloads folder")
	}
}

func TestPutChecksFreeSpace(t *testing.T) {
	useFreeSpace(t, reserveBytes+10)
	dir := t.TempDir()
	if _, err := putFile(dir, "fits.bin", 10, strings.NewReader("0123456789")); err != nil {
		t.Fatal(err)
	}
	if _, err := putFile(dir, "big.bin", 11, strings.NewReader("0123456789a")); err == nil || !strings.Contains(err.Error(), "free space") {
		t.Fatal(err)
	}
}

func TestGetRefusesUnsafeTargets(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(outside, []byte("secret"), 0600)
	os.Symlink(outside, filepath.Join(dir, "link"))
	os.Mkdir(filepath.Join(dir, "folder"), 0700)
	os.WriteFile(filepath.Join(dir, "movie.mp4.crdownload"), []byte("x"), 0600)
	for _, name := range []string{"link", "folder", "movie.mp4.crdownload", "missing", "../secret", ""} {
		var out bytes.Buffer
		if err := getFile(dir, name, &out); err == nil || out.Len() != 0 {
			t.Errorf("%q: error %v, output %q", name, err, out.String())
		}
	}
}

func TestListSkipsHiddenAndUnsafeEntries(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "ok.txt"), []byte("1"), 0600)
	os.WriteFile(filepath.Join(dir, "video.crdownload"), []byte("12"), 0600)
	os.WriteFile(filepath.Join(dir, uploadPrefix+"abc"), []byte("1"), 0600)
	os.WriteFile(filepath.Join(dir, ".com.google.Chrome.abc"), []byte("1"), 0600)
	os.WriteFile(filepath.Join(dir, "bad\nname"), []byte("1"), 0600)
	os.Mkdir(filepath.Join(dir, "folder"), 0700)
	os.Symlink("ok.txt", filepath.Join(dir, "link"))
	files, err := listFiles(dir)
	if err != nil || len(files) != 2 {
		t.Fatal(files, err)
	}
	partial := map[string]bool{}
	for _, f := range files {
		partial[f.Name] = f.Partial
	}
	if partial["ok.txt"] || !partial["video.crdownload"] {
		t.Fatal(partial)
	}
}

func TestFilesCommandUsage(t *testing.T) {
	old := downloadsDir
	dir := t.TempDir()
	downloadsDir = func() (string, error) { return dir, nil }
	t.Cleanup(func() { downloadsDir = old })
	useFreeSpace(t, 1<<40)
	var out bytes.Buffer
	if err := filesCommand([]string{"put", "x.txt", "2"}, strings.NewReader("hi"), &out); err != nil || out.String() != "x.txt\n" {
		t.Fatal(out.String(), err)
	}
	out.Reset()
	if err := filesCommand([]string{"list"}, nil, &out); err != nil || !strings.Contains(out.String(), `"name":"x.txt"`) {
		t.Fatal(out.String(), err)
	}
	out.Reset()
	if err := filesCommand([]string{"get", "x.txt"}, nil, &out); err != nil || out.String() != "hi" {
		t.Fatal(out.String(), err)
	}
	empty := t.TempDir()
	downloadsDir = func() (string, error) { return empty, nil }
	out.Reset()
	if err := filesCommand([]string{"list"}, nil, &out); err != nil || strings.TrimSpace(out.String()) != "[]" {
		t.Fatal(out.String(), err)
	}
	for _, bad := range [][]string{nil, {"put"}, {"put", "a", "x"}, {"get"}, {"remove", "a"}} {
		if err := filesCommand(bad, nil, &out); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

// 화면이 종류별 문장을 고를 수 있도록 이름·용량 실패는 코드를 싣고, 표준 오류에는 데몬이 읽는 JSON 한 줄로 남는다.
func TestFileFailuresCarryCodes(t *testing.T) {
	useFreeSpace(t, reserveBytes+10)
	dir := t.TempDir()
	cases := []struct {
		name string
		size int64
		code string
	}{
		{"../escape.txt", 1, guestagent.CodeInvalidPath},
		{"a\x00b", 1, guestagent.CodeInvalidPath},
		{"big.bin", 11, guestagent.CodeTooLarge},
		{"huge.bin", maxUploadBytes + 1, guestagent.CodeTooLarge},
	}
	for _, c := range cases {
		_, err := putFile(dir, c.name, c.size, strings.NewReader(strings.Repeat("x", int(min(c.size, 16)))))
		var coded *guestagent.RPCError
		if !errors.As(err, &coded) || coded.Code != c.code {
			t.Errorf("%q: error %v, want code %s", c.name, err, c.code)
			continue
		}
		var out bytes.Buffer
		reportFailure(&out, err)
		var line guestagent.RPCError
		if json.Unmarshal(bytes.TrimSpace(out.Bytes()), &line) != nil || line.Code != c.code || line.Message == "" {
			t.Errorf("%q: stderr %q", c.name, out.String())
		}
	}
	var missing *guestagent.RPCError
	if err := getFile(dir, "missing.bin", io.Discard); !errors.As(err, &missing) || missing.Code != guestagent.CodeNotFound {
		t.Errorf("missing file: error %v, want code %s", err, guestagent.CodeNotFound)
	}
	var out bytes.Buffer
	reportFailure(&out, errors.New("plain failure"))
	if out.String() != "plain failure\n" {
		t.Errorf("plain error written as %q", out.String())
	}
}
