// Package server는 운영 모드(sandboxer serve)의 샌드박스 페이지 서버다.
//
// ## 목적
//   - 개발 서버와 달리 프록시 세션이 있어야만 Wisp와 게스트 DNS를 연다. 세션은 호스트가 서명한 JWT로만 열린다.
//   - TLS는 세 방식 중 하나다. 앞단 리버스 프록시(Caddy·nginx 등)가 끝내면 이 서버는 평문 HTTP를 받고(proxy),
//     서버가 직접 끝내면 같은 핸들러를 TLS 리스너에 올린다(acme·files, [Server.ServeTLS]). 어느 쪽이든 공개 주소(PublicURL)와 같은 Host·Origin만 받는다.
//   - 실제 접속 IP는 [clientaddr]가 정한다. 믿는 프록시(--trusted-proxies)에서 온 요청의 X-Forwarded-*만 읽는다.
//
// ## 파이프라인
//
//	(앞단 프록시 또는 TLS 리스너) → [Server.Handler] → 접속 IP·https 판정 → Host 확인 → 보안 머리글 → 경로 분기
//	  /healthz  → 200
//	  /sessions → [session.Handler] (JWT → 세션 id)
//	  /wisp/<id> → [session.Manager.Attach] → [proxy.Wisp.Serve]
//	  /dns      → 세션 확인 → [proxy.DNS]
//	  /image/…, 페이지 파일 → 정적 파일
//
// ## 불변식
//   - 세션 없이 Wisp·DNS를 열지 않는다(404·401). 세션 id는 접근 로그의 경로·질의에서 가린다.
//   - 관리 콘솔 화면 파일(/admin/…)은 이 주소에서 내주지 않는다. 콘솔은 자기 주소에서만 열린다.
//   - 공개 주소와 다른 Host는 403이다(DNS 재바인딩·잘못된 가상 호스트 방어). /healthz만 Host를 보지 않는다.
//   - 크로스 오리진 격리 머리글(COOP·COEP)과 CSP는 모든 응답에 붙는다. 공개 주소가 https면 HSTS도 붙는다.
//     서버가 TLS를 직접 끝내는 방식(DirectTLS)에서는 TLS로 받은 응답에만 붙인다.
//   - 공개 주소가 https인데 믿는 프록시가 https라고 알리지 않은 요청이 오면 이유(믿는 목록 밖의 주소인지, 머리글이 없는지)와 함께 경고를 한 번 남긴다.
package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/lawnect/sandboxer/internal/clientaddr"
	"github.com/lawnect/sandboxer/internal/egress"
	"github.com/lawnect/sandboxer/internal/hostinfo"
	"github.com/lawnect/sandboxer/internal/proxy"
	"github.com/lawnect/sandboxer/internal/session"
	"github.com/lawnect/sandboxer/internal/tlsmode"
)

// policy는 페이지의 CSP다. HOST는 공개 호스트로 바뀐다. 개발 서버의 정책과 같은 모양이다(WebSocket만 wss).
const policy = "default-src 'none'; script-src 'self' 'wasm-unsafe-eval'; style-src 'self'; worker-src 'self'; connect-src 'self' SCHEME://HOST EXTRA; img-src 'self'; font-src 'self'; base-uri 'none'; object-src 'none'; frame-ancestors 'none'; require-trusted-types-for 'script'; trusted-types sandboxer-workers svelte-trusted-html sandboxer-chunk-cache"

// Options는 운영 서버의 설정이다.
type Options struct {
	// PublicURL은 이용자 브라우저가 보는 주소다(예: https://sandbox.example.com). 경로·질의 없이 출처만 쓴다.
	PublicURL string
	ImageDir  string
	// Assets는 빌드한 페이지 파일이다(index.html과 assets/, sdk/).
	Assets fs.FS
	Egress *egress.Holder
	// Sessions는 프록시 세션 관리자다. 필수다.
	Sessions *session.Manager
	// Hosts는 호스트 설정 저장소다. 페이지가 `#host=`로 읽는 공개 정보와 CSP에 싣는 호스트 WebSocket 출처를 여기서 얻는다. 필수다.
	Hosts hostinfo.Lookup
	// Connector를 비우면 기본 연결기(시스템 DNS, 서버 자신의 주소 차단)를 쓴다. 시험에서 실제 연결을 가로챌 때만 채운다.
	Connector *proxy.Connector
	// Trust는 X-Forwarded-For·X-Forwarded-Proto를 믿어 줄 프록시 목록이다. nil이면 루프백만 믿는다.
	Trust *clientaddr.Trust
	// DirectTLS는 이 서버가 TLS를 직접 끝낸다는 뜻이다(acme·files). 이 경우 HSTS는 TLS로 받은 요청에만 붙인다.
	DirectTLS bool
}

