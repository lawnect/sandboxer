package tlsmode

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 이 파일의 시험은 Docker의 Pebble(Let's Encrypt의 시험용 ACME 서버)에서 실제로 인증서를 받는다.
// SANDBOXER_PEBBLE_TEST=1일 때만 돈다. 컨테이너 이름은 sbx-tls-pebble이고 시험이 끝나면 지운다.
// 포트는 SANDBOXER_PEBBLE_PORT_BASE(기본 18230)부터 6개를 쓴다: 디렉터리·관리·HTTP-01·HTTPS·(안 쓰는 TLS 확인 포트).
//
// Pebble의 확인 서버는 컨테이너 안에서 sandbox.test를 호스트 주소로 풀어(--add-host) 호스트의 80·443 대신 시험 포트로 실제 접속한다.
// PEBBLE_VA_ALWAYS_VALID는 쓰지 않는다: 확인은 건너뛰지 않고 실제로 한다.

const (
	pebbleImage     = "ghcr.io/letsencrypt/pebble:latest"
	pebbleContainer = "sbx-tls-pebble"
	pebbleHost      = "sandbox.test"
)

type pebblePorts struct{ directory, management, http, https, unused int }

func pebblePortsFromEnv(t *testing.T) pebblePorts {
	t.Helper()
	base := 18230
	if v := os.Getenv("SANDBOXER_PEBBLE_PORT_BASE"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			t.Fatalf("SANDBOXER_PEBBLE_PORT_BASE = %q", v)
		}
		base = n
	}
	return pebblePorts{directory: base, management: base + 1, http: base + 2, https: base + 3, unused: base + 4}
}

func requirePebble(t *testing.T) {
	t.Helper()
	if os.Getenv("SANDBOXER_PEBBLE_TEST") != "1" {
		t.Skip("set SANDBOXER_PEBBLE_TEST=1 to run the Docker Pebble tests (needs docker and the ghcr.io/letsencrypt/pebble image)")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Fatalf("SANDBOXER_PEBBLE_TEST=1 but docker is not in PATH: %v", err)
	}
}

func dockerRun(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

type pebble struct {
	t         *testing.T
	ports     pebblePorts
	minicaPEM string // 디렉터리 서버의 인증서를 확인할 CA 파일
	root      *x509.CertPool
}

// startPebble은 Pebble을 띄운다. tlsPort는 Pebble가 TLS-ALPN-01 확인을 걸 호스트 포트다.
func startPebble(t *testing.T, ports pebblePorts, tlsPort int) *pebble {
	t.Helper()
	exec.Command("docker", "rm", "-f", pebbleContainer).Run() // 이름이 sbx-tls-pebble인 이전 시험 컨테이너만 지운다
	dir := t.TempDir()
	config := map[string]any{"pebble": map[string]any{
		"listenAddress": "0.0.0.0:14000", "managementListenAddress": "0.0.0.0:15000",
		"certificate": "/test/certs/localhost/cert.pem", "privateKey": "/test/certs/localhost/key.pem",
		"httpPort": ports.http, "tlsPort": tlsPort, "ocspResponderURL": "", "externalAccountBindingRequired": false,
	}}
	data, _ := json.Marshal(config)
	configFile := filepath.Join(dir, "pebble-config.json")
	if err := os.WriteFile(configFile, data, 0o644); err != nil {
		t.Fatal(err)
	}
	dockerRun(t, "create", "--name", pebbleContainer, "--add-host", pebbleHost+":host-gateway",
		"-p", fmt.Sprintf("127.0.0.1:%d:14000", ports.directory), "-p", fmt.Sprintf("127.0.0.1:%d:15000", ports.management),
		"-e", "PEBBLE_VA_NOSLEEP=1", pebbleImage, "-config", "/pebble-config.json")
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("pebble log:\n%s", pebbleLogs())
		}
		exec.Command("docker", "rm", "-f", pebbleContainer).Run()
	})
	dockerRun(t, "cp", configFile, pebbleContainer+":/pebble-config.json")
	minica := filepath.Join(dir, "pebble.minica.pem")
	dockerRun(t, "cp", pebbleContainer+":/test/certs/pebble.minica.pem", minica)
	dockerRun(t, "start", pebbleContainer)

	p := &pebble{t: t, ports: ports, minicaPEM: minica}
	pem, err := os.ReadFile(minica)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pem)
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	deadline := time.Now().Add(30 * time.Second)
	for {
		res, err := client.Get(fmt.Sprintf("https://localhost:%d/dir", ports.directory))
		if err == nil {
			res.Body.Close()
			if res.StatusCode == 200 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("Pebble did not answer on its directory: %v\n%s", err, pebbleLogs())
		}
		time.Sleep(300 * time.Millisecond)
	}
	// Pebble가 이번 실행에서 만든 루트(발급한 인증서를 확인할 때 쓴다).
	res, err := client.Get(fmt.Sprintf("https://localhost:%d/roots/0", ports.management))
	if err != nil {
		t.Fatalf("Pebble root: %v", err)
	}
	rootPEM, _ := io.ReadAll(res.Body)
	res.Body.Close()
	p.root = x509.NewCertPool()
	if !p.root.AppendCertsFromPEM(rootPEM) {
		t.Fatalf("Pebble root is not PEM: %q", rootPEM)
	}
	return p
}

