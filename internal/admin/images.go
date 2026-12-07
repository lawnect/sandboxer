package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// SourceState는 대응하는 소스 묶음이 얼마나 모였는지다(소스 색인 기준).
type SourceState string

const (
	// SourcesNone: 소스 색인이 없다.
	SourcesNone SourceState = "none"
	// SourcesStale: 색인이 이 이미지가 아닌 다른 이미지의 것이다.
	SourcesStale SourceState = "stale"
	// SourcesSample: 일부 판만 내려받아 확인했다.
	SourcesSample SourceState = "sample"
	// SourcesComplete: 매니페스트의 모든 소스 판을 확인했다.
	SourcesComplete SourceState = "complete"
)

// SourceStatus는 소스 묶음 상태다.
type SourceStatus struct {
	State SourceState `json:"state"`
	// Verified는 확인된 Debian 소스 판 수, Total은 매니페스트가 요구하는 판 수다.
	Verified int `json:"verified"`
	Total    int `json:"total"`
	// Upstream은 색인에 적힌 업스트림 소스 파일 수다.
	Upstream int `json:"upstream"`
}

// ImageInfo는 이미지 폴더의 이미지 하나다.
type ImageInfo struct {
	File    string `json:"file"`
	Version string `json:"version,omitempty"`
	Bytes   int64  `json:"bytes"`
	SHA256  string `json:"sha256,omitempty"`
	BuiltAt string `json:"builtAt"`
	// PackageCount는 매니페스트에 적힌 설치된 꾸러미 수다. 매니페스트가 이 이미지를 가리킬 때만 있다.
	PackageCount int           `json:"packageCount"`
	Sources      *SourceStatus `json:"sources,omitempty"`
	// Current는 매니페스트가 가리키는(지금 서버가 내보내는) 이미지인지다.
	Current bool `json:"current"`
	// Described는 매니페스트가 설명하는 이미지인지다. 아니면 파일 정보만 있다.
	Described bool `json:"described"`
}

// Catalog는 이미지 폴더를 읽는다. 폴더는 읽기만 하고 무엇도 쓰지 않는다.
type Catalog struct {
	Dir string

	mu       sync.Mutex
	manifest cached[manifestFile]
	sources  cached[sourceIndex]
}

type manifestFile struct {
	Version  string `json:"version"`
	Image    string `json:"image"`
	SHA256   string `json:"imageSha256"`
	Packages []struct {
		Source        string `json:"source"`
		SourceVersion string `json:"sourceVersion"`
	} `json:"packages"`
}

type sourceIndex struct {
	ImageSHA256 string            `json:"imageSha256"`
	Upstream    []json.RawMessage `json:"upstream"`
	Verified    []json.RawMessage `json:"verifiedSourceVersions"`
}

// cached는 파일 크기와 수정 시각이 같으면 다시 읽지 않는 해석 결과다(색인 파일은 1 MiB 가까이 된다).
type cached[T any] struct {
	size  int64
	mtime time.Time
	value *T
}

func loadCached[T any](c *cached[T], path string) (*T, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if c.value != nil && c.size == info.Size() && c.mtime.Equal(info.ModTime()) {
		return c.value, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	c.size, c.mtime, c.value = info.Size(), info.ModTime(), &v
	return &v, nil
}

// List는 이미지 폴더의 이미지를 최근 것부터 돌려준다. 매니페스트가 가리키는 이미지만 상세 정보를 가진다.
func (c *Catalog) List() ([]ImageInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entries, err := os.ReadDir(c.Dir)
	if err != nil {
		return nil, fmt.Errorf("read image directory: %w", err)
	}
	manifest, manifestErr := loadCached(&c.manifest, filepath.Join(c.Dir, "manifest.json"))
	if manifestErr != nil && !errors.Is(manifestErr, os.ErrNotExist) {
		return nil, manifestErr
	}
	images := []ImageInfo{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".erofs") || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		// 이미지를 심볼릭 링크로 걸어 둔 경우에도 링크가 아니라 실제 파일의 크기와 시각을 보여 줍니다.
		info, err := os.Stat(filepath.Join(c.Dir, entry.Name()))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		if info.IsDir() {
			continue
		}
		image := ImageInfo{File: entry.Name(), Bytes: info.Size(), BuiltAt: stamp(info.ModTime())}
		if manifest != nil && manifest.Image == entry.Name() {
			image.Current, image.Described = true, true
			image.Version, image.SHA256, image.PackageCount = manifest.Version, manifest.SHA256, len(manifest.Packages)
			image.Sources = c.sourceStatus(manifest)
		}
		images = append(images, image)
	}
	sort.Slice(images, func(i, j int) bool {
		if images[i].Current != images[j].Current {
			return images[i].Current
		}
		return images[i].BuiltAt > images[j].BuiltAt
	})
	return images, nil
}

// Current는 매니페스트가 가리키는 이미지를 돌려준다. 없으면 nil이다.
func (c *Catalog) Current() (*ImageInfo, error) {
	images, err := c.List()
	if err != nil {
		return nil, err
	}
	for i := range images {
		if images[i].Current {
			return &images[i], nil
		}
	}
	return nil, nil
}

func (c *Catalog) sourceStatus(manifest *manifestFile) *SourceStatus {
	type key struct{ name, version string }
	required := map[key]bool{}
	for _, p := range manifest.Packages {
		required[key{p.Source, p.SourceVersion}] = true
	}
	status := &SourceStatus{State: SourcesNone, Total: len(required)}
	index, err := loadCached(&c.sources, filepath.Join(c.Dir, "sources", "index.json"))
	if err != nil {
		return status
	}
	status.Verified, status.Upstream = len(index.Verified), len(index.Upstream)
	switch {
	case index.ImageSHA256 != manifest.SHA256:
		status.State = SourcesStale
		status.Verified, status.Upstream = 0, 0
	case status.Verified >= status.Total && status.Total > 0:
		status.State = SourcesComplete
	default:
		status.State = SourcesSample
	}
	return status
}
