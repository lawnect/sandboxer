package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gorilla/websocket"

	"github.com/lawnect/sandboxer/internal/admin"
	"github.com/lawnect/sandboxer/internal/egress"
	"github.com/lawnect/sandboxer/internal/proxy"
	"github.com/lawnect/sandboxer/internal/session"
	"github.com/lawnect/sandboxer/internal/session/sessiontest"
)

const (
	publicHost   = "sandbox.test"
	publicOrigin = "https://" + publicHost
)

type logCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logCapture) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logCapture) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

type harness struct {
	t        *testing.T
	console  *admin.Console
	store    *admin.Store
	sessions *session.Manager
	server   *httptest.Server
	srv      *Server
	signer   *sessiontest.Signer
	actor    admin.Actor
	logs     *logCapture
	echoAddr string
}

// newHarness는 실제 관리 저장소(SQLite)와 세션 관리자, 운영 서버를 띄운다. 바깥으로 나가는 연결만 에코 서버로 가로챈다.
func newHarness(t *testing.T) *harness { return newHarnessWith(t, nil) }

// newHarnessWith는 newHarness와 같고, 서버를 만들기 전에 옵션을 고칠 기회를 준다.
func newHarnessWith(t *testing.T, adjust func(*Options)) *harness {
	t.Helper()
	h := &harness{t: t, logs: &logCapture{}, signer: sessiontest.NewEd25519("ed-1")}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	imageDir := t.TempDir()
	for name, body := range map[string]string{
		"manifest.json": `{"image":"guest.erofs"}`, "guest.erofs": "erofs-bytes", "chunks.json": "{}",
	} {
		if err := os.WriteFile(filepath.Join(imageDir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	assets := fstest.MapFS{
		"index.html":       {Data: []byte("<!doctype html>page")},
		"admin/index.html": {Data: []byte("admin")},
		"assets/app.js":    {Data: []byte("console.log(1)")},
	}
	holder := egress.NewHolder(nil)
	params := admin.PasswordParams{Time: 1, Memory: 8, Threads: 1}
	console, err := admin.New(context.Background(), admin.Config{
		Listen: "127.0.0.1:0", DataDir: t.TempDir(), ImageDir: imageDir, Assets: assets, Egress: holder,
		Store: admin.Options{PasswordParams: &params},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { console.Close() })
	h.console, h.store = console, console.Store()

	ctx := context.Background()
	path, err := h.store.PrepareSetupCode(ctx)
	if err != nil || path == "" {
		t.Fatalf("setup code: %q %v", path, err)
	}
	code, _ := os.ReadFile(path)
	owner, perr := h.store.Setup(ctx, strings.TrimSpace(string(code)), "owner", "correct horse battery", admin.Actor{IP: "192.0.2.1"})
	if perr != nil {
		t.Fatal(perr)
	}
	h.actor = admin.Actor{ID: owner.ID, Name: "owner", IP: "192.0.2.1"}
	enabled := true
	if _, perr := h.store.CreateHost(ctx, h.actor, admin.HostInput{
		ID: "acme", Name: "Acme", Enabled: &enabled, Origins: []string{"https://acme.example.com"},
		AuthorizeURL: "https://acme.example.com/a", WebSocketURL: "wss://acme.example.com/w",
		Keys: []admin.KeyInput{{KID: "ed-1", PublicKey: h.signer.JWK()}},
	}); perr != nil {
		t.Fatal(perr)
	}

	h.echoAddr = startEcho(t)
	h.sessions, err = session.NewManager(session.Config{ProxyID: publicHost, Directory: Directory{Store: h.store}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.sessions.Close)
	WatchHosts(h.store, h.sessions)

	connector := &proxy.Connector{
		Own: proxy.StaticOwn(),
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("203.0.113.9")}, nil
		},
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", h.echoAddr)
		},
	}
	options := Options{PublicURL: publicOrigin, ImageDir: imageDir, Assets: assets, Egress: holder, Sessions: h.sessions, Hosts: h.store, Connector: connector}
	if adjust != nil {
		adjust(&options)
	}
	s, err := New(options)
	if err != nil {
		t.Fatal(err)
	}
	h.srv = s
	h.server = httptest.NewServer(s.Handler())
	t.Cleanup(h.server.Close)
	return h
}

func startEcho(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer conn.Close(); io.Copy(conn, conn) }()
		}
	}()
	return ln.Addr().String()
}

// do는 공개 호스트 이름으로 요청을 보낸다(테스트 서버의 실제 주소는 127.0.0.1이다).
func (h *harness) do(method, path string, header map[string]string, body io.Reader) *http.Response {
	h.t.Helper()
	req, err := http.NewRequest(method, h.server.URL+path, body)
	if err != nil {
		h.t.Fatal(err)
	}
	req.Host = publicHost
	for k, v := range header {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { res.Body.Close() })
	return res
}

