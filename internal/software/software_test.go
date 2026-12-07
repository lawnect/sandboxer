package software

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCheckAcceptsPackageNamesAndRejectsEverythingElse(t *testing.T) {
	good := map[Kind][]string{
		Debian: {"git", "libstdc++6", "g++", "python3.13", "fonts-noto-cjk", "x11-utils"},
		Pip:    {"requests", "Flask", "my_pkg.name", "numpy==2.1.0", "pandas==2.2.3.post1"},
		Npm:    {"typescript", "@types/node", "left-pad@1.3.0", "@scope/pkg@2.0.0-rc.1"},
	}
	for kind, names := range good {
		for _, name := range names {
			if reason := Check(kind, name); reason != "" {
				t.Errorf("%s %q rejected: %s", kind, name, reason)
			}
		}
	}
	bad := map[Kind][]string{
		// 끝의 '-'는 apt의 제거 표시, 대문자·공백·옵션·URL은 이름이 아니다.
		Debian: {"git-", "Git", "--reinstall", "pkg/unstable", "a b", "x=1.0", "-y", "a;b", "", "g", "$(id)"},
		Pip:    {"--index-url=https://evil", "-r", "git+https://example.test/x.git", "https://example.test/x.whl", "./local", "../x", "a b", "pkg>=1", "pkg[extra]", "x==", "x; python_version<'3'", "-e.", ""},
		Npm:    {"--registry=http://evil", "git+ssh://example.test/x", "file:../x", "https://example.test/x.tgz", "@scope", "@/x", "UPPER", "a b", "pkg@", "../x", ""},
	}
	for kind, names := range bad {
		for _, name := range names {
			if reason := Check(kind, name); reason == "" {
				t.Errorf("%s %q accepted", kind, name)
			}
		}
	}
	if Check(Debian, strings.Repeat("a", MaxLength+1)) != ReasonTooLong {
		t.Error("overlong name accepted")
	}
}

func TestValidateReportsEntryAndDuplicates(t *testing.T) {
	got, err := Validate(Debian, []string{" git ", "curl"})
	if err != nil || !reflect.DeepEqual(got, []string{"git", "curl"}) {
		t.Fatalf("got %v, %v", got, err)
	}
	var listErr *ListError
	if _, err := Validate(Pip, []string{"requests", "bad name"}); !errors.As(err, &listErr) || listErr.Index != 1 || listErr.Reason != ReasonFormat {
		t.Fatalf("err = %v", err)
	}
	if _, err := Validate(Npm, []string{"a", "a"}); !errors.As(err, &listErr) || listErr.Reason != ReasonDuplicate || listErr.Index != 1 {
		t.Fatalf("duplicate not reported: %v", err)
	}
	many := make([]string, MaxEntries+1)
	for i := range many {
		many[i] = "pkg" + strings.Repeat("a", i%5) + string(rune('a'+i%26))
	}
	if _, err := Validate(Debian, many); !errors.As(err, &listErr) || listErr.Index != -1 {
		t.Fatalf("too many entries accepted: %v", err)
	}
}

func TestExportReadMergeRoundTrip(t *testing.T) {
	dir := t.TempDir()
	lists := map[Kind][]string{Debian: {"git", "jq"}, Pip: {"requests==2.32.3"}, Npm: nil}
	if err := Export(dir, lists); err != nil {
		t.Fatal(err)
	}
	for _, kind := range Kinds {
		info, err := os.Stat(filepath.Join(Dir(dir), string(kind)+".txt"))
		if err != nil || info.Mode().Perm() != 0o644 {
			t.Fatalf("%s: %v %v", kind, info, err)
		}
	}
	entries, _ := os.ReadDir(Dir(dir))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
	}
	got, err := Read(dir)
	if err != nil || !reflect.DeepEqual(got[Debian], lists[Debian]) || !reflect.DeepEqual(got[Pip], lists[Pip]) || len(got[Npm]) != 0 {
		t.Fatalf("read back %v, %v", got, err)
	}
	merged := Merge([]string{"chromium", "git"}, []string{"git", "jq"})
	if !reflect.DeepEqual(merged, []string{"chromium", "git", "jq"}) {
		t.Fatalf("merged = %v", merged)
	}
}

func TestReadRefusesInjectedEntries(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(Dir(dir), 0o755)
	os.WriteFile(filepath.Join(Dir(dir), "pip.txt"), []byte("# header\nrequests\n--index-url=https://evil.invalid/simple\n"), 0o644)
	if _, err := Read(dir); err == nil || !strings.Contains(err.Error(), "pip.txt") {
		t.Fatalf("edited file accepted: %v", err)
	}
	// 파일이 아예 없으면 추가할 것이 없는 상태로 본다.
	empty, err := Read(t.TempDir())
	if err != nil || len(empty[Debian])+len(empty[Pip])+len(empty[Npm]) != 0 {
		t.Fatalf("empty dir: %v %v", empty, err)
	}
}
