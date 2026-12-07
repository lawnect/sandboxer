package admin

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/lawnect/sandboxer/internal/clientaddr"
	"github.com/lawnect/sandboxer/internal/egress"
	"github.com/lawnect/sandboxer/internal/tlsmode"
)

// Config는 관리 콘솔을 띄우는 데 필요한 값이다.
type Config struct {
	Listen   string // 관리 리스너 주소
	DataDir  string
	ImageDir string
	// Assets는 빌드한 화면이다(admin/index.html과 assets/).
	Assets fs.FS
	// Egress는 콘솔이 저장한 네트워크 정책을 Wisp에 전하는 통로다. 없으면 만든다.
	Egress *egress.Holder
	// AllowedHosts는 Host 헤더로 받아 줄 이름이다. 루프백 이름은 늘 받는다.
	AllowedHosts []string
	Builder      BuilderConfig
	Store        Options
	// Trust는 X-Forwarded-For·X-Forwarded-Proto를 믿어 줄 프록시 목록이다. nil이면 루프백만 믿는다.
	// 로그인 제한·감사 기록의 IP와 세션 쿠키의 Secure 판정이 이 목록을 따른다.
	Trust *clientaddr.Trust
	// TLS가 있으면 관리 리스너가 이 설정으로 TLS를 쓴다(서버가 TLS를 직접 끝내는 방식에서 루프백이 아닌 주소에 열 때).
	TLS *tls.Config
	// SSOPublicURL과 SSOHTTPClient는 시험에서 OIDC 리디렉션 기준 출처와 HTTP 클라이언트를 지정할 때 쓴다.
	// 운영에서는 AllowedHosts(--admin-host)의 첫 비루프백 이름과 기본 HTTPS 클라이언트를 쓴다.
	SSOPublicURL  string
	SSOHTTPClient *http.Client
}

const csp = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; font-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'self'; object-src 'none'; frame-ancestors 'none'; require-trusted-types-for 'script'; trusted-types svelte-trusted-html"

// Console은 관리 리스너 하나다. http.Handler로도 쓸 수 있다.
type Console struct {
	cfg      Config
	store    *Store
	catalog  *Catalog
	builder  *Builder
	egress   *egress.Holder
	egressMu sync.Mutex
	mux      *http.ServeMux
	hosts    map[string]bool
	sso      ssoState
	// patterns는 등록된 API 경로 목록이다. 모든 보호 경로를 시험이 빠짐없이 훑게 하려는 것이다.
	patterns []routePattern
}

type routePattern struct {
	pattern string // "GET /hosts/{id}" 꼴(접두사 제외)
	auth    bool
}

// New는 데이터 폴더를 열고(마이그레이션 포함) 저장된 네트워크 정책을 Wisp 쪽 Holder에 올린 뒤 콘솔을 만든다.
// 첫 관리자가 없으면 일회용 설정 코드를 파일로 만들고 그 경로만 로그에 남긴다.
func New(ctx context.Context, cfg Config) (*Console, error) {
	store, err := Open(cfg.DataDir, cfg.Store)
	if err != nil {
		return nil, err
	}
	c, err := newConsole(ctx, store, cfg)
	if err != nil {
		store.Close()
		return nil, err
	}
	return c, nil
}

func newConsole(ctx context.Context, store *Store, cfg Config) (*Console, error) {
	if cfg.Egress == nil {
		cfg.Egress = egress.NewHolder(nil)
	}
	cfg.Builder.ImageDir = cfg.ImageDir
	builder, err := NewBuilder(store, cfg.Builder)
	if err != nil {
		return nil, err
	}
	c := &Console{cfg: cfg, store: store, catalog: &Catalog{Dir: cfg.ImageDir}, builder: builder, egress: cfg.Egress, hosts: map[string]bool{}}
	policy, err := store.Policy(ctx)
	if err != nil {
		return nil, fmt.Errorf("load the saved network policy: %w", err)
	}
	c.egress.Set(policy)
	if err := store.SyncSoftwareFiles(ctx); err != nil {
		return nil, fmt.Errorf("write the software lists for the image tool: %w", err)
	}
	path, err := store.PrepareSetupCode(ctx)
	if err != nil {
		return nil, fmt.Errorf("prepare the setup code: %w", err)
	}
	if path != "" {
		// 코드 자체는 로그에 남기지 않는다. 서버를 연 사람만 이 파일을 읽을 수 있다(0600).
		slog.Info("no administrator exists yet: read the one-time setup code from this file", "file", path)
	}
	for _, name := range append([]string{"localhost", "127.0.0.1", "::1"}, cfg.AllowedHosts...) {
		host := strings.TrimSpace(name)
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if host = strings.ToLower(strings.Trim(host, "[]")); host != "" {
			c.hosts[host] = true
		}
	}
	if host, _, err := net.SplitHostPort(cfg.Listen); err == nil && host != "" && host != "0.0.0.0" && host != "::" {
		c.hosts[strings.ToLower(host)] = true
	}
	c.mux = http.NewServeMux()
	c.routes()
	return c, nil
}

