package proxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/lawnect/sandboxer/internal/egress"
)

// 평문 HTTP(포트 80) 전달.
//
// ## 목적
//   - Squid 기본 설정은 443이 아닌 포트로의 CONNECT를 거절한다. 그래서 상위 프록시 모드의 포트 80 스트림은
//     CONNECT 대신 서버가 요청을 읽어 프록시 형식(절대 주소 + Proxy-Authorization)으로 바꿔 보낸다.
//   - 게스트는 상위 프록시를 모르고, 자격 증명은 서버에서 상위 프록시로 가는 쪽에만 실린다.
//
// ## 파이프라인
//
//	게스트 바이트 → net.Pipe → 요청 파싱 → 목적지 고정(Host 머리글 덮어씀) → 상위 프록시 → 응답 파싱 → 게스트
//
// ## 불변식
//   - 절대 주소의 호스트는 Wisp가 받은 검사 끝난 목적지다. 게스트가 보낸 Host 머리글이나 요청 줄의 호스트는 쓰지 않는다
//     (Host로 다른 이름을 적어 이름 검사를 우회할 수 없다).
//   - 게스트가 보낸 Proxy-Authorization은 버리고 서버가 가진 자격 증명으로 바꾼다.
//   - 요청과 응답은 파싱한 뒤 다시 쓴다. 본문 길이 표기를 서로 어긋나게 해 끼워 넣는 요청 밀수가 통하지 않는다.
//   - 상위 프록시가 407(인증 실패)을 주면 이유를 로그에 남기고 연결을 닫는다. 407은 게스트에 전하지 않는다.
//   - Upgrade(WebSocket 등)와 CONNECT 요청은 전달하지 않는다. 포트 80의 HTTP가 아닌 트래픽도 전달하지 않는다.

const (
	// maxHeadBytes는 요청·응답 머리 하나의 최대 크기다.
	maxHeadBytes = 64 << 10
	// upstreamIdle은 상위 프록시에서 아무 바이트도 오지 않아도 기다려 주는 시간이다.
	upstreamIdle = 5 * time.Minute
	// maxInformational은 요청 하나에 허용하는 1xx 임시 응답 수다.
	maxInformational = 5
)

// forwardConn은 게스트가 파이프를 닫을 때 상위 프록시 연결과 다이얼도 즉시 중단시킨다.
type forwardConn struct {
	net.Conn
	closeOnce sync.Once
	onClose   func()
}

func (c *forwardConn) Close() error {
	c.closeOnce.Do(c.onClose)
	return c.Conn.Close()
}

// forwardHTTP는 상위 프록시에 먼저 연결한 뒤, 게스트가 쓸 net.Conn을 돌려준다.
// 연결 실패는 CONNECT 경로와 같은 오류로 돌려주므로 호출 쪽이 같은 방식으로 스트림을 닫는다.
func (c *Connector) forwardHTTP(ctx context.Context, up *egress.Upstream, t Target) (net.Conn, error) {
	fctx, cancel := context.WithCancel(context.Background())
	f := &forwarder{
		up: up, target: t, authority: authority(t),
		dial: c.dialFunc(), auth: up.BasicAuth(),
		ctx: fctx, cancel: cancel,
	}
	if err := f.connectUpstream(ctx); err != nil {
		cancel()
		return nil, err
	}
	guest, inner := net.Pipe()
	go f.run(inner)
	return &forwardConn{Conn: guest, onClose: f.stop}, nil
}

// authority는 요청 줄과 Host 머리글에 쓸 host[:port]다. 포트 80은 생략한다.
func authority(t Target) string {
	host := t.Host
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if t.Port != 80 {
		return fmt.Sprintf("%s:%d", host, t.Port)
	}
	return host
}

type forwarder struct {
	up        *egress.Upstream
	target    Target
	authority string
	auth      string
	dial      func(context.Context, string, string) (net.Conn, error)
	ctx       context.Context
	cancel    context.CancelFunc

	mu     sync.Mutex
	closed bool
	conn   net.Conn
	reader *bufio.Reader
	head   *headLimit
}

// headLimit은 머리를 읽는 동안만 읽은 바이트 수를 세어 한도를 넘으면 오류를 낸다.
// 본문을 읽는 동안은 풀어 둔다. 끝나지 않는 머리 한 줄로 서버 메모리를 채우지 못하게 한다.
type headLimit struct {
	r         io.Reader
	remaining int
	armed     bool
}

var errHeadTooLarge = errors.New("request or response head is too large")

func (h *headLimit) Read(p []byte) (int, error) {
	if h.armed {
		if h.remaining <= 0 {
			return 0, errHeadTooLarge
		}
		if len(p) > h.remaining {
			p = p[:h.remaining]
		}
	}
	n, err := h.r.Read(p)
	if h.armed {
		h.remaining -= n
	}
	return n, err
}