// pebbleLines는 Pebble 로그에서 needles 중 하나를 담은 줄만 골라 돌려준다.
func pebbleLines(needles ...string) string {
	var kept []string
	for _, line := range strings.Split(pebbleLogs(), "\n") {
		for _, needle := range needles {
			if strings.Contains(line, needle) {
				kept = append(kept, line)
				break
			}
		}
	}
	return strings.Join(kept, "\n")
}

func pebbleLogs() string {
	out, _ := exec.Command("docker", "logs", pebbleContainer).CombinedOutput()
	return string(out)
}

func (p *pebble) directory() string {
	return fmt.Sprintf("https://localhost:%d/dir", p.ports.directory)
}

// listeners는 80번(HTTP-01 + 이동)과 443번(TLS) 자리의 시험 포트를 연다. 0.0.0.0에 연다: Pebble가 컨테이너 밖에서 접속한다.
type listeners struct {
	challengeHits  atomic.Int32 // HTTP-01 확인 요청 가운데 200으로 답한 수
	alpnHandshakes atomic.Int32 // TLS-ALPN-01 확인 접속 수
	httpsRequests  atomic.Int32
	closeAll       func()
}

func startListeners(t *testing.T, ctx context.Context, creds *Credentials, ports pebblePorts) *listeners {
	t.Helper()
	l := &listeners{}
	httpLn, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", ports.http))
	if err != nil {
		t.Fatalf("listen http: %v", err)
	}
	httpsLn, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", ports.https))
	if err != nil {
		httpLn.Close()
		t.Fatalf("listen https: %v", err)
	}
	redirect := Redirect{Default: "https://" + pebbleHost + ":" + strconv.Itoa(ports.https), Origins: map[string]string{pebbleHost: "https://" + pebbleHost + ":" + strconv.Itoa(ports.https)}}
	httpHandler := creds.HTTPHandler(redirect)
	go Serve(ctx, "pebble http", httpLn, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/.well-known/acme-challenge/") {
			rec := &statusRecorder{ResponseWriter: w}
			httpHandler.ServeHTTP(rec, r)
			if rec.status == 0 || rec.status == 200 {
				l.challengeHits.Add(1)
			}
			return
		}
		httpHandler.ServeHTTP(w, r)
	}))
	cfg := creds.PageTLS()
	inner := cfg.GetCertificate
	cfg.GetCertificate = func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if wantsToken(h) {
			l.alpnHandshakes.Add(1)
		}
		return inner(h)
	}
	go Serve(ctx, "pebble https", tls.NewListener(httpsLn, cfg), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.httpsRequests.Add(1)
		io.WriteString(w, "hello over "+tls.VersionName(r.TLS.Version))
	}))
	return l
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) { r.status = code; r.ResponseWriter.WriteHeader(code) }