func (h *harness) exchange(token, existing string) (status int, id, expires string) {
	h.t.Helper()
	body, _ := json.Marshal(map[string]string{"token": token, "session": existing})
	res := h.do("POST", "/sessions", map[string]string{"Origin": publicOrigin, "Content-Type": "application/json"}, bytes.NewReader(body))
	var out struct{ Session, ExpiresAt string }
	json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out.Session, out.ExpiresAt
}

func (h *harness) token(lifetime time.Duration) string {
	return h.signer.Sign(sessiontest.NewClaims("acme", publicHost, time.Now(), lifetime))
}

func (h *harness) dialWisp(id string) (*websocket.Conn, *http.Response, error) {
	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	return dialer.Dial("ws"+strings.TrimPrefix(h.server.URL, "http")+"/wisp/"+id+"/", http.Header{"Origin": {publicOrigin}, "Host": {publicHost}})
}

func wispFrame(kind byte, id uint32, payload []byte) []byte {
	out := make([]byte, 5+len(payload))
	out[0] = kind
	binary.LittleEndian.PutUint32(out[1:], id)
	copy(out[5:], payload)
	return out
}

// echoes는 스트림 하나를 열어 "ping"이 되돌아오는지 본다.
func echoes(t *testing.T, conn *websocket.Conn, id uint32) {
	t.Helper()
	payload := append([]byte{1, 80, 0}, "echo.test"...)
	conn.WriteMessage(websocket.BinaryMessage, wispFrame(1, id, payload))
	conn.WriteMessage(websocket.BinaryMessage, wispFrame(2, id, []byte("ping")))
	for {
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, b, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("waiting for the echo: %v", err)
		}
		if b[0] == 4 && binary.LittleEndian.Uint32(b[1:]) == id {
			t.Fatalf("stream closed with %#x", b[5])
		}
		if b[0] == 2 && binary.LittleEndian.Uint32(b[1:]) == id {
			if string(b[5:]) != "ping" {
				t.Fatalf("echoed %q", b[5:])
			}
			return
		}
	}
}

func TestPageNeedsTheRightHostAndCarriesIsolationHeaders(t *testing.T) {
	h := newHarness(t)
	res := h.do("GET", "/", nil, nil)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	for name, want := range map[string]string{
		"Cross-Origin-Opener-Policy":   "same-origin",
		"Cross-Origin-Embedder-Policy": "require-corp",
		"Strict-Transport-Security":    "max-age=31536000",
		"X-Content-Type-Options":       "nosniff",
		"Referrer-Policy":              "no-referrer",
	} {
		if got := res.Header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	// 설정된 호스트(acme)의 WebSocket 출처만 connect-src에 더해진다.
	if csp := res.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "connect-src 'self' wss://"+publicHost+" wss://acme.example.com;") || strings.Contains(csp, "HOST") || strings.Contains(csp, "EXTRA") {
		t.Errorf("CSP = %q", csp)
	}
	for _, path := range []string{"/image/manifest.json", "/image/chunks.json", "/image/guest.erofs", "/assets/app.js"} {
		if res := h.do("GET", path, nil, nil); res.StatusCode != 200 {
			t.Errorf("%s: status %d", path, res.StatusCode)
		}
	}
	for _, path := range []string{"/image/other.erofs", "/admin", "/admin/", "/admin/index.html", "/../etc/passwd", "/nope"} {
		if res := h.do("GET", path, nil, nil); res.StatusCode == 200 {
			t.Errorf("%s was served", path)
		}
	}
	// 다른 Host 이름은 어떤 경로든 거절한다. /healthz만 Host를 보지 않는다.
	req, _ := http.NewRequest("GET", h.server.URL+"/", nil)
	req.Host = "evil.example"
	other, err := http.DefaultClient.Do(req)
	if err != nil || other.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign Host: %v %v", other, err)
	}
	other.Body.Close()
	req, _ = http.NewRequest("GET", h.server.URL+"/healthz", nil)
	req.Host = "evil.example"
	health, err := http.DefaultClient.Do(req)
	if err != nil || health.StatusCode != 200 {
		t.Fatalf("healthz: %v %v", health, err)
	}
	health.Body.Close()
}

