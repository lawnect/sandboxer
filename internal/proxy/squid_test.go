package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/lawnect/sandboxer/internal/egress"
)

// 이 파일의 시험은 Docker의 실제 Squid와 공개 인터넷(example.com)이 필요하다.
// SANDBOXER_SQUID_TEST=1일 때만 돈다. 컨테이너는 sbx-m6- 접두어를 쓰고 시험이 끝나면 지운다.

const squidImage = "ubuntu/squid"

// basicAuthConfig는 Squid 기본 설정에 Basic 인증만 더한 설정이다(80·443만 허용하는 표준 ACL 포함).
const basicAuthConfig = `http_port 3128
visible_hostname sandboxer-test
acl SSL_ports port 443
acl Safe_ports port 80
acl Safe_ports port 443
acl CONNECT method CONNECT
auth_param basic program /usr/lib/squid/basic_ncsa_auth /etc/squid/passwd
auth_param basic realm sandboxer-test
auth_param basic children 2
acl authenticated proxy_auth REQUIRED
http_access deny !Safe_ports
http_access deny CONNECT !SSL_ports
http_access allow authenticated
http_access deny all
cache deny all
access_log stdio:/var/log/squid/access.log squid
`

type squid struct {
	t         *testing.T
	container string
	addr      string
}

