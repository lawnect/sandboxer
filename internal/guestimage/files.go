package guestimage

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
)

type Base struct {
	Name  string `json:"name"`
	File  string `json:"file"`
	Size  int64  `json:"size"`
	SHA   string `json:"sha256"`
	Image string `json:"image"`
}
type Archive struct {
	Name, Suite, SourceIndexSha256 string
	SourceIndexBytes               int64
}
type Config struct {
	Version, Release, Snapshot, Builder string
	ChunkSize                           int
	Base                                Base
	Archives                            []Archive
}
type Package struct {
	Name          string `json:"name"`
	Architecture  string `json:"architecture"`
	Version       string `json:"version"`
	Source        string `json:"source"`
	SourceVersion string `json:"sourceVersion"`
}
type Manifest struct {
	Version      string            `json:"version"`
	Image        string            `json:"image"`
	ImageBytes   int64             `json:"imageBytes"`
	ImageSHA     string            `json:"imageSha256"`
	Compression  map[string]any    `json:"compression"`
	Base         Base              `json:"base"`
	Release      string            `json:"release"`
	Snapshot     string            `json:"snapshot"`
	ConfigHashes map[string]string `json:"configHashes"`
	Packages     []Package         `json:"packages"`
}
type Chunks struct {
	Image  string   `json:"image"`
	Bytes  int64    `json:"bytes"`
	SHA    string   `json:"imageSha256"`
	Size   int      `json:"chunkSize"`
	Hashes []string `json:"sha256"`
}
type File struct {
	Name  string `json:"name"`
	URL   string `json:"url"`
	Bytes int64  `json:"bytes"`
	SHA   string `json:"sha256"`
}

// 오류가 나면 실행 단계를 되감아 예약된 마운트 해제와 임시 파일 정리를 수행한다.
type failure struct{ error }

func must(err error) {
	if err != nil {
		panic(failure{err})
	}
}
func value[T any](v T, err error) T { must(err); return v }
func command(name string, args ...string) *exec.Cmd {
	c := exec.Command(name, args...)
	c.Stderr = os.Stderr
	return c
}
func run(name string, args ...string) {
	c := command(name, args...)
	c.Stdout = os.Stdout
	must(c.Run())
}
func output(name string, args ...string) string {
	return string(value(command(name, args...).Output()))
}
func mkdir(path string)           { must(os.MkdirAll(path, 0755)) }
func contents(path string) []byte { return value(os.ReadFile(path)) }
func jsonRead(path string, v any) { must(json.Unmarshal(contents(path), v)) }
func jsonWrite(path string, v any) {
	b := value(json.MarshalIndent(v, "", "  "))
	must(os.WriteFile(path, append(b, '\n'), 0644))
}
func digest(path string) string {
	f := value(os.Open(path))
	defer f.Close()
	h := sha256.New()
	_, err := io.Copy(h, f)
	must(err)
	return hex.EncodeToString(h.Sum(nil))
}
func verifyFile(path string, size int64, sha string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Size() != size || digest(path) != sha {
		return fmt.Errorf("size or SHA-256 mismatch: %s", path)
	}
	return nil
}
func download(url, dest string) {
	run("curl", "--fail", "--location", "--silent", "--show-error", "--proto", "=https", "--proto-redir", "=https", "--retry", "3", "--connect-timeout", "30", "--max-time", "900", "--output", dest, url)
}
func fetch(item File, dest string) {
	if _, err := os.Stat(dest); err == nil {
		must(verifyFile(dest, item.Bytes, item.SHA))
		return
	} else if !errors.Is(err, os.ErrNotExist) {
		must(err)
	}
	mkdir(filepath.Dir(dest))
	f := value(os.CreateTemp(filepath.Dir(dest), ".download-"))
	must(f.Close())
	defer os.Remove(f.Name())
	download(item.URL, f.Name())
	must(verifyFile(f.Name(), item.Bytes, item.SHA))
	must(os.Rename(f.Name(), dest))
}
func chunkHashes(r io.Reader, size int) ([]string, error) {
	if size <= 0 {
		return nil, errors.New("invalid chunk size")
	}
	buf := make([]byte, size)
	var result []string
	for {
		n, err := io.ReadFull(r, buf)
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return nil, err
		}
		if n > 0 {
			sum := sha256.Sum256(buf[:n])
			result = append(result, hex.EncodeToString(sum[:]))
		}
		if err != nil {
			return result, nil
		}
	}
}
func chunkList(path string, size int) []string {
	f := value(os.Open(path))
	defer f.Close()
	return value(chunkHashes(f, size))
}
func packages(data string) ([]Package, error) {
	var rows []Package
	s := bufio.NewScanner(strings.NewReader(data))
	for s.Scan() {
		v := strings.Split(s.Text(), "\t")
		if len(v) != 6 {
			return nil, errors.New("invalid package record")
		}
		if v[0] == "installed" {
			rows = append(rows, Package{v[1], v[2], v[3], v[4], v[5]})
		}
	}
	if len(rows) == 0 {
		return nil, errors.New("empty package manifest")
	}
	return rows, s.Err()
}
func Verify(dir string) {
	var m Manifest
	var c Chunks
	jsonRead(filepath.Join(dir, "manifest.json"), &m)
	jsonRead(filepath.Join(dir, "chunks.json"), &c)
	if filepath.Base(m.Image) != m.Image || m.Image == "" || c.Image != m.Image || c.Bytes != m.ImageBytes || c.SHA != m.ImageSHA || c.Size <= 0 || c.Size > 4<<20 {
		must(errors.New("inconsistent metadata"))
	}
	disk := filepath.Join(dir, m.Image)
	must(verifyFile(disk, m.ImageBytes, m.ImageSHA))
	if !reflect.DeepEqual(chunkList(disk, c.Size), c.Hashes) {
		must(errors.New("chunk digest mismatch"))
	}
	if string(contents(filepath.Join(dir, "SHA256SUMS"))) != sums(dir, m) {
		must(errors.New("checksum list mismatch"))
	}
	fmt.Println("PASS image verification")
}
func sums(dir string, m Manifest) string {
	return fmt.Sprintf("%s  %s\n%s  manifest.json\n%s  chunks.json\n", m.ImageSHA, m.Image, digest(filepath.Join(dir, "manifest.json")), digest(filepath.Join(dir, "chunks.json")))
}
