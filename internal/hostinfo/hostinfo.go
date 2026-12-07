// Package hostinfo는 샌드박스 페이지가 `#host=<id>`로 시작할 때 서버에서 읽는 호스트 공개 정보와, 그 호스트들의 WebSocket 출처를 CSP에 싣는 일을 맡는다.
//
// ## 목적
//   - 페이지는 URL로 받은 주소로 가지 않는다. 호스트 id만 받아 이 배포가 설정한 호스트의 표시 이름·로그인 왕복 주소·WebSocket 주소를 서버에서 읽는다.
//   - 페이지의 CSP connect-src는 설정된 호스트의 WebSocket 출처만 더 허용한다. 호스트를 더하면 재시작 없이 따라간다.
//
// ## 파이프라인
//
//	GET /hosts/<id> → [Handler] → 저장소의 PublicHost → JSON
//	모든 응답의 CSP → [ConnectSources.Extra] → 설정된 호스트의 wss 출처
//
// ## 불변식
//   - 공개 정보는 이름과 두 주소와 프록시 세션 사용 여부뿐이다. 키·허용 출처·사용 여부는 내보내지 않는다.
//   - 없는 호스트, 꺼진 호스트, 주소가 비어 있는 호스트는 모두 같은 404다. 호스트 id가 있는지 알아내는 데 쓰이지 않는다.
//   - 저장소를 읽지 못하면 CSP는 추가 출처 없이 가장 좁게 나간다(열어 주지 않는 쪽으로 실패한다).
package hostinfo

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/lawnect/sandboxer/internal/admin"
)

// Lookup은 호스트 설정 저장소다. [admin.Store]가 채운다.
type Lookup interface {
	PublicHost(ctx context.Context, id string) (admin.PublicHost, error)
	WebSocketOrigins(ctx context.Context) ([]string, error)
	HostsVersion() uint64
}

type response struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	AuthorizeURL string `json:"authorizeUrl"`
	WebSocketURL string `json:"websocketUrl"`
	// ProxySessions는 이 서버가 프록시 세션(POST /sessions)을 요구하는지다. 개발 서버는 요구하지 않는다.
	ProxySessions bool `json:"proxySessions"`
}

// Handler는 GET /hosts/<id>를 답한다.
type Handler struct {
	Lookup        Lookup
	ProxySessions bool
}

func (h Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/hosts/")
	if h.Lookup == nil || id == "" || strings.Contains(id, "/") || len(id) > 63 {
		http.NotFound(w, r)
		return
	}
	host, err := h.Lookup.PublicHost(r.Context(), id)
	if errors.Is(err, admin.ErrNotLaunchable) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		slog.Error("reading a host for the sandbox page failed", "host", clip(id), "error", err)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response{ID: host.ID, Name: host.Name, AuthorizeURL: host.AuthorizeURL, WebSocketURL: host.WebSocketURL, ProxySessions: h.ProxySessions})
}

func clip(s string) string {
	if len(s) > 80 {
		return s[:80] + "..."
	}
	return s
}

// ConnectSources는 CSP connect-src에 더할 호스트 WebSocket 출처를 설정 판 번호가 바뀔 때만 다시 읽는다.
type ConnectSources struct {
	Lookup Lookup

	mu      sync.Mutex
	fetchMu sync.Mutex
	version uint64
	loaded  bool
	text    string
}

// Extra는 connect-src 뒤에 붙일 문자열이다(없으면 빈 문자열, 있으면 앞에 공백).
func (c *ConnectSources) Extra(ctx context.Context) string {
	if c == nil || c.Lookup == nil {
		return ""
	}
	c.mu.Lock()
	version := c.Lookup.HostsVersion()
	if c.loaded && c.version == version {
		text := c.text
		c.mu.Unlock()
		return text
	}
	c.mu.Unlock()

	c.fetchMu.Lock()
	defer c.fetchMu.Unlock()
	c.mu.Lock()
	version = c.Lookup.HostsVersion()
	if c.loaded && c.version == version {
		text := c.text
		c.mu.Unlock()
		return text
	}
	c.mu.Unlock()

	// 한 요청의 취소가 공용 캐시 갱신을 중단하지 않게 분리된 짧은 문맥으로 읽는다.
	queryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	origins, err := c.Lookup.WebSocketOrigins(queryCtx)
	if err != nil {
		slog.Error("reading the host connection origins failed; the page policy stays narrow", "error", err)
		return ""
	}
	var b strings.Builder
	for _, origin := range origins {
		b.WriteByte(' ')
		b.WriteString(origin)
	}
	text := b.String()
	c.mu.Lock()
	if !c.loaded || version >= c.version {
		c.text, c.version, c.loaded = text, version, true
	}
	c.mu.Unlock()
	return text
}
