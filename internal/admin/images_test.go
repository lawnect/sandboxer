package admin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type imageFixture struct {
	dir     string
	sha     string
	version string
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// newImageDir은 매니페스트가 가리키는 이미지 하나와 이미지가 아닌 파일 몇 개가 든 폴더를 만든다.
func newImageDir(t *testing.T, sources string) imageFixture {
	t.Helper()
	dir := t.TempDir()
	fx := imageFixture{dir: dir, sha: "abc123", version: "1.2.3"}
	if err := os.WriteFile(filepath.Join(dir, "guest-1.2.3.erofs"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "guest-1.0.0.erofs")
	if err := os.WriteFile(old, make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(old, time.Unix(1_700_000_000, 0), time.Unix(1_700_000_000, 0)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".build.lock", "chunks.json", "SHA256SUMS", ".hidden.erofs"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "web.erofs"), 0o755); err != nil { // 폴더는 건너뛴다
		t.Fatal(err)
	}
	packages := []map[string]string{
		{"name": "bash", "source": "bash", "sourceVersion": "5.2-1"},
		{"name": "libc6", "source": "glibc", "sourceVersion": "2.41-1"},
		{"name": "libc-bin", "source": "glibc", "sourceVersion": "2.41-1"}, // 같은 소스 판
	}
	writeJSON(t, filepath.Join(dir, "manifest.json"), map[string]any{
		"version": fx.version, "image": "guest-1.2.3.erofs", "imageBytes": 4096, "imageSha256": fx.sha, "packages": packages,
	})
	switch sources {
	case "complete":
		writeJSON(t, filepath.Join(dir, "sources", "index.json"), map[string]any{
			"imageSha256": fx.sha, "packages": []any{1, 2}, "upstream": []any{1},
			"verifiedSourceVersions": []any{map[string]string{"source": "bash"}, map[string]string{"source": "glibc"}},
		})
	case "sample":
		writeJSON(t, filepath.Join(dir, "sources", "index.json"), map[string]any{
			"imageSha256": fx.sha, "packages": []any{1, 2}, "upstream": []any{1, 2, 3},
			"verifiedSourceVersions": []any{map[string]string{"source": "bash"}},
		})
	case "stale":
		writeJSON(t, filepath.Join(dir, "sources", "index.json"), map[string]any{
			"imageSha256": "other", "packages": []any{1, 2}, "upstream": []any{1}, "verifiedSourceVersions": []any{1, 2},
		})
	}
	return fx
}

func TestCatalogDescribesTheCurrentImageAndListsTheOthers(t *testing.T) {
	fx := newImageDir(t, "sample")
	c := &Catalog{Dir: fx.dir}
	images, err := c.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(images) != 2 {
		t.Fatalf("images = %+v, want the two .erofs files (no folders, hidden or non-image files)", images)
	}
	cur := images[0]
	if !cur.Current || !cur.Described || cur.File != "guest-1.2.3.erofs" || cur.Version != "1.2.3" || cur.SHA256 != fx.sha || cur.Bytes != 4096 || cur.PackageCount != 3 {
		t.Fatalf("current = %+v", cur)
	}
	if cur.Sources == nil || cur.Sources.State != SourcesSample || cur.Sources.Verified != 1 || cur.Sources.Total != 2 || cur.Sources.Upstream != 3 {
		t.Fatalf("sources = %+v (3 packages share 2 source versions)", cur.Sources)
	}
	if cur.BuiltAt == "" || parseStamp(cur.BuiltAt).IsZero() {
		t.Fatalf("BuiltAt = %q", cur.BuiltAt)
	}
	old := images[1]
	if old.Current || old.Described || old.Sources != nil || old.Version != "" || old.File != "guest-1.0.0.erofs" || old.Bytes != 2048 {
		t.Fatalf("old = %+v", old)
	}
	if old.BuiltAt != "2023-11-14T22:13:20.000Z" {
		t.Fatalf("old BuiltAt = %q, want the file's modification time", old.BuiltAt)
	}
	current, err := c.Current()
	if err != nil || current == nil || current.File != cur.File {
		t.Fatalf("Current = %+v, %v", current, err)
	}
}

func TestCatalogSourceStates(t *testing.T) {
	for state, want := range map[string]SourceState{"complete": SourcesComplete, "sample": SourcesSample, "stale": SourcesStale, "none": SourcesNone} {
		fx := newImageDir(t, state)
		current, err := (&Catalog{Dir: fx.dir}).Current()
		if err != nil || current == nil || current.Sources == nil {
			t.Fatalf("%s: %+v, %v", state, current, err)
		}
		if current.Sources.State != want {
			t.Errorf("%s: state = %s, want %s", state, current.Sources.State, want)
		}
		if state == "stale" && (current.Sources.Verified != 0 || current.Sources.Upstream != 0) {
			t.Errorf("a stale index must not report its counts: %+v", current.Sources)
		}
	}
}

func TestCatalogHandlesMissingAndBrokenFiles(t *testing.T) {
	// 매니페스트가 없으면 파일 정보만 있다.
	fx := newImageDir(t, "none")
	if err := os.Remove(filepath.Join(fx.dir, "manifest.json")); err != nil {
		t.Fatal(err)
	}
	c := &Catalog{Dir: fx.dir}
	images, err := c.List()
	if err != nil || len(images) != 2 || images[0].Current {
		t.Fatalf("without a manifest: %+v, %v", images, err)
	}
	if current, err := c.Current(); err != nil || current != nil {
		t.Fatalf("Current without a manifest = %+v, %v", current, err)
	}
	// 망가진 매니페스트는 원인과 함께 에러다(조용히 빈 목록을 보여 주지 않는다).
	if err := os.WriteFile(filepath.Join(fx.dir, "manifest.json"), []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := c.List(); err == nil {
		t.Fatal("a broken manifest produced no error")
	}
	// 폴더가 없으면 에러다.
	if _, err := (&Catalog{Dir: filepath.Join(fx.dir, "missing")}).List(); err == nil {
		t.Fatal("a missing directory produced no error")
	}
	// 망가진 소스 색인은 "없음"으로 본다.
	fx = newImageDir(t, "none")
	if err := os.MkdirAll(filepath.Join(fx.dir, "sources"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fx.dir, "sources", "index.json"), []byte("nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	current, err := (&Catalog{Dir: fx.dir}).Current()
	if err != nil || current.Sources.State != SourcesNone {
		t.Fatalf("broken sources index: %+v, %v", current, err)
	}
}

func TestCatalogRereadsAChangedManifest(t *testing.T) {
	fx := newImageDir(t, "none")
	c := &Catalog{Dir: fx.dir}
	if cur, _ := c.Current(); cur == nil || cur.Version != "1.2.3" {
		t.Fatalf("first read = %+v", cur)
	}
	writeJSON(t, filepath.Join(fx.dir, "manifest.json"), map[string]any{
		"version": "9.9.9-longer", "image": "guest-1.2.3.erofs", "imageBytes": 4096, "imageSha256": fx.sha, "packages": []any{},
	})
	if cur, _ := c.Current(); cur == nil || cur.Version != "9.9.9-longer" {
		t.Fatalf("the catalog served a stale manifest: %+v", cur)
	}
}

func TestCatalogFollowsASymlinkedImage(t *testing.T) {
	fx := newImageDir(t, "sample")
	outside := t.TempDir()
	target := filepath.Join(outside, "real-9.9.9.erofs")
	if err := os.WriteFile(target, make([]byte, 8192), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(fx.dir, "linked-9.9.9.erofs")); err != nil {
		t.Skipf("symlinks are not available here: %v", err)
	}
	images, err := (&Catalog{Dir: fx.dir}).List()
	if err != nil {
		t.Fatal(err)
	}
	for _, image := range images {
		if image.File == "linked-9.9.9.erofs" {
			if image.Bytes != 8192 {
				t.Fatalf("linked image Bytes = %d, want the size of the file it points to (8192)", image.Bytes)
			}
			return
		}
	}
	t.Fatalf("the linked image is missing from %+v", images)
}
