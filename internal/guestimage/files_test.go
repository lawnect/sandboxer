package guestimage

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestChunkBoundariesAndShortTail(t *testing.T) {
	var cfg Config
	jsonRead("../../image/config/release.json", &cfg)
	const size = 256 * 1024
	if cfg.ChunkSize != size {
		t.Fatal(cfg.ChunkSize)
	}
	blocks := [][]byte{bytes.Repeat([]byte("a"), size), bytes.Repeat([]byte("b"), size), []byte("end")}
	for _, n := range []int{0, 1, 2, 3} {
		var want []string
		for _, b := range blocks[:n] {
			want = append(want, fmt.Sprintf("%x", sha256.Sum256(b)))
		}
		got, err := chunkHashes(bytes.NewReader(bytes.Join(blocks[:n], nil)), size)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("blocks=%d: %v %v", n, got, err)
		}
	}
}
func TestInstalledBinaryAndSourceVersions(t *testing.T) {
	got, err := packages("installed\tlibsample\tarm64\t1:2.3-4+b1\tsample\t1:2.3-4\nconfig-files\told\tarm64\t1\told\t1\n")
	want := []Package{{"libsample", "arm64", "1:2.3-4+b1", "sample", "1:2.3-4"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v %v", got, err)
	}
}
func expectFailure(t *testing.T, fragment string, f func()) {
	t.Helper()
	defer func() {
		e, ok := recover().(failure)
		if !ok || !strings.Contains(e.Error(), fragment) {
			t.Fatalf("expected %q, got %v", fragment, e)
		}
	}()
	f()
}
func TestRejectModifiedCachedBase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "base.erofs")
	if err := os.WriteFile(path, []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	expectFailure(t, "SHA-256 mismatch", func() { fetch(File{"base.erofs", "", 5, fmt.Sprintf("%x", sha256.Sum256([]byte("image")))}, path) })
}
func TestSourceIndexVersionAndDigest(t *testing.T) {
	dir := t.TempDir()
	hash := strings.Repeat("1", 64)
	record := "Package: sample\nVersion: 1:2-1\nDirectory: pool/main/s/sample\nChecksums-Sha256:\n " + hash + " 10 sample_2-1.dsc\n " + hash + " 33 sample_2.orig.tar.xz\n " + hash + " 20 sample_2-1.debian.tar.xz\n"
	cmd := exec.Command("xz", "-c")
	cmd.Stdin = strings.NewReader(record)
	payload, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	sum := fmt.Sprintf("%x", sha256.Sum256(payload))
	path := filepath.Join(dir, sum+".xz")
	must(os.WriteFile(path, payload, 0600))
	cfg := Config{Snapshot: "20261204T000000Z", Archives: []Archive{{"debian", "trixie", sum, int64(len(payload))}}}
	key := sourceKey{"sample", "1:2-1"}
	required := map[sourceKey]bool{key: true}
	files := resolveSources(cfg, required, dir)[key]
	var total int64
	for _, f := range files {
		total += f.Bytes
	}
	if len(files) != 3 || total != 63 {
		t.Fatalf("source files: %v", files)
	}
	expectFailure(t, "source version missing", func() { resolveSources(cfg, map[sourceKey]bool{{"sample", "1:2-2"}: true}, dir) })
	must(os.WriteFile(path, make([]byte, len(payload)), 0600))
	expectFailure(t, "SHA-256 mismatch", func() { resolveSources(cfg, required, dir) })
}