// fetchVerified는 Pebble 루트로 검증하면서 https 시험 포트에 접속해 인증서 사슬과 응답을 돌려준다.
func (p *pebble) fetchVerified(t *testing.T, serverName string) ([]*x509.Certificate, string, error) {
	t.Helper()
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp", fmt.Sprintf("127.0.0.1:%d", p.ports.https), &tls.Config{
		ServerName: serverName, RootCAs: p.root, NextProtos: []string{"http/1.1"},
	})
	if err != nil {
		return nil, "", err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", serverName)
	body, _ := io.ReadAll(conn)
	return conn.ConnectionState().PeerCertificates, string(body), nil
}

func TestPebbleIssuance(t *testing.T) {
	requirePebble(t)
	ports := pebblePortsFromEnv(t)
	logs := captureLogs(t)

	scenarios := []struct {
		name    string
		tlsPort int
		verify  func(t *testing.T, l *listeners)
	}{
		{
			// autocert는 TLS-ALPN-01을 먼저 시도한다. Pebble가 443 자리(여기서는 HTTPS 시험 포트)로 걸어 확인한다.
			name: "tls-alpn-01", tlsPort: ports.https,
			verify: func(t *testing.T, l *listeners) {
				if l.alpnHandshakes.Load() == 0 {
					t.Error("Pebble never validated through TLS-ALPN-01")
				}
				if l.challengeHits.Load() != 0 {
					t.Error("HTTP-01 was used although TLS-ALPN-01 was reachable")
				}
			},
		},
		{
			// TLS-ALPN-01이 막힌 환경(Pebble의 TLS 확인 포트에 아무도 없음): autocert가 새 주문으로 HTTP-01로 넘어가 80번 리스너가 실제로 답한다.
			name: "http-01 fallback", tlsPort: ports.unused,
			verify: func(t *testing.T, l *listeners) {
				if l.challengeHits.Load() == 0 {
					t.Error("Pebble never validated through HTTP-01 on the plain listener")
				}
				if l.alpnHandshakes.Load() != 0 {
					t.Error("a TLS-ALPN-01 handshake arrived although the TLS validation port was closed")
				}
			},
		},
	}
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			p := startPebble(t, ports, sc.tlsPort)
			dataDir := t.TempDir()
			creds, err := New(Config{Mode: ACME, PublicHost: pebbleHost, DataDir: dataDir, ACMEDirectory: p.directory(), ACMECAFile: p.minicaPEM, ACMEEmail: "admin@example.test"})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			l := startListeners(t, ctx, creds, ports)
			creds.Start(ctx) // 첫 방문자 전에 미리 받는다

			// 미리 받기가 끝나면 첫 접속은 기다림 없이 인증서를 받는다(최대 60초까지 기다려 본다).
			var chain []*x509.Certificate
			var body string
			for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(500 * time.Millisecond) {
				chain, body, err = p.fetchVerified(t, pebbleHost)
				if err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("no verified handshake within 60s: %v\n--- server log ---\n%s\n--- pebble ---\n%s", err, logs.String(), pebbleLogs())
				}
			}
			// 발급된 인증서가 Pebble 루트로 검증되고(위 핸드셰이크가 이미 검증했다), 이름과 발급자가 맞다.
			leaf := chain[0]
			if err := leaf.VerifyHostname(pebbleHost); err != nil {
				t.Errorf("leaf does not cover %s: %v", pebbleHost, err)
			}
			if !strings.Contains(leaf.Issuer.CommonName, "Pebble") {
				t.Errorf("issuer = %q", leaf.Issuer.CommonName)
			}
			if !strings.Contains(body, "200 OK") || !strings.Contains(body, "hello over TLS 1.3") {
				t.Errorf("response over the issued certificate:\n%s", body)
			}
			sc.verify(t, l)
			t.Logf("Pebble validated the name (HTTP-01 answers=%d, TLS-ALPN-01 handshakes=%d):\n%s", l.challengeHits.Load(), l.alpnHandshakes.Load(), pebbleLines("alidat", "http-01", "tls-alpn-01", "Issued"))

			// 허용하지 않은 이름은 인증서 요청 없이 거절한다.
			if _, _, err := p.fetchVerified(t, "other.example.com"); err == nil {
				t.Error("a name outside the allow list got a certificate")
			}
			if strings.Contains(pebbleLogs(), "other.example.com") {
				t.Error("Pebble received an order for a name outside the allow list")
			}

			// 인증서와 계정 키는 데이터 폴더의 acme에만 있고 소유자만 읽는다.
			entries, err := os.ReadDir(CacheDir(dataDir, p.directory()))
			if err != nil || len(entries) < 2 {
				t.Fatalf("acme folder = %v, %v", entries, err)
			}
			info, _ := os.Stat(CacheDir(dataDir, p.directory()))
			if info.Mode().Perm() != 0o700 {
				t.Errorf("acme folder mode = %v", info.Mode().Perm())
			}
			for _, e := range entries {
				fi, _ := e.Info()
				if fi.Mode().Perm()&0o077 != 0 {
					t.Errorf("%s is readable by others: %v", e.Name(), fi.Mode().Perm())
				}
			}
			if !strings.Contains(logs.String(), "serving a certificate") {
				t.Errorf("no log line says which certificate is in use:\n%s", logs.String())
			}

			// 다시 시작해도(같은 데이터 폴더·같은 CA 주소) CA에 가지 않고 보관된 인증서를 쓴다: Pebble을 멈춰 CA에 닿을 수 없게 해 본다.
			cancel()
			time.Sleep(300 * time.Millisecond)
			dockerRun(t, "stop", pebbleContainer)
			second, err := New(Config{Mode: ACME, PublicHost: pebbleHost, DataDir: dataDir, ACMEDirectory: p.directory(), ACMECAFile: p.minicaPEM})
			if err != nil {
				t.Fatal(err)
			}
			ctx2, cancel2 := context.WithCancel(context.Background())
			defer cancel2()
			startListeners(t, ctx2, second, ports)
			chain2, _, err := p.fetchVerified(t, pebbleHost)
			if err != nil {
				t.Fatalf("handshake after restart: %v", err)
			}
			if chain2[0].SerialNumber.Cmp(leaf.SerialNumber) != 0 {
				t.Error("the restarted server did not reuse the stored certificate")
			}
			cancel2()
			time.Sleep(300 * time.Millisecond)
		})
	}
}

// 허용 이름 밖의 HTTP-01 요청은 Pebble 없이도 거절한다는 것을 실제 80번 리스너 모양으로 확인한다(인증서를 요청하지 않는다).
func TestPebbleNameOutsideAllowListIsRefusedWithoutAnOrder(t *testing.T) {
	requirePebble(t)
	ports := pebblePortsFromEnv(t)
	p := startPebble(t, ports, ports.https)
	creds, err := New(Config{Mode: ACME, PublicHost: pebbleHost, DataDir: t.TempDir(), ACMEDirectory: p.directory(), ACMECAFile: p.minicaPEM})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startListeners(t, ctx, creds, ports)
	// Start를 부르지 않는다: 접속이 들어올 때만 발급이 일어나므로, 허용하지 않은 이름의 접속은 주문을 만들지 않아야 한다.
	for _, name := range []string{"other.example.com", "evil.sandbox.test"} {
		if _, _, err := p.fetchVerified(t, name); err == nil {
			t.Errorf("%s got a certificate", name)
		}
	}
	if strings.Contains(pebbleLogs(), "new-order") || strings.Contains(pebbleLogs(), "other.example.com") {
		t.Errorf("an order reached Pebble for a name outside the allow list:\n%s", pebbleLogs())
	}
}