// Store는 시험이나 다른 쓰기 경로가 쓰는 저장소다.
func (c *Console) Store() *Store { return c.store }

// Close는 돌고 있는 이미지 빌드를 멈추고 저장소를 닫는다.
func (c *Console) Close() error {
	c.builder.Close()
	return c.store.Close()
}

// Serve는 ctx가 끝날 때까지 관리 리스너를 연다. 끝나면 정리하고 nil을 돌려준다.
func (c *Console) Serve(ctx context.Context) error {
	ln, err := net.Listen("tcp", c.cfg.Listen)
	if err != nil {
		return fmt.Errorf("admin console: %w", err)
	}
	defer ln.Close()
	scheme := "http"
	if c.cfg.TLS != nil {
		scheme = "https"
		ln = tls.NewListener(ln, c.cfg.TLS)
	} else if host, _, err := net.SplitHostPort(ln.Addr().String()); err == nil {
		if ip, perr := net.ResolveIPAddr("ip", host); perr == nil && !ip.IP.IsLoopback() {
			slog.Warn("the admin console listens on a non-loopback address; put TLS in front of it and list the public name with --admin-host", "address", ln.Addr().String())
		}
	}
	slog.Info("admin console listening", "address", scheme+"://"+ln.Addr().String())
	server := &http.Server{
		Handler: c, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 90 * time.Second,
		ErrorLog: tlsmode.ErrorLog(),
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if server.Shutdown(shutdown) != nil {
				server.Close()
			}
		case <-done:
		}
	}()
	err = server.Serve(ln)
	if closeErr := c.Close(); closeErr != nil {
		slog.Warn("closing the admin console", "error", closeErr)
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (c *Console) hostAllowed(hostHeader string) bool {
	host := hostHeader
	if h, _, err := net.SplitHostPort(hostHeader); err == nil {
		host = h
	}
	return c.hosts[strings.ToLower(strings.Trim(host, "[]"))]
}

// ServeHTTP는 접속 IP를 정하고(믿는 프록시의 머리글만 읽음) 보안 머리글을 붙이고 Host를 확인한 뒤 API나 화면 파일로 나눈다.
func (c *Console) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r = c.cfg.Trust.Resolve(r)
	h := w.Header()
	h.Set("Content-Security-Policy", csp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("X-Frame-Options", "DENY")
	if secureRequest(r) && !c.isLocalAdminRequest(r) {
		h.Set("Strict-Transport-Security", "max-age=31536000")
	}
	if !c.hostAllowed(r.Host) {
		// DNS 재바인딩으로 다른 이름이 이 포트를 가리키게 해도 콘솔은 열리지 않는다.
		slog.Warn("admin console request refused: unexpected Host header", "host", r.Host, "ip", clientIP(r), "path", r.URL.Path)
		http.Error(w, "invalid host", http.StatusForbidden)
		return
	}
	if strings.HasPrefix(r.URL.Path, apiPrefix+"/") {
		c.mux.ServeHTTP(w, r)
		return
	}
	c.serveScreen(w, r)
}

// serveScreen은 빌드한 화면을 준다. 파일이 아닌 주소(/hosts, /ko/network 등)는 모두 화면의 진입 페이지다.
func (c *Console) serveScreen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "assets" || strings.HasPrefix(name, "assets/") {
		if info, err := fs.Stat(c.cfg.Assets, name); err != nil || !info.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		http.ServeFileFS(w, r, c.cfg.Assets, name)
		return
	}
	if name != "" && strings.Contains(path.Base(name), ".") {
		// 파일 이름처럼 보이는 주소는 화면 경로가 아니다.
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.ServeFileFS(w, r, c.cfg.Assets, "admin/index.html")
}