func TestWispAndDNSStayClosedWithoutAProxySession(t *testing.T) {
	h := newHarness(t)
	for _, path := range []string{"/wisp/", "/wisp/short", "/wisp/" + strings.Repeat("A", 43), "/wisp/" + strings.Repeat("A", 43) + "/"} {
		if _, res, err := h.dialWisp(strings.TrimSuffix(strings.TrimPrefix(path, "/wisp/"), "/")); err == nil || res == nil || res.StatusCode != http.StatusNotFound {
			t.Errorf("%s: err=%v res=%v", path, err, res)
		}
	}
	if res := h.do("GET", "/dns?name=example.com", map[string]string{"X-Guest-DNS": "1"}, nil); res.StatusCode != http.StatusUnauthorized {
		t.Errorf("DNS without a session: %d", res.StatusCode)
	}
	if res := h.do("GET", "/dns?name=example.com", map[string]string{"X-Guest-DNS": "1", "X-Sandboxer-Session": strings.Repeat("A", 43)}, nil); res.StatusCode != http.StatusUnauthorized {
		t.Errorf("DNS with an unknown session: %d", res.StatusCode)
	}
	// 세션 교환은 같은 출처에서만 받는다.
	body := strings.NewReader(`{"token":"x"}`)
	if res := h.do("POST", "/sessions", map[string]string{"Origin": "https://evil.example", "Content-Type": "application/json"}, body); res.StatusCode != http.StatusForbidden {
		t.Errorf("foreign origin: %d", res.StatusCode)
	}
	if res := h.do("GET", "/sessions", map[string]string{"Origin": publicOrigin}, nil); res.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET /sessions: %d", res.StatusCode)
	}
}

// TestSessionFromTokenToExpiry는 브리프의 정상 흐름을 처음부터 끝까지 본다: JWT → 세션 → Wisp → 연장 → 만료로 끊김.
func TestSessionFromTokenToExpiry(t *testing.T) {
	h := newHarness(t)
	status, id, firstExpiry := h.exchange(h.token(2*time.Second), "")
	if status != http.StatusCreated || !session.ValidID(id) {
		t.Fatalf("exchange: %d %q", status, id)
	}

	// DNS는 세션 id가 있어야 답한다.
	dns := h.do("GET", "/dns?name=example.com", map[string]string{"X-Guest-DNS": "1", "X-Sandboxer-Session": id}, nil)
	if dns.StatusCode != 200 {
		t.Fatalf("DNS with a session: %d", dns.StatusCode)
	}

	conn, _, err := h.dialWisp(id)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, b, err := conn.ReadMessage(); err != nil || b[0] != 3 {
		t.Fatalf("initial credit frame: %v %v", b, err)
	}
	echoes(t, conn, 1)

	// 같은 세션의 두 번째 연결은 거절한다.
	if _, res, err := h.dialWisp(id); err == nil || res == nil || res.StatusCode != http.StatusConflict {
		t.Fatalf("second connection: err=%v res=%v", err, res)
	}

	// 만료 전에 새 JWT로 연장하면 같은 세션이 이어진다.
	status, same, extended := h.exchange(h.token(5*time.Second), id)
	if status != http.StatusOK || same != id || extended <= firstExpiry {
		t.Fatalf("extend: %d %q %s -> %s", status, same, firstExpiry, extended)
	}
	time.Sleep(2500 * time.Millisecond) // 원래 만료 시각이 지났다
	echoes(t, conn, 2)

	// 연장된 만료에서 연결이 닫힌다(정책 위반 코드와 이유).
	conn.SetReadDeadline(time.Now().Add(8 * time.Second))
	for {
		_, _, err = conn.ReadMessage()
		if err != nil {
			break
		}
	}
	var closed *websocket.CloseError
	if !asCloseError(err, &closed) || closed.Code != websocket.ClosePolicyViolation || closed.Text != "proxy session expired" {
		t.Fatalf("the connection ended with %v", err)
	}
	if _, res, err := h.dialWisp(id); err == nil || res == nil || res.StatusCode != http.StatusNotFound {
		t.Fatalf("after expiry: err=%v res=%v", err, res)
	}
	if res := h.do("GET", "/dns?name=example.com", map[string]string{"X-Guest-DNS": "1", "X-Sandboxer-Session": id}, nil); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("DNS after expiry: %d", res.StatusCode)
	}
}

func asCloseError(err error, into **websocket.CloseError) bool {
	ce, ok := err.(*websocket.CloseError)
	if ok {
		*into = ce
	}
	return ok
}

// TestDisablingTheHostInTheConsoleEndsOpenConnections는 콘솔에서 호스트를 끄면 재시작 없이 열린 연결이 닫힘을 본다.
func TestDisablingTheHostInTheConsoleEndsOpenConnections(t *testing.T) {
	h := newHarness(t)
	_, id, _ := h.exchange(h.token(5*time.Minute/2), "")
	conn, _, err := h.dialWisp(id)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	conn.ReadMessage()
	echoes(t, conn, 1)

	host, perr := h.store.GetHost(context.Background(), "acme")
	if perr != nil {
		t.Fatal(perr)
	}
	if _, perr := h.store.UpdateHost(context.Background(), h.actor, "acme", admin.HostUpdate{Name: host.Name, Origins: host.Origins, AuthorizeURL: host.AuthorizeURL, WebSocketURL: host.WebSocketURL, Enabled: false}); perr != nil {
		t.Fatal(perr)
	}
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var err2 error
	for err2 == nil {
		_, _, err2 = conn.ReadMessage()
	}
	var closed *websocket.CloseError
	if !asCloseError(err2, &closed) || closed.Text != "proxy session revoked" {
		t.Fatalf("the connection ended with %v", err2)
	}
	// 꺼진 호스트의 새 토큰도 거절한다.
	if status, _, _ := h.exchange(h.token(time.Minute), ""); status != http.StatusUnauthorized {
		t.Fatalf("exchange for a disabled host: %d", status)
	}
}

