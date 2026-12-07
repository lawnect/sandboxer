package egress

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

// ErrUpstream은 상위 프록시가 요청을 받아 주지 않았음을 뜻한다.
var ErrUpstream = errors.New("upstream proxy refused the connection")

// UpstreamError는 상위 프록시가 CONNECT나 전달 요청에 4xx·5xx로 답한 경우다.
// 원인을 로그에서 알 수 있도록 상태와 프록시가 알려 준 이유만 담는다(자격 증명과 본문은 담지 않는다).
type UpstreamError struct {
	Status int
	// Challenge는 407일 때 Proxy-Authenticate 값이다(인증 방식과 영역 이름이라 비밀이 아니다).
	Challenge string
	// Detail은 프록시가 오류 종류를 알려 주는 머리글(X-Squid-Error)이다.
	Detail string
	// Authenticated는 서버가 자격 증명을 실어 보냈는지다.
	Authenticated bool
	// Method와 Target은 거절당한 요청이다(CONNECT host:port 또는 GET 절대 주소의 호스트).
	Method, Target string
}

func (e *UpstreamError) Error() string {
	return fmt.Sprintf("%v: %s", ErrUpstream, e.Describe())
}

// Unwrap은 errors.Is(err, ErrUpstream)을 성립시킨다.
func (e *UpstreamError) Unwrap() error { return ErrUpstream }

// Describe는 사람이 읽을 로그 문장이다. 상태별로 원인을 풀어 쓴다.
func (e *UpstreamError) Describe() string {
	var reason string
	switch {
	case e.Status == http.StatusProxyAuthRequired && e.Authenticated:
		reason = "the credentials were rejected (proxy authentication failed)"
	case e.Status == http.StatusProxyAuthRequired:
		reason = "the proxy requires credentials but none are saved in the console"
	case e.Status == http.StatusForbidden:
		reason = "the proxy's access rules refuse this destination or port"
	case e.Status >= 500:
		reason = "the proxy or the destination failed"
	default:
		reason = "the proxy refused the request"
	}
	text := fmt.Sprintf("status %d: %s", e.Status, reason)
	if e.Challenge != "" {
		text += "; proxy asks for " + e.Challenge
	}
	if e.Detail != "" {
		text += "; proxy error " + e.Detail
	}
	return text
}

// NewUpstreamError는 응답 머리에서 UpstreamError를 만든다.
func NewUpstreamError(response *http.Response, method, target string, authenticated bool) *UpstreamError {
	return &UpstreamError{
		Status:        response.StatusCode,
		Challenge:     truncate(response.Header.Get("Proxy-Authenticate"), 200),
		Detail:        truncate(response.Header.Get("X-Squid-Error"), 100),
		Authenticated: authenticated,
		Method:        method,
		Target:        target,
	}
}

func truncate(s string, limit int) string {
	// 머리글 값은 상대가 정한 내용이라 로그에 줄바꿈이나 긴 글이 끼어들지 않게 줄인다.
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	if len(s) > limit {
		return s[:limit] + "..."
	}
	return s
}

// BasicAuth는 Proxy-Authorization 머리글 값이다. 자격 증명이 없으면 빈 문자열이다.
func (u *Upstream) BasicAuth() string {
	if u == nil || (u.Username == "" && u.Password == "") {
		return ""
	}
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(u.Username+":"+u.Password))
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

// DialUpstream은 상위 프록시에 연결해 target(host:port)으로 CONNECT를 보내고, 터널이 선 연결을 돌려준다.
// target은 숫자 주소이거나, 상위 프록시가 이름을 풀게 할 때는 이름이다. 거절은 [UpstreamError]다.
func DialUpstream(ctx context.Context, up *Upstream, target string) (net.Conn, error) {
	return DialUpstreamWith(ctx, (&net.Dialer{}).DialContext, up, target)
}

// DialUpstreamWith는 [DialUpstream]과 같고 상위 프록시까지의 연결을 dial로 만든다(시험에서 바꾼다).
func DialUpstreamWith(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error), up *Upstream, target string) (net.Conn, error) {
	conn, err := dial(ctx, "tcp", up.Address)
	if err != nil {
		return nil, fmt.Errorf("connect to upstream proxy: %w", err)
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(10 * time.Second)
	}
	_ = conn.SetDeadline(deadline)
	var request strings.Builder
	fmt.Fprintf(&request, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n", target, target)
	auth := up.BasicAuth()
	if auth != "" {
		request.WriteString("Proxy-Authorization: " + auth + "\r\n")
	}
	request.WriteString("\r\n")
	if _, err := conn.Write([]byte(request.String())); err != nil {
		conn.Close()
		return nil, fmt.Errorf("send CONNECT: %w", err)
	}
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("read CONNECT response: %w", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		conn.Close()
		return nil, NewUpstreamError(response, http.MethodConnect, target, auth != "")
	}
	_ = conn.SetDeadline(time.Time{})
	return &bufferedConn{Conn: conn, reader: reader}, nil
}
