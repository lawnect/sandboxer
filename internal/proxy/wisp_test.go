package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/lawnect/sandboxer/internal/egress"
)

func TestWispHandshakeOriginAndBlockedStream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		(&Wisp{Connector: &Connector{}, Egress: egress.NewHolder(nil)}).Serve(w, r, nil)
	}))
	defer server.Close()
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/wisp/"
	if conn, _, err := websocket.DefaultDialer.Dial(url, http.Header{"Origin": {"http://other.invalid"}}); err == nil {
		conn.Close()
		t.Fatal("cross-origin upgrade accepted")
	}
	conn, _, err := websocket.DefaultDialer.Dial(url, http.Header{"Origin": {server.URL}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	read := func(want []byte) {
		t.Helper()
		kind, b, err := conn.ReadMessage()
		if err != nil || kind != websocket.BinaryMessage || !bytes.Equal(b, want) {
			t.Fatalf("frame %x (%d, %v), want %x", b, kind, err, want)
		}
	}
	read([]byte{3, 0, 0, 0, 0, 1, 0, 0, 0})
	if err := conn.WriteMessage(websocket.BinaryMessage, frame(1, 42, append([]byte{1, 80, 0}, []byte("169.254.169.254")...))); err != nil {
		t.Fatal(err)
	}
	read([]byte{4, 42, 0, 0, 0, 0x48})
	for _, port := range []uint16{53, 443} {
		if err := conn.WriteMessage(websocket.BinaryMessage, frame(1, 43, append([]byte{2, byte(port), byte(port >> 8)}, []byte("8.8.8.8")...))); err != nil {
			t.Fatal(err)
		}
		read([]byte{4, 43, 0, 0, 0, 0x41})
	}
}

// echoProxy는 CONNECT를 받아 목적지와 인증 헤더를 기록하고, 200 뒤에 받은 바이트를 되돌려 주는 상위 프록시 흉내다.
type echoProxy struct {
	addr    string
	mu      sync.Mutex
	targets []string
	auths   []string
}

func startEchoProxy(t *testing.T) *echoProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	p := &echoProxy{addr: ln.Addr().String()}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				reader := bufio.NewReader(conn)
				req, err := http.ReadRequest(reader)
				if err != nil {
					return
				}
				p.mu.Lock()
				p.targets = append(p.targets, req.Host)
				p.auths = append(p.auths, req.Header.Get("Proxy-Authorization"))
				p.mu.Unlock()
				io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
				io.Copy(conn, reader)
			}()
		}
	}()
	return p
}

func (p *echoProxy) seen() (targets, auths []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.targets...), append([]string(nil), p.auths...)
}

type wispClient struct {
	t    *testing.T
	conn *websocket.Conn
}

// fakeLease는 프록시 세션을 흉내 낸다. end를 부르면 세션이 끝난다.
type fakeLease struct {
	done   chan struct{}
	once   sync.Once
	bucket egress.Bucket
	why    string
}

func newFakeLease() *fakeLease { return &fakeLease{done: make(chan struct{}), why: "expired"} }

func (l *fakeLease) Done() <-chan struct{}  { return l.done }
func (l *fakeLease) Reason() string         { return l.why }
func (l *fakeLease) Bucket() *egress.Bucket { return &l.bucket }
func (l *fakeLease) Label() string          { return "test-lease" }
func (l *fakeLease) end()                   { l.once.Do(func() { close(l.done) }) }

func startWisp(t *testing.T, w *Wisp, lease Lease) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { w.Serve(rw, r, lease) }))
	t.Cleanup(server.Close)
	return server.URL
}