func (h *headLimit) arm()    { h.remaining, h.armed = maxHeadBytes, true }
func (h *headLimit) disarm() { h.armed = false }

// idleConn은 읽을 때마다 기한을 늦춰, 한동안 아무것도 오지 않는 상위 프록시 연결을 끊게 한다.
type idleConn struct {
	net.Conn
	idle time.Duration
}

func (c *idleConn) Read(p []byte) (int, error) {
	_ = c.Conn.SetReadDeadline(time.Now().Add(c.idle))
	return c.Conn.Read(p)
}

func (c *idleConn) Write(p []byte) (int, error) {
	_ = c.Conn.SetWriteDeadline(time.Now().Add(c.idle))
	return c.Conn.Write(p)
}

func (f *forwarder) log() *slog.Logger {
	return slog.With("destination", f.authority, "viaUpstream", true)
}

// connectUpstream은 상위 프록시에 TCP로 연결하고 응답 머리를 읽을 준비를 한다.
func (f *forwarder) connectUpstream(ctx context.Context) error {
	if err := f.ctx.Err(); err != nil {
		return err
	}
	conn, err := f.dial(ctx, "tcp", f.up.Address)
	if err != nil {
		return fmt.Errorf("connect to upstream proxy: %w", err)
	}
	ic := &idleConn{Conn: conn, idle: upstreamIdle}
	head := &headLimit{r: ic}
	reader := bufio.NewReaderSize(head, 16<<10)
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		conn.Close()
		return context.Canceled
	}
	f.conn = ic
	f.head = head
	f.reader = reader
	f.mu.Unlock()
	return nil
}

func (f *forwarder) closeUpstream() {
	f.mu.Lock()
	conn := f.conn
	f.conn, f.reader, f.head = nil, nil, nil
	f.mu.Unlock()
	if conn != nil {
		conn.Close()
	}
}

func (f *forwarder) stop() {
	f.cancel()
	f.mu.Lock()
	f.closed = true
	conn := f.conn
	f.conn, f.reader, f.head = nil, nil, nil
	f.mu.Unlock()
	if conn != nil {
		conn.Close()
	}
}

// run은 게스트 쪽 파이프에서 요청을 하나씩 읽어 전달한다. 연결을 유지하는 동안 다음 요청도 같은 방식으로 처리한다.
func (f *forwarder) run(guest net.Conn) {
	defer guest.Close()
	defer f.stop()
	in := &headLimit{r: guest}
	reader := bufio.NewReaderSize(in, 16<<10)
	for {
		in.arm()
		req, err := http.ReadRequest(reader)
		in.disarm()
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, io.ErrUnexpectedEOF) {
				// 포트 80으로 HTTP가 아닌 바이트가 왔거나 머리가 한도를 넘었다.
				f.log().Warn("plain HTTP forward: unreadable request from the guest, closing the stream", "error", err)
			}
			return
		}
		if !f.handle(guest, req) {
			return
		}
	}
}

func refuse(guest net.Conn, status int) {
	fmt.Fprintf(guest, "HTTP/1.1 %d %s\r\nConnection: close\r\nContent-Length: 0\r\n\r\n", status, http.StatusText(status))
}

func stripHopHeaders(h http.Header) {
	for _, value := range h.Values("Connection") {
		for _, field := range strings.Split(value, ",") {
			if name := strings.TrimSpace(field); name != "" {
				h.Del(name)
			}
		}
	}
	for _, name := range []string{"Connection", "Keep-Alive", "Proxy-Authorization", "Proxy-Connection", "TE", "Upgrade"} {
		h.Del(name)
	}
}

func isIdempotentMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	}
	return false
}

