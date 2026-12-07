package proxy

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lawnect/sandboxer/internal/egress"
)

// seenRequest는 가짜 상위 프록시가 받은 요청 하나다.
type seenRequest struct {
	Method, URI, Host, Auth string
	Header                  http.Header
	Body                    []byte
	Conn                    int // 몇 번째 TCP 연결로 왔는지
}

// fakeUpstream은 절대 주소 요청을 받아 기록하고 respond가 정한 대로 답하는 상위 HTTP 프록시 흉내다.
type fakeUpstream struct {
	addr    string
	mu      sync.Mutex
	seen    []seenRequest
	conns   int
	respond func(n int, req *http.Request, body []byte) []byte
	// closeAfter가 true이면 응답 한 번 뒤 소켓을 닫는다(놀던 연결을 프록시가 끊는 상황).
	closeAfter bool
}

func startFakeUpstream(t *testing.T, respond func(n int, req *http.Request, body []byte) []byte) *fakeUpstream {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	u := &fakeUpstream{addr: ln.Addr().String(), respond: respond}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			u.mu.Lock()
			u.conns++
			id := u.conns
			u.mu.Unlock()
			go u.serve(conn, id)
		}
	}()
	return u
}

func (u *fakeUpstream) serve(conn net.Conn, id int) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	for {
		req, err := http.ReadRequest(reader)
		if err != nil {
			return
		}
		body, _ := io.ReadAll(req.Body)
		u.mu.Lock()
		u.seen = append(u.seen, seenRequest{Method: req.Method, URI: req.RequestURI, Host: req.Host, Auth: req.Header.Get("Proxy-Authorization"), Header: req.Header.Clone(), Body: body, Conn: id})
		n := len(u.seen)
		closeAfter := u.closeAfter
		u.mu.Unlock()
		reply := u.respond(n, req, body)
		if reply == nil {
			return
		}
		if _, err := conn.Write(reply); err != nil || closeAfter {
			return
		}
	}
}

func (u *fakeUpstream) requests() []seenRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]seenRequest(nil), u.seen...)
}