// Server는 [Options]로 만든 핸들러다.
type Server struct {
	handler http.Handler
	origin  string
	host    string
	trust   *clientaddr.Trust

	// warnedUntrusted·warnedNoProto는 "공개 주소는 https인데 https라는 알림이 없다" 경고를 이유마다 한 번만 내려는 장치다.
	warnedUntrusted, warnedNoProto sync.Once
}

// ProxyIDFor는 PublicURL에서 기본 프록시 id(포트 없는 호스트 이름)를 계산한다.
func ProxyIDFor(publicURL string) (string, error) {
	u, _, err := parsePublicURL(publicURL)
	if err != nil {
		return "", err
	}
	return strings.ToLower(u.Hostname()), nil
}

func parsePublicURL(raw string) (*url.URL, string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, "", errors.New("the public URL must look like https://sandbox.example.com (scheme and host, no path)")
	}
	origin := u.Scheme + "://" + strings.ToLower(u.Host)
	return u, origin, nil
}

// LoadImage는 이미지 폴더의 manifest가 가리키는 파일이 모두 있는지 확인하고 이미지 파일 이름을 돌려준다.
func LoadImage(dir string) (string, error) {
	var m struct{ Image string }
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return "", err
	}
	if err = json.Unmarshal(data, &m); err != nil {
		return "", fmt.Errorf("manifest.json: %w", err)
	}
	if filepath.Base(m.Image) != m.Image || !strings.HasSuffix(m.Image, ".erofs") {
		return "", errors.New("invalid image filename")
	}
	for _, file := range []string{filepath.Join(dir, m.Image), filepath.Join(dir, "chunks.json")} {
		if _, err := os.Stat(file); err != nil {
			return "", err
		}
	}
	return m.Image, nil
}

// New는 설정을 확인하고 핸들러를 만든다.
func New(o Options) (*Server, error) {
	u, origin, err := parsePublicURL(o.PublicURL)
	if err != nil {
		return nil, err
	}
	if o.Sessions == nil || o.Egress == nil || o.Assets == nil || o.Hosts == nil {
		return nil, errors.New("sessions, egress policy, page assets and the host settings are required")
	}
	image, err := LoadImage(o.ImageDir)
	if err != nil {
		return nil, err
	}
	if _, err := fs.Stat(o.Assets, "index.html"); err != nil {
		return nil, fmt.Errorf("build the page with npm run build: %w", err)
	}
	connector := o.Connector
	if connector == nil {
		own, err := proxy.NewOwnAddrs()
		if err != nil {
			return nil, err
		}
		connector = &proxy.Connector{Own: own}
	}
	s := &Server{origin: origin, host: strings.ToLower(u.Host), trust: o.Trust}
	wsScheme := "wss"
	if u.Scheme == "http" {
		wsScheme = "ws"
	}
	// EXTRA는 응답마다 설정된 호스트의 WebSocket 출처로 채운다. 호스트를 더하면 재시작 없이 따라간다.
	csp := strings.NewReplacer("SCHEME", wsScheme, "HOST", strings.ToLower(u.Host)).Replace(policy)
	sources := &hostinfo.ConnectSources{Lookup: o.Hosts}
	hostPublic := hostinfo.Handler{Lookup: o.Hosts, ProxySessions: true}
	guestWisp := &proxy.Wisp{Connector: connector, Egress: o.Egress, CheckOrigin: func(r *http.Request) bool {
		return r.Header.Get("Origin") == origin
	}}
	guestDNS := &proxy.DNS{Connector: connector, Egress: o.Egress, Authorize: func(r *http.Request) error {
		if id := r.Header.Get("X-Sandboxer-Session"); session.ValidID(id) && o.Sessions.Valid(id) {
			return nil
		}
		return errors.New("the request carries no open proxy session")
	}}
	exchange := &session.Handler{Manager: o.Sessions, Origin: origin}
	assets := o.Assets
	publicHTTPS := u.Scheme == "https"
	direct := o.DirectTLS

	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.Header().Set("Cache-Control", "no-store")
			fmt.Fprintln(w, "ok")
			return
		}
		h := w.Header()
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Embedder-Policy", "require-corp")
		h.Set("Content-Security-Policy", strings.Replace(csp, " EXTRA;", sources.Extra(r.Context())+";", 1))
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		// 직접 TLS를 끝내는 방식에서는 TLS로 받은 응답에만 HSTS를 붙인다. 프록시 방식은 앞단이 TLS를 끝내므로 공개 주소가 https면 붙인다.
		if publicHTTPS && (!direct || r.TLS != nil) {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		if publicHTTPS && !direct {
			s.warnIfNotHTTPS(r)
		}
		if strings.ToLower(r.Host) != s.host {
			slog.Warn("request refused: unexpected Host header", "host", clipHost(r.Host), "ip", clientaddr.IP(r))
			http.Error(w, "invalid host", http.StatusForbidden)
			return
		}
		switch {
		case r.URL.Path == "/sessions":
			exchange.ServeHTTP(w, r)
			return
		case strings.HasPrefix(r.URL.Path, "/wisp/"):
			s.serveWisp(w, r, o.Sessions, guestWisp)
			return
		case r.URL.Path == "/dns":
			guestDNS.ServeHTTP(w, r)
			return
		case strings.HasPrefix(r.URL.Path, "/hosts/"):
			hostPublic.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/image/" + image, "/image/chunks.json", "/image/manifest.json":
			http.ServeFile(w, r, filepath.Join(o.ImageDir, filepath.Base(r.URL.Path)))
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" || name == "ko" || name == "ko/" {
			name = "index.html"
		}
		// 관리 콘솔 화면은 콘솔 주소에서만 연다. 대소문자를 구분하지 않는 파일시스템(--web-dir)에서도 /Admin/ 등으로 새지 않게 소문자로 비교한다.
		lower := strings.ToLower(name)
		if !fs.ValidPath(name) || lower == "admin" || strings.HasPrefix(lower, "admin/") {
			http.NotFound(w, r)
			return
		}
		st, err := fs.Stat(assets, name)
		if err != nil || !st.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		http.ServeFileFS(w, r, assets, name)
	})
	s.handler = s.trust.Wrap(accessLog(mux))
	return s, nil
}