// TestLogsNeverHoldTheSessionID는 접근 로그·세션 로그·Wisp 로그 어디에도 세션 id와 토큰이 없고, 경로는 가려져 있음을 본다.
func TestLogsNeverHoldTheSessionID(t *testing.T) {
	h := newHarness(t)
	token := h.token(time.Minute)
	_, id, _ := h.exchange(token, "")
	conn, _, err := h.dialWisp(id)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	conn.ReadMessage()
	echoes(t, conn, 1)
	h.do("GET", "/dns?name=example.com&session="+id, map[string]string{"X-Guest-DNS": "1", "X-Sandboxer-Session": id}, nil)
	h.dialWisp(id) // 거절되는 두 번째 연결도 로그를 남긴다
	conn.Close()
	time.Sleep(300 * time.Millisecond) // 서버가 연결 종료 로그를 쓸 시간

	logs := h.logs.String()
	if strings.Contains(logs, id) || strings.Contains(logs, token) || strings.Contains(logs, strings.Split(token, ".")[2]) {
		t.Fatalf("the logs hold a secret:\n%s", logs)
	}
	for _, want := range []string{"path=/wisp/[session]/", "query=\"name=example.com&session=[session]\"", "path=/sessions", "proxy session opened"} {
		if !strings.Contains(logs, want) {
			t.Errorf("the logs lack %q:\n%s", want, logs)
		}
	}
}

func TestNewRejectsBadPublicURLs(t *testing.T) {
	for _, raw := range []string{"", "sandbox.example.com", "ftp://x.example", "https://", "https://user@x.example", "https://x.example/path", "https://x.example/?q=1"} {
		if _, err := ProxyIDFor(raw); err == nil {
			t.Errorf("%q was accepted", raw)
		}
	}
	if id, err := ProxyIDFor("https://Sandbox.Example.com:8443/"); err != nil || id != "sandbox.example.com" {
		t.Errorf("ProxyIDFor = %q, %v", id, err)
	}
}

// 페이지가 `#host=`로 읽는 공개 정보: 이름과 두 주소만 나가고, 없는 호스트와 꺼진 호스트는 같은 404다.
func TestHostPublicInformation(t *testing.T) {
	h := newHarness(t)
	res := h.do("GET", "/hosts/acme", nil, nil)
	if res.StatusCode != 200 || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("status %d, cache %q", res.StatusCode, res.Header.Get("Cache-Control"))
	}
	var body map[string]any
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"id": "acme", "name": "Acme", "authorizeUrl": "https://acme.example.com/a", "websocketUrl": "wss://acme.example.com/w", "proxySessions": true}
	if len(body) != len(want) {
		t.Errorf("body = %v", body)
	}
	for key, value := range want {
		if body[key] != value {
			t.Errorf("%s = %v, want %v", key, body[key], value)
		}
	}
	for _, path := range []string{"/hosts/missing", "/hosts/", "/hosts/acme/keys", "/hosts/" + strings.Repeat("a", 64)} {
		if res := h.do("GET", path, nil, nil); res.StatusCode != 404 {
			t.Errorf("%s: status %d", path, res.StatusCode)
		}
	}
	if res := h.do("POST", "/hosts/acme", nil, nil); res.StatusCode != 405 {
		t.Errorf("POST: status %d", res.StatusCode)
	}
	// 끄면 없는 호스트와 같은 404가 되고, CSP에서도 빠진다(재시작 없이).
	host, _ := h.store.GetHost(context.Background(), "acme")
	if _, perr := h.store.UpdateHost(context.Background(), h.actor, "acme", admin.HostUpdate{Name: host.Name, Origins: host.Origins, AuthorizeURL: host.AuthorizeURL, WebSocketURL: host.WebSocketURL, Enabled: false}); perr != nil {
		t.Fatal(perr)
	}
	if res := h.do("GET", "/hosts/acme", nil, nil); res.StatusCode != 404 {
		t.Errorf("a disabled host answered %d", res.StatusCode)
	}
	if csp := h.do("GET", "/", nil, nil).Header.Get("Content-Security-Policy"); strings.Contains(csp, "acme.example.com") {
		t.Errorf("a disabled host is still in the CSP: %q", csp)
	}
}