func dialURL(t *testing.T, base string) *wispClient {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(base, "http")+"/wisp/", http.Header{"Origin": {base}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	c := &wispClient{t: t, conn: conn}
	if kind, _ := c.next(); kind != 3 {
		t.Fatalf("first frame kind %d, want the initial credit", kind)
	}
	return c
}

func dialWisp(t *testing.T, holder *egress.Holder) *wispClient {
	t.Helper()
	return dialURL(t, startWisp(t, &Wisp{Connector: &Connector{}, Egress: holder}, nil))
}

// next는 다음 프레임 하나의 종류와 본문을 읽는다.
func (c *wispClient) next() (kind byte, body []byte) {
	c.t.Helper()
	c.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, b, err := c.conn.ReadMessage()
	if err != nil {
		c.t.Fatalf("read frame: %v", err)
	}
	return b[0], b[5:]
}

// connect는 TCP 스트림 id를 열고, 닫힘 사유를 받으면 그 값을, 데이터가 오는 쪽으로 열렸으면 0을 돌려준다.
// 열린 스트림은 "ping"을 보내 되돌아오는지로 확인한다.
func (c *wispClient) connect(id uint32, host string, port uint16) byte {
	c.t.Helper()
	payload := append([]byte{1, byte(port), byte(port >> 8)}, host...)
	if err := c.conn.WriteMessage(websocket.BinaryMessage, frame(1, id, payload)); err != nil {
		c.t.Fatal(err)
	}
	if err := c.conn.WriteMessage(websocket.BinaryMessage, frame(2, id, []byte("ping"))); err != nil {
		c.t.Fatal(err)
	}
	for {
		c.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, b, err := c.conn.ReadMessage()
		if err != nil {
			c.t.Fatalf("stream %d: %v", id, err)
		}
		if binary.LittleEndian.Uint32(b[1:]) != id {
			continue
		}
		switch b[0] {
		case 4:
			return b[5]
		case 2:
			if string(b[5:]) != "ping" {
				c.t.Fatalf("stream %d echoed %q", id, b[5:])
			}
			return 0
		}
	}
}

func TestWispAppliesSavedPolicyWithoutRestart(t *testing.T) {
	proxy := startEchoProxy(t)
	holder := egress.NewHolder(&egress.Policy{
		Ports: []uint16{80, 443}, MaxStreams: 32, NewPerSecond: 1000,
		Upstream: &egress.Upstream{Address: proxy.addr, Username: "svc", Password: "s3cret"},
	})
	client := dialWisp(t, holder)
	const host = "203.0.113.5" // 문서용 대역이지만 기본 차단 목록에는 없다. 연결은 상위 프록시 흉내로만 나간다.

	// 443은 CONNECT로 나간다(포트 80은 HTTP 전달이라 forward_test에서 본다).
	if got := client.connect(1, host, 443); got != 0 {
		t.Fatalf("baseline stream closed with %#x", got)
	}
	targets, auths := proxy.seen()
	if len(targets) != 1 || targets[0] != host+":443" || auths[0] != "Basic "+base64.StdEncoding.EncodeToString([]byte("svc:s3cret")) {
		t.Fatalf("upstream saw %v %v", targets, auths)
	}
	if holder.Sessions() != 1 {
		t.Fatalf("open sessions = %d", holder.Sessions())
	}

	// 같은 WebSocket 위에서 정책만 바꾼다. 재연결이나 재시작은 없다.
	steps := []struct {
		name   string
		policy egress.Policy
		id     uint32
		port   uint16
		want   byte
	}{
		{"denied range", egress.Policy{Ports: []uint16{80, 443}, Deny: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}, MaxStreams: 32, NewPerSecond: 1000}, 2, 443, closeBlocked},
		{"port removed", egress.Policy{Ports: []uint16{8080}, MaxStreams: 32, NewPerSecond: 1000}, 3, 443, closeBlocked},
	}
	for _, s := range steps {
		p := s.policy
		p.Upstream = holder.Policy().Upstream
		holder.Set(&p)
		if got := client.connect(s.id, host, s.port); got != s.want {
			t.Fatalf("%s: closed with %#x, want %#x", s.name, got, s.want)
		}
	}

	// 허용 포트를 되돌리고 세션당 연결 수를 1로 줄이면 이미 열린 스트림 1 때문에 새 스트림은 거절된다.
	holder.Set(&egress.Policy{Ports: []uint16{443}, MaxStreams: 1, NewPerSecond: 1000, Upstream: &egress.Upstream{Address: proxy.addr}})
	if got := client.connect(5, host, 443); got != closeThrottled {
		t.Fatalf("max streams: closed with %#x, want throttled 0x49", got)
	}
	// 한도를 풀고, 이번에는 속도를 초당 1개로 줄인다. 첫 연결은 받고 바로 이은 연결은 거절한다.
	holder.Set(&egress.Policy{Ports: []uint16{443}, MaxStreams: 32, NewPerSecond: 1, Upstream: &egress.Upstream{Address: proxy.addr}})
	if got := client.connect(6, host, 443); got != 0 {
		t.Fatalf("first stream under rate limit: %#x", got)
	}
	if got := client.connect(7, host, 443); got != closeThrottled {
		t.Fatalf("second stream in the same second: %#x, want throttled", got)
	}
	// 자격 증명을 뺀 정책으로 바꿨으므로 마지막 CONNECT에는 인증 헤더가 없어야 한다.
	_, auths = proxy.seen()
	if last := auths[len(auths)-1]; last != "" {
		t.Fatalf("credentials still sent after the policy dropped them: %q", last)
	}

	client.conn.Close()
	waitSessions(t, holder, 0)
}

func waitSessions(t *testing.T, holder *egress.Holder, want int64) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for holder.Sessions() != want && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if holder.Sessions() != want {
		t.Fatalf("counted sessions = %d, want %d", holder.Sessions(), want)
	}
}

// echoDial은 목적지마다 되돌려 주는 가짜 원격 서버를 만들고, 연결한 주소를 기록한다.
type echoDial struct {
	mu    sync.Mutex
	dials []string
}

func (d *echoDial) dial(_ context.Context, _, address string) (net.Conn, error) {
	d.mu.Lock()
	d.dials = append(d.dials, address)
	d.mu.Unlock()
	a, b := net.Pipe()
	go func() {
		io.Copy(b, b)
		b.Close()
	}()
	return a, nil
}

func (d *echoDial) seen() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.dials...)
}