// warnIfNotHTTPS는 공개 주소가 https인데 이 요청이 https라고 확인되지 않으면 이유를 경고로 남긴다. 이유마다 한 번이다.
// 잘못 붙인 프록시(믿는 목록에 빠졌거나 X-Forwarded-Proto를 안 싣는 프록시)를 운영자가 알아채게 하려는 것이다. 상태 확인은 프록시를 거치지 않으니 건너뛴다.
func (s *Server) warnIfNotHTTPS(r *http.Request) {
	info, ok := clientaddr.Lookup(r)
	if !ok || info.Secure {
		return
	}
	if !info.Proxied {
		s.warnedUntrusted.Do(func() {
			slog.Warn("the public URL is https but a request arrived over plain HTTP from an address that is not a trusted proxy, so its X-Forwarded-* headers are ignored; if a reverse proxy runs at this address, add it to --trusted-proxies",
				"peer", info.Peer, "trustedProxies", s.trust.String())
		})
		return
	}
	s.warnedNoProto.Do(func() {
		slog.Warn("the public URL is https but a request from a trusted proxy was not marked https: the proxy did not send X-Forwarded-Proto: https (or Forwarded: proto=https); configure it to, or the admin console will not treat these requests as https (its cookie is not marked Secure)",
			"peer", info.Peer)
	})
}

func clipHost(host string) string {
	if len(host) > 80 {
		return host[:80] + "..."
	}
	return host
}

// serveWisp는 /wisp/<세션 id>를 세션에 붙이고 Wisp 연결을 처리한다. 세션 하나에 연결 하나다.
func (s *Server) serveWisp(w http.ResponseWriter, r *http.Request, sessions *session.Manager, wisp *proxy.Wisp) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/wisp/"), "/")
	if !session.ValidID(id) {
		slog.Warn("wisp refused: the path carries no session id", "ip", clientaddr.IP(r))
		http.Error(w, "proxy session required", http.StatusNotFound)
		return
	}
	lease, err := sessions.Attach(id)
	switch {
	case errors.Is(err, session.ErrUnknownSession):
		slog.Warn("wisp refused: unknown or ended proxy session", "ip", clientaddr.IP(r))
		http.Error(w, "proxy session required", http.StatusNotFound)
		return
	case errors.Is(err, session.ErrSessionBusy):
		slog.Warn("wisp refused: the session already has a connection", "session", "(busy)", "ip", clientaddr.IP(r))
		http.Error(w, "proxy session already connected", http.StatusConflict)
		return
	case err != nil:
		slog.Error("wisp refused: attaching the session failed", "error", err)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	defer lease.Release()
	wisp.Serve(w, r, lease)
}

// Handler는 접근 로그까지 감싼 핸들러다.
func (s *Server) Handler() http.Handler { return s.handler }

// Origin은 이 서버의 공개 출처다.
func (s *Server) Origin() string { return s.origin }

// Serve는 ln에서 ctx가 끝날 때까지 받는다. 끝나면 진행 중인 요청을 잠시 기다린 뒤 닫고 nil을 돌려준다.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	return s.serve(ctx, ln, "http")
}

// ServeTLS는 ln 위에 cfg로 TLS를 올려 받는다. 나머지는 [Server.Serve]와 같다. 서버가 TLS를 직접 끝내는 방식(acme·files)이 쓴다.
func (s *Server) ServeTLS(ctx context.Context, ln net.Listener, cfg *tls.Config) error {
	return s.serve(ctx, tls.NewListener(ln, cfg), "https")
}

func (s *Server) serve(ctx context.Context, ln net.Listener, scheme string) error {
	server := &http.Server{
		Handler: s.handler, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32 << 10,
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
	slog.Info("sandbox page listening", "scheme", scheme, "address", ln.Addr().String(), "publicURL", s.origin)
	if err := server.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