func okReply(body string) []byte {
	return []byte(fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: %d\r\n\r\n%s", len(body), body))
}

// captureLog는 기본 slog를 가로채 기록을 문자열로 모은다. 시험이 끝나면 되돌린다.
func captureLog(t *testing.T) *lockedBuffer {
	t.Helper()
	buf := &lockedBuffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return buf
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func upstreamPolicy(addr, user, password string, ports ...uint16) *egress.Policy {
	if len(ports) == 0 {
		ports = []uint16{80, 443}
	}
	return &egress.Policy{Ports: ports, MaxStreams: 32, NewPerSecond: 1000, Upstream: &egress.Upstream{Address: addr, Username: user, Password: password}}
}

// guestStream은 Connector.Connect가 돌려준 게스트 쪽 연결에 HTTP 요청을 쓰고 응답을 읽는 도구다.
type guestStream struct {
	t      *testing.T
	conn   net.Conn
	reader *bufio.Reader
}

func connectPlain(t *testing.T, upstream *fakeUpstream, user, password, host string) *guestStream {
	t.Helper()
	c := &Connector{}
	pol := upstreamPolicy(upstream.addr, user, password)
	target, err := c.Check(context.Background(), host, 80, pol)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := c.Connect(context.Background(), pol, target)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return &guestStream{t: t, conn: conn, reader: bufio.NewReader(conn)}
}

func (g *guestStream) send(raw string) {
	g.t.Helper()
	g.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(g.conn, raw); err != nil {
		g.t.Fatalf("write request: %v", err)
	}
}

func (g *guestStream) response(method string) (*http.Response, string) {
	g.t.Helper()
	g.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(g.reader, &http.Request{Method: method})
	if err != nil {
		g.t.Fatalf("read response: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		g.t.Fatalf("read body: %v", err)
	}
	return resp, string(body)
}

// closed는 게스트 쪽 연결이 곧 닫히고 그때까지 아무 바이트도 오지 않았는지 본다.
func (g *guestStream) closedWithoutData() {
	g.t.Helper()
	g.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := g.reader.Read(make([]byte, 1))
	if n != 0 || err == nil {
		g.t.Fatalf("expected a closed stream without data, got %d bytes, %v", n, err)
	}
}

func TestForwardRewritesToProxyFormAndKeepsTheConnection(t *testing.T) {
	logs := captureLog(t)
	upstream := startFakeUpstream(t, func(n int, req *http.Request, _ []byte) []byte { return okReply("page " + req.URL.Path) })
	g := connectPlain(t, upstream, "svc", "s3cret", "Example.COM")

	// 게스트가 Host로 다른 이름을 적고, 자기 Proxy-Authorization을 실어도 서버가 검사한 목적지로 고정된다.
	g.send("GET /one?x=1 HTTP/1.1\r\nHost: evil.internal\r\nProxy-Authorization: Basic Zm9vOmJhcg==\r\nUser-Agent: guest\r\n\r\n")
	resp, body := g.response("GET")
	if resp.StatusCode != 200 || body != "page /one" {
		t.Fatalf("first response %d %q", resp.StatusCode, body)
	}
	// 같은 스트림의 다음 요청도 처리한다.
	g.send("GET /two HTTP/1.1\r\nHost: example.com\r\n\r\n")
	if _, body := g.response("GET"); body != "page /two" {
		t.Fatalf("second response %q", body)
	}
	seen := upstream.requests()
	if len(seen) != 2 {
		t.Fatalf("upstream saw %d requests", len(seen))
	}
	wantAuth := "Basic c3ZjOnMzY3JldA==" // svc:s3cret
	for i, r := range seen {
		wantURI := []string{"http://example.com/one?x=1", "http://example.com/two"}[i]
		if r.Method != "GET" || r.URI != wantURI || r.Host != "example.com" || r.Auth != wantAuth {
			t.Errorf("request %d: %+v, want URI %s Host example.com auth %s", i, r, wantURI, wantAuth)
		}
	}
	if seen[0].Conn != seen[1].Conn {
		t.Errorf("the two requests used different upstream connections (%d, %d)", seen[0].Conn, seen[1].Conn)
	}
	if strings.Contains(logs.String(), "s3cret") || strings.Contains(logs.String(), "c3ZjOnMzY3JldA") {
		t.Fatalf("credentials leaked into the log:\n%s", logs)
	}
}

func TestForwardSendsNoProxyAuthorizationWithoutCredentials(t *testing.T) {
	upstream := startFakeUpstream(t, func(int, *http.Request, []byte) []byte { return okReply("ok") })
	g := connectPlain(t, upstream, "", "", "example.com")
	g.send("GET / HTTP/1.1\r\nHost: example.com\r\nProxy-Authorization: Basic Zm9vOmJhcg==\r\n\r\n")
	g.response("GET")
	if got := upstream.requests()[0].Auth; got != "" {
		t.Fatalf("the guest's own Proxy-Authorization reached the upstream proxy: %q", got)
	}
}

func TestForwardCarriesRequestBodiesAndStreamsResponses(t *testing.T) {
	upstream := startFakeUpstream(t, func(n int, req *http.Request, body []byte) []byte {
		switch req.URL.Path {
		case "/chunked-reply":
			return []byte("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nhello\r\n6\r\n world\r\n0\r\n\r\n")
		case "/head":
			return []byte("HTTP/1.1 200 OK\r\nContent-Length: 1234\r\n\r\n")
		case "/none":
			return []byte("HTTP/1.1 204 No Content\r\n\r\n")
		}
		return okReply(fmt.Sprintf("got %d bytes", len(body)))
	})
	g := connectPlain(t, upstream, "u", "p", "example.com")
	g.send("POST /upload HTTP/1.1\r\nHost: example.com\r\nContent-Length: 11\r\n\r\nhello world")
	if _, body := g.response("POST"); body != "got 11 bytes" {
		t.Fatalf("content-length upload: %q", body)
	}
	g.send("POST /upload HTTP/1.1\r\nHost: example.com\r\nTransfer-Encoding: chunked\r\n\r\n4\r\nabcd\r\n3\r\nefg\r\n0\r\n\r\n")
	if _, body := g.response("POST"); body != "got 7 bytes" {
		t.Fatalf("chunked upload: %q", body)
	}
	g.send("GET /chunked-reply HTTP/1.1\r\nHost: example.com\r\n\r\n")
	if _, body := g.response("GET"); body != "hello world" {
		t.Fatalf("chunked response: %q", body)
	}
	g.send("HEAD /head HTTP/1.1\r\nHost: example.com\r\n\r\n")
	resp, body := g.response("HEAD")
	if resp.ContentLength != 1234 || body != "" {
		t.Fatalf("HEAD: length %d body %q", resp.ContentLength, body)
	}
	g.send("GET /none HTTP/1.1\r\nHost: example.com\r\n\r\n")
	if resp, _ := g.response("GET"); resp.StatusCode != 204 {
		t.Fatalf("204: %d", resp.StatusCode)
	}
	seen := upstream.requests()
	if string(seen[0].Body) != "hello world" || string(seen[1].Body) != "abcdefg" {
		t.Fatalf("upstream bodies %q %q", seen[0].Body, seen[1].Body)
	}
}

func TestForwardClosesOnProxyAuthenticationFailureAndLogsWhy(t *testing.T) {
	logs := captureLog(t)
	upstream := startFakeUpstream(t, func(int, *http.Request, []byte) []byte {
		return []byte("HTTP/1.1 407 Proxy Authentication Required\r\nProxy-Authenticate: Basic realm=\"Squid\"\r\nX-Squid-Error: ERR_CACHE_ACCESS_DENIED 0\r\nContent-Length: 0\r\n\r\n")
	})
	g := connectPlain(t, upstream, "svc", "wrong-password", "example.com")
	g.send("GET / HTTP/1.1\r\nHost: example.com\r\n\r\n")
	g.closedWithoutData()
	text := logs.String()
	for _, want := range []string{"status 407", "credentials were rejected", "Basic realm", "ERR_CACHE_ACCESS_DENIED", "example.com"} {
		if !strings.Contains(text, want) {
			t.Errorf("the log should say %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "wrong-password") {
		t.Fatalf("the password is in the log:\n%s", text)
	}
}

func TestForwardExplainsAMissingCredential(t *testing.T) {
	logs := captureLog(t)
	upstream := startFakeUpstream(t, func(int, *http.Request, []byte) []byte {
		return []byte("HTTP/1.1 407 Proxy Authentication Required\r\nProxy-Authenticate: Basic realm=\"Squid\"\r\nContent-Length: 0\r\n\r\n")
	})
	g := connectPlain(t, upstream, "", "", "example.com")
	g.send("GET / HTTP/1.1\r\nHost: example.com\r\n\r\n")
	g.closedWithoutData()
	if !strings.Contains(logs.String(), "none are saved in the console") {
		t.Fatalf("the log should say that no credentials are saved:\n%s", logs)
	}
}

func TestForwardPassesAnErrorPageThroughAndLogsTheReason(t *testing.T) {
	logs := captureLog(t)
	upstream := startFakeUpstream(t, func(int, *http.Request, []byte) []byte {
		return []byte("HTTP/1.1 403 Forbidden\r\nX-Squid-Error: ERR_ACCESS_DENIED 0\r\nContent-Length: 6\r\n\r\ndenied")
	})
	g := connectPlain(t, upstream, "", "", "example.com")
	g.send("GET / HTTP/1.1\r\nHost: example.com\r\n\r\n")
	resp, body := g.response("GET")
	if resp.StatusCode != 403 || body != "denied" {
		t.Fatalf("response %d %q", resp.StatusCode, body)
	}
	if !strings.Contains(logs.String(), "access rules refuse") || !strings.Contains(logs.String(), "ERR_ACCESS_DENIED") {
		t.Fatalf("the refusal reason is not in the log:\n%s", logs)
	}
}

func TestForwardRefusesUpgradeConnectAndNonHTTP(t *testing.T) {
	logs := captureLog(t)
	upstream := startFakeUpstream(t, func(int, *http.Request, []byte) []byte { return okReply("ok") })

	g := connectPlain(t, upstream, "", "", "example.com")
	g.send("GET /socket HTTP/1.1\r\nHost: example.com\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	if resp, _ := g.response("GET"); resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("upgrade: %d", resp.StatusCode)
	}
	g = connectPlain(t, upstream, "", "", "example.com")
	g.send("CONNECT other.example:443 HTTP/1.1\r\nHost: other.example:443\r\n\r\n")
	if resp, _ := g.response("CONNECT"); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("CONNECT: %d", resp.StatusCode)
	}
	g = connectPlain(t, upstream, "", "", "example.com")
	g.send("\x16\x03\x01\x02\x00\x01\x00\x01\xfc\x03\x03 not http at all\r\n\r\n")
	g.closedWithoutData()
	if n := len(upstream.requests()); n != 0 {
		t.Fatalf("%d refused requests reached the upstream proxy", n)
	}
	for _, want := range []string{"Upgrade request refused", "CONNECT on a plain HTTP stream refused", "unreadable request"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the log should say %q:\n%s", want, logs)
		}
	}
}

func TestForwardLimitsHeadSize(t *testing.T) {
	logs := captureLog(t)
	upstream := startFakeUpstream(t, func(int, *http.Request, []byte) []byte { return okReply("ok") })
	g := connectPlain(t, upstream, "", "", "example.com")
	go func() {
		// 끝나지 않는 머리 한 줄. 한도를 넘으면 서버가 연결을 닫는다.
		io.WriteString(g.conn, "GET / HTTP/1.1\r\nHost: example.com\r\nX-Long: ")
		chunk := strings.Repeat("a", 8<<10)
		for i := 0; i < 20; i++ {
			if _, err := io.WriteString(g.conn, chunk); err != nil {
				return
			}
		}
	}()
	g.closedWithoutData()
	if !strings.Contains(logs.String(), "too large") {
		t.Fatalf("the log should name the oversized head:\n%s", logs)
	}
}

// TestForwardRetriesAGetOnADroppedKeepAliveConnection은 상위 프록시가 놀던 연결을 끊었어도 본문 없는 요청은 새 연결로 다시 보냄을 본다.
func TestForwardRetriesAGetOnADroppedKeepAliveConnection(t *testing.T) {
	logs := captureLog(t)
	upstream := startFakeUpstream(t, func(int, *http.Request, []byte) []byte { return okReply("ok") })
	upstream.closeAfter = true
	g := connectPlain(t, upstream, "", "", "example.com")
	g.send("GET /a HTTP/1.1\r\nHost: example.com\r\n\r\n")
	g.response("GET")
	time.Sleep(50 * time.Millisecond) // 상위 프록시가 소켓을 닫을 시간
	g.send("GET /b HTTP/1.1\r\nHost: example.com\r\n\r\n")
	if _, body := g.response("GET"); body != "ok" {
		t.Fatalf("retried GET: %q", body)
	}
	seen := upstream.requests()
	if len(seen) != 2 || seen[0].Conn == seen[1].Conn {
		t.Fatalf("expected two requests on two connections: %+v", seen)
	}
	// 본문이 있는 요청은 다시 보낼 수 없으므로 502로 알리고 닫는다.
	time.Sleep(50 * time.Millisecond)
	g.send("POST /c HTTP/1.1\r\nHost: example.com\r\nContent-Length: 3\r\n\r\nabc")
	if resp, _ := g.response("POST"); resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("POST on a dropped connection: %d", resp.StatusCode)
	}
	if !strings.Contains(logs.String(), "the upstream proxy exchange failed") {
		t.Fatalf("the failed exchange is not logged:\n%s", logs)
	}
}

func TestForwardReportsAnUnreachableUpstreamProxyWhenOpening(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	c := &Connector{}
	pol := upstreamPolicy(addr, "", "")
	target, err := c.Check(context.Background(), "example.com", 80, pol)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Connect(context.Background(), pol, target); err == nil || !strings.Contains(err.Error(), "upstream proxy") {
		t.Fatalf("expected the stream to fail while opening, got %v", err)
	}
}

// TestUpstreamConnectRefusalIsExplainedInTheError는 CONNECT를 상위 프록시가 거절하면 상태와 이유가 오류에 담김을 본다.
func TestUpstreamConnectRefusalIsExplainedInTheError(t *testing.T) {
	for _, tc := range []struct {
		status        string
		user          string
		wantInMessage string
		wantClose     byte
	}{
		{"403 Forbidden", "", "access rules refuse this destination or port", closeBlocked},
		{"407 Proxy Authentication Required", "svc", "credentials were rejected", closeUnreachable},
		{"407 Proxy Authentication Required", "", "none are saved in the console", closeUnreachable},
		{"503 Service Unavailable", "", "failed", closeUnreachable},
	} {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			http.ReadRequest(bufio.NewReader(conn))
			fmt.Fprintf(conn, "HTTP/1.1 %s\r\nProxy-Authenticate: Basic realm=\"x\"\r\nContent-Length: 0\r\n\r\n", tc.status)
		}()
		c := &Connector{}
		password := "pw"
		if tc.user == "" {
			password = "" // 자격 증명을 저장하지 않은 경우
		}
		pol := upstreamPolicy(ln.Addr().String(), tc.user, password)
		target, _ := c.Check(context.Background(), "example.com", 443, pol)
		_, err = c.Connect(context.Background(), pol, target)
		ln.Close()
		if err == nil || !strings.Contains(err.Error(), tc.wantInMessage) || closeReason(err) != tc.wantClose {
			t.Errorf("%s: error %v, close reason %#x", tc.status, err, closeReason(err))
		}
	}
}
