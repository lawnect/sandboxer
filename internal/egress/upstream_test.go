package egress

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// fakeProxy는 CONNECT 요청을 한 번 받아 헤더를 기록하고 status로 답한다. 200이면 받은 바이트를 되돌려 준다.
func fakeProxy(t *testing.T, status int, seen chan<- *http.Request) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		req, err := http.ReadRequest(reader)
		if err != nil {
			return
		}
		seen <- req
		if status != 200 {
			fmt.Fprintf(conn, "HTTP/1.1 %d %s\r\n\r\n", status, http.StatusText(status))
			return
		}
		// 응답 머리 뒤에 바로 데이터를 붙여 보내 버퍼에 남은 바이트가 버려지지 않는지 본다.
		io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\nhello ")
		io.Copy(conn, reader)
	}()
	return ln.Addr().String()
}

func TestDialUpstreamConnectsWithBasicAuth(t *testing.T) {
	seen := make(chan *http.Request, 1)
	addr := fakeProxy(t, 200, seen)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := DialUpstream(ctx, &Upstream{Address: addr, Username: "svc", Password: "p:w"}, "203.0.113.5:443")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	req := <-seen
	if req.Method != "CONNECT" || req.Host != "203.0.113.5:443" {
		t.Fatalf("request %s %s", req.Method, req.Host)
	}
	// svc:p:w → 사용자 이름만 첫 콜론 앞이다.
	if user, pass, ok := parseBasic(req.Header.Get("Proxy-Authorization")); !ok || user != "svc" || pass != "p:w" {
		t.Fatalf("auth header %q", req.Header.Get("Proxy-Authorization"))
	}
	buf := make([]byte, 6)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "hello " {
		t.Fatalf("early bytes %q, %v", buf, err)
	}
	conn.Write([]byte("echo"))
	back := make([]byte, 4)
	if _, err := io.ReadFull(conn, back); err != nil || string(back) != "echo" {
		t.Fatalf("echo %q, %v", back, err)
	}
}

func parseBasic(header string) (user, pass string, ok bool) {
	r := http.Request{Header: http.Header{"Authorization": {header}}}
	return r.BasicAuth()
}

func TestDialUpstreamRefused(t *testing.T) {
	seen := make(chan *http.Request, 1)
	addr := fakeProxy(t, 403, seen)
	_, err := DialUpstream(context.Background(), &Upstream{Address: addr}, "203.0.113.5:80")
	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("err = %v", err)
	}
	if req := <-seen; req.Header.Get("Proxy-Authorization") != "" {
		t.Fatal("auth header sent without credentials")
	}
}