// handle은 요청 하나를 상위 프록시로 보내고 응답을 게스트에 돌려준다. 연결을 이어 가도 되면 true다.
func (f *forwarder) handle(guest net.Conn, req *http.Request) bool {
	switch {
	case req.Method == http.MethodConnect:
		f.log().Warn("plain HTTP forward: CONNECT on a plain HTTP stream refused")
		refuse(guest, http.StatusMethodNotAllowed)
		return false
	case len(req.Header.Values("Upgrade")) > 0:
		f.log().Warn("plain HTTP forward: Upgrade request refused (only plain HTTP exchanges are forwarded)", "upgrade", truncateLog(strings.Join(req.Header.Values("Upgrade"), ",")))
		refuse(guest, http.StatusNotImplemented)
		return false
	case req.RequestURI == "*" || req.URL == nil || req.URL.Opaque != "" || (req.URL.Path != "" && !strings.HasPrefix(req.URL.Path, "/")):
		// Opaque URI나 상대 경로는 WriteProxy가 목적지 호스트를 덮어쓰지 않아 상위 프록시 우회로 이어질 수 있으므로 거절한다.
		refuse(guest, http.StatusBadRequest)
		return false
	}
	if expects := req.Header.Values("Expect"); len(expects) > 0 {
		for _, raw := range expects {
			for _, part := range strings.Split(raw, ",") {
				v := strings.TrimSpace(part)
				if v == "" {
					continue
				}
				if !strings.EqualFold(v, "100-continue") {
					refuse(guest, http.StatusExpectationFailed)
					return false
				}
			}
		}
		// 상위 프록시를 거치기 전에 본문을 받아야 하므로 게스트에 바로 이어 보내라고 알린다.
		io.WriteString(guest, "HTTP/1.1 100 Continue\r\n\r\n")
		req.Header.Del("Expect")
	}
	// 목적지는 Wisp가 검사한 값으로 고정한다. 게스트의 Host 머리글과 요청 줄의 호스트·Opaque는 모두 버린다.
	req.URL = &url.URL{
		Scheme:     "http",
		Host:       f.authority,
		Path:       req.URL.Path,
		RawPath:    req.URL.RawPath,
		RawQuery:   req.URL.RawQuery,
		ForceQuery: req.URL.ForceQuery,
	}
	req.Host = f.authority
	req.RequestURI = ""
	stripHopHeaders(req.Header)
	if f.auth != "" {
		req.Header.Set("Proxy-Authorization", f.auth)
	}
	replayable := (req.Body == nil || req.Body == http.NoBody) && isIdempotentMethod(req.Method)
	resp, err := f.exchange(req, replayable)
	if err != nil {
		f.log().Warn("plain HTTP forward: the upstream proxy exchange failed", "method", req.Method, "error", err)
		refuse(guest, http.StatusBadGateway)
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusProxyAuthRequired {
		upErr := egress.NewUpstreamError(resp, req.Method, f.authority, f.auth != "")
		f.log().Warn("plain HTTP forward: the upstream proxy refused the request, closing the stream", "reason", upErr.Describe())
		return false
	}
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout {
		// 프록시가 목적지를 막았거나 닿지 못한 경우다. 응답은 게스트에 그대로 전하되 운영자가 이유를 알 수 있게 남긴다.
		upErr := egress.NewUpstreamError(resp, req.Method, f.authority, f.auth != "")
		f.log().Warn("plain HTTP forward: the upstream proxy answered with an error", "reason", upErr.Describe())
	}
	resp.Header.Del("Proxy-Authenticate")
	if err := resp.Write(guest); err != nil {
		return false
	}
	if req.Close || resp.Close {
		return false
	}
	return true
}

// exchange는 요청을 쓰고 최종 응답 머리를 읽는다. 재사용하던 연결이 끊겨 있었고 요청을 다시 보낼 수 있으면 새 연결로 한 번 다시 시도한다.
func (f *forwarder) exchange(req *http.Request, replayable bool) (*http.Response, error) {
	for {
		f.mu.Lock()
		fresh := f.conn == nil
		f.mu.Unlock()
		if fresh {
			ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
			err := f.connectUpstream(ctx)
			cancel()
			if err != nil {
				return nil, err
			}
		}
		resp, err := f.send(req)
		if err == nil {
			return resp, nil
		}
		f.closeUpstream()
		if fresh || !replayable || f.ctx.Err() != nil {
			return nil, err
		}
		// 상위 프록시가 놀고 있던 연결을 닫았을 수 있다. 한 번만 새로 연결한다.
	}
}

func (f *forwarder) send(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	conn, reader, head := f.conn, f.reader, f.head
	f.mu.Unlock()
	if conn == nil {
		return nil, net.ErrClosed
	}
	writer := bufio.NewWriter(conn)
	if err := req.WriteProxy(writer); err != nil {
		return nil, fmt.Errorf("send request: %w", err)
	}
	if err := writer.Flush(); err != nil {
		return nil, fmt.Errorf("send request: %w", err)
	}
	informational := 0
	for {
		head.arm()
		resp, err := http.ReadResponse(reader, req)
		head.disarm()
		if err != nil {
			return nil, fmt.Errorf("read response: %w", err)
		}
		if resp.StatusCode >= 100 && resp.StatusCode < 200 && resp.StatusCode != http.StatusSwitchingProtocols {
			resp.Body.Close()
			informational++
			if informational > maxInformational {
				return nil, errors.New("too many 1xx informational responses from upstream proxy")
			}
			continue
		}
		if resp.StatusCode == http.StatusSwitchingProtocols {
			resp.Body.Close()
			return nil, errors.New("the upstream proxy switched protocols, which is not forwarded")
		}
		return resp, nil
	}
}

func truncateLog(s string) string {
	if len(s) > 60 {
		return s[:60] + "..."
	}
	return s
}