// TestWispPinsResolvedAddressAgainstRebinding은 이름의 첫 응답은 공개 주소이고 두 번째 응답은 내부 주소인 경우를 본다.
// 한 번 풀어 검사한 주소에만 연결해야 하고(두 번째 풀이가 일어나지 않는다), 다음 연결은 새로 풀어 내부 주소를 만나 거절돼야 한다.
func TestWispPinsResolvedAddressAgainstRebinding(t *testing.T) {
	var mu sync.Mutex
	var lookups int
	answers := [][]string{{"93.184.216.34"}, {"127.0.0.1"}, {"10.0.0.7", "93.184.216.34"}}
	resolve := func(_ context.Context, name string) ([]netip.Addr, error) {
		mu.Lock()
		defer mu.Unlock()
		set := answers[min(lookups, len(answers)-1)]
		lookups++
		var out []netip.Addr
		for _, s := range set {
			out = append(out, netip.MustParseAddr(s))
		}
		return out, nil
	}
	dial := &echoDial{}
	holder := egress.NewHolder(&egress.Policy{Ports: []uint16{80, 443}, MaxStreams: 32, NewPerSecond: 1000})
	client := dialURL(t, startWisp(t, &Wisp{Connector: &Connector{Resolve: resolve, Dial: dial.dial}, Egress: holder}, nil))

	if got := client.connect(1, "rebind.test", 443); got != 0 {
		t.Fatalf("first connection (public answer) closed with %#x", got)
	}
	mu.Lock()
	first := lookups
	mu.Unlock()
	if first != 1 {
		t.Fatalf("one connection resolved the name %d times, want exactly once", first)
	}
	if seen := dial.seen(); len(seen) != 1 || seen[0] != "93.184.216.34:443" {
		t.Fatalf("dialed %v, want only the pinned public address", seen)
	}
	if got := client.connect(2, "rebind.test", 443); got != closeBlocked {
		t.Fatalf("second connection (loopback answer) closed with %#x, want blocked", got)
	}
	// 답 하나라도 내부 주소면 이름 전체를 거절한다(공개 주소가 섞여 있어도).
	if got := client.connect(3, "rebind.test", 443); got != closeBlocked {
		t.Fatalf("third connection (mixed answer) closed with %#x, want blocked", got)
	}
	if seen := dial.seen(); len(seen) != 1 {
		t.Fatalf("a blocked connection still dialed: %v", seen)
	}
}

func TestWispClosesWhenLeaseEnds(t *testing.T) {
	holder := egress.NewHolder(&egress.Policy{Ports: []uint16{443}, MaxStreams: 32, NewPerSecond: 1000})
	dial := &echoDial{}
	lease := newFakeLease()
	client := dialURL(t, startWisp(t, &Wisp{Connector: &Connector{Dial: dial.dial, Resolve: func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}}, Egress: holder}, lease))
	if got := client.connect(1, "example.test", 443); got != 0 {
		t.Fatalf("stream closed with %#x", got)
	}
	lease.end()
	client.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		_, _, err := client.conn.ReadMessage()
		if err == nil {
			continue // 닫히기 전에 도착한 데이터 프레임
		}
		closeErr, ok := err.(*websocket.CloseError)
		if !ok || closeErr.Code != websocket.ClosePolicyViolation || !strings.Contains(closeErr.Text, "expired") {
			t.Fatalf("connection ended with %v, want a policy-violation close naming the expiry", err)
		}
		break
	}
	waitSessions(t, holder, 0)
}

// TestWispRateLimitFollowsTheSessionAcrossReconnects는 새 연결 속도 통이 연결이 아니라 세션에 매여 있음을 본다.
// 연결을 끊고 다시 붙여도 제한이 초기화되지 않는다.
func TestWispRateLimitFollowsTheSessionAcrossReconnects(t *testing.T) {
	holder := egress.NewHolder(&egress.Policy{Ports: []uint16{443}, MaxStreams: 32, NewPerSecond: 1})
	dial := &echoDial{}
	lease := newFakeLease()
	url := startWisp(t, &Wisp{Connector: &Connector{Dial: dial.dial, Resolve: func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}}, Egress: holder}, lease)
	first := dialURL(t, url)
	if got := first.connect(1, "example.test", 443); got != 0 {
		t.Fatalf("first stream closed with %#x", got)
	}
	first.conn.Close()
	waitSessions(t, holder, 0)
	second := dialURL(t, url)
	if got := second.connect(1, "example.test", 443); got != closeThrottled {
		t.Fatalf("a new connection of the same session got %#x, want the session's rate limit (0x49)", got)
	}
}

// TestWispDropsClientThatStopsAnswering은 pong을 보내지 않는 연결을 읽기 기한이 지나면 정리함을 본다.
func TestWispDropsClientThatStopsAnswering(t *testing.T) {
	holder := egress.NewHolder(nil)
	url := startWisp(t, &Wisp{Connector: &Connector{}, Egress: holder, PingEvery: 50 * time.Millisecond, PongWait: 300 * time.Millisecond}, nil)
	// 읽지 않는 클라이언트는 ping에 pong으로 답하지 못한다.
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(url, "http")+"/wisp/", http.Header{"Origin": {url}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	waitSessions(t, holder, 1)
	waitSessions(t, holder, 0)
}