func requireSquid(t *testing.T) {
	t.Helper()
	if os.Getenv("SANDBOXER_SQUID_TEST") != "1" {
		t.Skip("set SANDBOXER_SQUID_TEST=1 to run the Docker Squid tests (needs docker and internet access)")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Fatalf("SANDBOXER_SQUID_TEST=1 but docker is not in PATH: %v", err)
	}
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// startSquid는 설정 파일을 넣은 Squid 컨테이너를 띄우고 요청을 받을 때까지 기다린다.
// config가 비면 이미지의 기본 설정을 그대로 쓴다.
func startSquid(t *testing.T, name string, port int, config string, passwd string) *squid {
	t.Helper()
	container := "sbx-m6-squid-" + name
	exec.Command("docker", "rm", "-f", container).Run()
	docker(t, "create", "--name", container, "-p", fmt.Sprintf("127.0.0.1:%d:3128", port), squidImage)
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", container).Run() })
	dir := t.TempDir()
	for target, body := range map[string]string{"/etc/squid/squid.conf": config, "/etc/squid/passwd": passwd} {
		if body == "" {
			continue
		}
		file := filepath.Join(dir, filepath.Base(target))
		if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		docker(t, "cp", file, container+":"+target)
	}
	docker(t, "start", container)
	s := &squid{t: t, container: container, addr: fmt.Sprintf("127.0.0.1:%d", port)}
	deadline := time.Now().Add(40 * time.Second)
	for {
		if conn, err := net.DialTimeout("tcp", s.addr, time.Second); err == nil {
			conn.SetDeadline(time.Now().Add(2 * time.Second))
			io.WriteString(conn, "GET / HTTP/1.0\r\n\r\n")
			buf := make([]byte, 1)
			n, _ := conn.Read(buf)
			conn.Close()
			if n == 1 {
				return s
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("squid %s did not start:\n%s", container, docker(t, "logs", container))
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// accessLog는 Squid의 접근 기록 전체다.
func (s *squid) accessLog() string {
	s.t.Helper()
	return docker(s.t, "exec", s.container, "cat", "/var/log/squid/access.log")
}

// logHas는 접근 기록에 조각들이 모두 든 줄이 있는지 본다(기록이 쓰이는 데 걸리는 시간을 잠깐 기다린다).
func (s *squid) logHas(parts ...string) bool {
	s.t.Helper()
	for range 20 {
		for _, line := range strings.Split(s.accessLog(), "\n") {
			ok := true
			for _, part := range parts {
				ok = ok && strings.Contains(line, part)
			}
			if ok {
				return true
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	return false
}

// passwdEntry는 htpasswd 한 줄(apr1 해시)을 만든다. 이미지 안의 openssl을 일회용 컨테이너로 불러 해시한다.
func passwdEntry(t *testing.T, user, password string) string {
	t.Helper()
	out := docker(t, "run", "--rm", "--name", "sbx-m6-openssl-"+user, "--entrypoint", "openssl", squidImage, "passwd", "-apr1", password)
	return user + ":" + strings.TrimSpace(out) + "\n"
}

// neverResolve는 서버가 이름을 풀면 시험을 실패시키는 풀이기다(상위 프록시 모드는 이름을 풀지 않는다).
func neverResolve(t *testing.T, calls *atomic.Int32) Resolver {
	return func(_ context.Context, host string) ([]netip.Addr, error) {
		calls.Add(1)
		t.Errorf("the server resolved %q itself, but the upstream proxy must resolve names", host)
		return nil, errors.New("must not resolve")
	}
}

// fetch는 Connector로 이름에 연결해 요청 하나를 보내고 응답 머리와 본문 일부를 돌려준다.
func fetch(t *testing.T, c *Connector, pol *egress.Policy, host string, port uint16, request string) (*http.Response, string) {
	t.Helper()
	conn := connectTo(t, c, pol, host, port)
	defer conn.Close()
	var stream net.Conn = conn
	if port == 443 {
		tlsConn := tls.Client(conn, &tls.Config{ServerName: host})
		if err := tlsConn.Handshake(); err != nil {
			t.Fatalf("TLS handshake with %s through the upstream proxy: %v", host, err)
		}
		stream = tlsConn
	}
	stream.SetDeadline(time.Now().Add(20 * time.Second))
	io.WriteString(stream, request)
	res, err := http.ReadResponse(bufio.NewReader(stream), nil)
	if err != nil {
		t.Fatalf("reading the response from %s:%d: %v", host, port, err)
	}
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<16))
	res.Body.Close()
	return res, string(body)
}

func connectTo(t *testing.T, c *Connector, pol *egress.Policy, host string, port uint16) net.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	target, err := c.Check(ctx, host, port, pol)
	if err != nil {
		t.Fatalf("Check(%s:%d): %v", host, port, err)
	}
	conn, err := c.Connect(ctx, pol, target)
	if err != nil {
		t.Fatalf("Connect(%s:%d): %v", host, port, err)
	}
	return conn
}

const getRoot = "GET / HTTP/1.1\r\nHost: example.com\r\nConnection: close\r\n\r\n"

func TestSquidDefaultConfigCarriesHTTPAndHTTPSByName(t *testing.T) {
	requireSquid(t)
	s := startSquid(t, "default", 18111, "", "")
	var resolved atomic.Int32
	c := &Connector{Own: StaticOwn(), Resolve: neverResolve(t, &resolved)}
	pol := upstreamPolicy(s.addr, "", "")

	t.Run("plain HTTP on port 80 becomes a proxy-form request, including the next request on the same stream", func(t *testing.T) {
		conn := connectTo(t, c, pol, "example.com", 80)
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(30 * time.Second))
		reader := bufio.NewReader(conn)
		for i, path := range []string{"/", "/?second=1"} {
			io.WriteString(conn, "GET "+path+" HTTP/1.1\r\nHost: example.com\r\nConnection: keep-alive\r\n\r\n")
			res, err := http.ReadResponse(reader, nil)
			if err != nil {
				t.Fatalf("request %d: %v", i+1, err)
			}
			body, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if res.StatusCode != 200 || !strings.Contains(string(body), "Example Domain") {
				t.Fatalf("request %d: %d %q", i+1, res.StatusCode, body[:min(len(body), 80)])
			}
		}
		// Squid는 기본으로 기록에서 질의 문자열을 떼므로(strip_query_terms) 두 번째 요청은 "/?"로 남는다.
		if !s.logHas("GET http://example.com/ ", "/200") || !s.logHas("GET http://example.com/? ", "/200") {
			t.Fatalf("Squid never saw both absolute-URI requests:\n%s", s.accessLog())
		}
	})

	t.Run("HTTPS on port 443 is tunneled with CONNECT carrying the name", func(t *testing.T) {
		res, body := fetch(t, c, pol, "example.com", 443, getRoot)
		if res.StatusCode != 200 || !strings.Contains(body, "Example Domain") {
			t.Fatalf("%d %q", res.StatusCode, body[:min(len(body), 80)])
		}
		if !s.logHas("CONNECT example.com:443", "TCP_TUNNEL/200", "HIER_DIRECT/") {
			t.Fatalf("Squid never tunneled example.com:443 by name:\n%s", s.accessLog())
		}
	})

	t.Run("the numeric-address rules still apply and never reach the proxy", func(t *testing.T) {
		before := strings.Count(s.accessLog(), "\n")
		for _, host := range []string{"10.0.0.5", "127.0.0.1", "169.254.169.254", "100.64.0.1", "::1", "64:ff9b::a00:1", "224.0.0.1"} {
			if _, err := c.Check(context.Background(), host, 80, pol); !errors.Is(err, ErrDenied) {
				t.Errorf("%s: %v", host, err)
			}
		}
		if after := strings.Count(s.accessLog(), "\n"); after != before {
			t.Errorf("Squid saw %d extra requests for refused numeric addresses", after-before)
		}
	})

	if resolved.Load() != 0 {
		t.Fatalf("the server resolved %d names itself", resolved.Load())
	}
}

func TestSquidRefusesConnectToOtherPortsAndTheReasonIsLogged(t *testing.T) {
	requireSquid(t)
	s := startSquid(t, "ports", 18115, "", "")
	logs := captureLog(t)
	holder := egress.NewHolder(upstreamPolicy(s.addr, "", "", 80, 443, 8080))
	client := dialURL(t, startWisp(t, &Wisp{Connector: &Connector{Own: StaticOwn()}, Egress: holder}, nil))

	if got := client.openStream(1, "example.com", 8080); got != closeBlocked {
		t.Fatalf("the refused CONNECT closed the stream with %#x, want %#x (blocked)", got, closeBlocked)
	}
	if !s.logHas("CONNECT example.com:8080", "TCP_DENIED/403") {
		t.Fatalf("Squid did not refuse the CONNECT:\n%s", s.accessLog())
	}
	text := logs.String()
	for _, want := range []string{"wisp connect refused", "example.com", "port=8080", "viaUpstream=true", "access rules"} {
		if !strings.Contains(text, want) {
			t.Errorf("the refusal log lacks %q:\n%s", want, text)
		}
	}
}

func TestSquidBasicAuth(t *testing.T) {
	requireSquid(t)
	s := startSquid(t, "auth", 18114, basicAuthConfig, passwdEntry(t, "svc", "s3cr3t-pw"))
	c := &Connector{Own: StaticOwn()}
	secret := base64.StdEncoding.EncodeToString([]byte("svc:s3cr3t-pw"))

	t.Run("the right credentials work on port 80 and 443 and Squid logs the user", func(t *testing.T) {
		pol := upstreamPolicy(s.addr, "svc", "s3cr3t-pw")
		for _, port := range []uint16{80, 443} {
			res, body := fetch(t, c, pol, "example.com", port, getRoot)
			if res.StatusCode != 200 || !strings.Contains(body, "Example Domain") {
				t.Fatalf("port %d: %d", port, res.StatusCode)
			}
			for name := range res.Header {
				if strings.HasPrefix(strings.ToLower(name), "proxy-") {
					t.Errorf("port %d: the response carries %s to the guest", port, name)
				}
			}
		}
		if !s.logHas("GET http://example.com/", " svc ", "/200") || !s.logHas("CONNECT example.com:443", " svc ", "TCP_TUNNEL/200") {
			t.Fatalf("Squid did not record the authenticated user:\n%s", s.accessLog())
		}
	})

	t.Run("wrong password: 407 is explained, logged, and the stream is closed", func(t *testing.T) {
		pol := upstreamPolicy(s.addr, "svc", "wrong-password")
		target, err := c.Check(context.Background(), "example.com", 443, pol)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Connect(context.Background(), pol, target)
		var refusal *egress.UpstreamError
		if !errors.As(err, &refusal) || refusal.Status != 407 || !refusal.Authenticated {
			t.Fatalf("CONNECT with a wrong password: %v", err)
		}
		if !strings.Contains(refusal.Describe(), "credentials were rejected") {
			t.Fatalf("explanation: %q", refusal.Describe())
		}
		if strings.Contains(err.Error(), "wrong-password") || strings.Contains(err.Error(), base64.StdEncoding.EncodeToString([]byte("svc:wrong-password"))) {
			t.Fatalf("the error leaks the password: %v", err)
		}
		if !s.logHas("CONNECT example.com:443", "TCP_DENIED/407") {
			t.Fatalf("Squid did not deny:\n%s", s.accessLog())
		}

		// 포트 80은 첫 요청에서 407을 받는다. 게스트에는 아무것도 전달하지 않고 연결을 닫으며 이유를 서버 로그에 남긴다.
		logs := captureLog(t)
		holder := egress.NewHolder(pol)
		client := dialURL(t, startWisp(t, &Wisp{Connector: c, Egress: holder}, nil))
		data, closed := client.exchange(1, "example.com", 80, getRoot)
		if len(data) != 0 {
			t.Fatalf("the guest received %q after a 407", data)
		}
		if closed == 0 {
			t.Fatal("the stream was left open after a 407")
		}
		text := logs.String()
		for _, want := range []string{"407", "example.com", "credentials were rejected"} {
			if !strings.Contains(text, want) {
				t.Errorf("the 407 log lacks %q:\n%s", want, text)
			}
		}
		if strings.Contains(text, "wrong-password") || strings.Contains(text, base64.StdEncoding.EncodeToString([]byte("svc:wrong-password"))) {
			t.Errorf("the log leaks the password:\n%s", text)
		}
	})

	t.Run("no credentials saved: 407 says so", func(t *testing.T) {
		pol := upstreamPolicy(s.addr, "", "")
		target, _ := c.Check(context.Background(), "example.com", 443, pol)
		_, err := c.Connect(context.Background(), pol, target)
		var refusal *egress.UpstreamError
		if !errors.As(err, &refusal) || refusal.Status != 407 || refusal.Authenticated || !strings.Contains(refusal.Describe(), "none are saved") {
			t.Fatalf("%v", err)
		}
	})

	// 자격 증명은 게스트로 가는 어떤 바이트에도 없다: 성공한 80 포트 응답 전체를 훑는다.
	t.Run("the guest-bound bytes never contain the credentials", func(t *testing.T) {
		pol := upstreamPolicy(s.addr, "svc", "s3cr3t-pw")
		conn := connectTo(t, c, pol, "example.com", 80)
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(20 * time.Second))
		io.WriteString(conn, getRoot)
		all, _ := io.ReadAll(conn)
		for _, leak := range []string{secret, "s3cr3t-pw", "Proxy-Authorization"} {
			if strings.Contains(string(all), leak) {
				t.Errorf("the response bytes contain %q", leak)
			}
		}
		if len(all) == 0 {
			t.Fatal("empty response")
		}
	})
}

// 아래 도우미는 Wisp 클라이언트에 스트림을 열고 데이터를 모으는 기능을 더한다.

// openStream은 스트림 하나를 CONNECT만 하고(데이터 없음) 서버가 바로 닫으면 그 사유를, 열려 있으면 0을 돌려준다.
func (c *wispClient) openStream(id uint32, host string, port uint16) byte {
	c.t.Helper()
	payload := append([]byte{1, byte(port), byte(port >> 8)}, host...)
	if err := c.conn.WriteMessage(websocket.BinaryMessage, frame(1, id, payload)); err != nil {
		c.t.Fatal(err)
	}
	c.conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	for {
		_, b, err := c.conn.ReadMessage()
		if err != nil {
			c.t.Fatalf("stream %d: %v", id, err)
		}
		if binary.LittleEndian.Uint32(b[1:]) == id && b[0] == 4 {
			return b[5]
		}
		if binary.LittleEndian.Uint32(b[1:]) == id && b[0] == 2 {
			return 0
		}
		if b[0] == 3 {
			// 연결이 열리면 데이터가 오지 않아도 계속 기다리지 않도록 짧은 휴지 뒤 열린 것으로 본다.
			c.conn.SetReadDeadline(time.Now().Add(1500 * time.Millisecond))
			if _, b2, err := c.conn.ReadMessage(); err != nil {
				return 0
			} else if b2[0] == 4 && binary.LittleEndian.Uint32(b2[1:]) == id {
				return b2[5]
			}
			return 0
		}
	}
}

// exchange는 스트림을 열고 요청을 보낸 뒤 서버가 닫을 때까지 게스트로 온 데이터와 닫힘 사유를 돌려준다. 시간이 다 되면 사유 0이다.
func (c *wispClient) exchange(id uint32, host string, port uint16, request string) (data []byte, closeReason byte) {
	c.t.Helper()
	payload := append([]byte{1, byte(port), byte(port >> 8)}, host...)
	c.conn.WriteMessage(websocket.BinaryMessage, frame(1, id, payload))
	c.conn.WriteMessage(websocket.BinaryMessage, frame(2, id, []byte(request)))
	deadline := time.Now().Add(20 * time.Second)
	for {
		c.conn.SetReadDeadline(deadline)
		_, b, err := c.conn.ReadMessage()
		if err != nil {
			return data, 0
		}
		if binary.LittleEndian.Uint32(b[1:]) != id {
			continue
		}
		switch b[0] {
		case 2:
			data = append(data, b[5:]...)
		case 4:
			return data, b[5]
		}
	}
}
