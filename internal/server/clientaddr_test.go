package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"net"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/lawnect/sandboxer/internal/clientaddr"
)

// accessLine은 로그에서 /healthz가 아닌 요청 줄 가운데 path가 같은 것의 ip 값을 돌려준다.
func accessIP(t *testing.T, h *harness, path string) string {
	t.Helper()
	matches := regexp.MustCompile(`msg=request method=\S+ path=`+regexp.QuoteMeta(path)+`[^\n]* ip=(\S+)`).FindAllStringSubmatch(h.logs.String(), -1)
	if len(matches) == 0 {
		t.Fatalf("no access log line for %s:\n%s", path, h.logs.String())
	}
	return matches[len(matches)-1][1]
}

func TestAccessLogShowsTheRealClientBehindATrustedProxy(t *testing.T) {
	// httptest 서버의 상대는 127.0.0.1이다. 이 목록은 그것을 프록시로 믿는다.
	trust, err := clientaddr.Parse("127.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	h := newHarnessWith(t, func(o *Options) { o.Trust = trust })
	h.do("GET", "/robots.txt", map[string]string{"X-Forwarded-For": "1.1.1.1, 203.0.113.77", "X-Forwarded-Proto": "https"}, nil)
	if got := accessIP(t, h, "/robots.txt"); got != "203.0.113.77" {
		t.Errorf("trusted proxy: ip = %s (the forged 1.1.1.1 must not win)", got)
	}
	// 프록시 주소는 proxy에 따로 남고, 프록시를 거치지 않은 요청에는 proxy가 없다.
	if !regexp.MustCompile(`path=/robots.txt[^\n]* ip=203.0.113.77 proxy=127.0.0.1`).MatchString(h.logs.String()) {
		t.Errorf("the access line does not name the proxy:\n%s", h.logs.String())
	}
	// 세션 교환·Host 거절 기록도 같은 값을 쓴다.
	h.do("POST", "/sessions", map[string]string{"Origin": "https://evil.example.org", "Content-Type": "application/json", "X-Forwarded-For": "203.0.113.78"}, strings.NewReader("{}"))
	if !strings.Contains(h.logs.String(), "proxy session request refused") || !strings.Contains(h.logs.String(), "ip=203.0.113.78") {
		t.Errorf("the session refusal does not carry the client address:\n%s", h.logs.String())
	}
	req, _ := http.NewRequest("GET", h.server.URL+"/x", nil)
	req.Host = "other.example.org"
	req.Header.Set("X-Forwarded-For", "203.0.113.79")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if !strings.Contains(h.logs.String(), "unexpected Host header") || !strings.Contains(h.logs.String(), "ip=203.0.113.79") {
		t.Errorf("the Host refusal does not carry the client address:\n%s", h.logs.String())
	}
}

func TestAccessLogIgnoresForwardedHeadersFromUntrustedPeers(t *testing.T) {
	// 믿는 프록시가 10.0.0.0/8뿐이면 127.0.0.1에서 온 위조 머리글은 무시한다.
	trust, _ := clientaddr.Parse("10.0.0.0/8")
	h := newHarnessWith(t, func(o *Options) { o.Trust = trust })
	h.do("GET", "/robots.txt", map[string]string{"X-Forwarded-For": "203.0.113.77", "X-Forwarded-Proto": "https", "Forwarded": "for=203.0.113.78"}, nil)
	if got := accessIP(t, h, "/robots.txt"); got != "127.0.0.1" {
		t.Errorf("untrusted peer: ip = %s, want the peer address", got)
	}
	if strings.Contains(h.logs.String(), "proxy=") {
		t.Errorf("a request that did not come through a trusted proxy must not name one:\n%s", h.logs.String())
	}
}

func TestDefaultTrustIsLoopbackOnly(t *testing.T) {
	h := newHarness(t) // Trust를 안 주면 루프백만 믿는다
	h.do("GET", "/robots.txt", map[string]string{"X-Forwarded-For": "203.0.113.77"}, nil)
	if got := accessIP(t, h, "/robots.txt"); got != "203.0.113.77" {
		t.Errorf("loopback peer with the default trust: ip = %s", got)
	}
}

func TestWarnsOnceWhenTheProxyDoesNotSayHTTPS(t *testing.T) {
	// 믿는 프록시가 아닌 상대에서 온 평문 요청: 이유는 "믿는 목록 밖".
	untrusted, _ := clientaddr.Parse("10.0.0.0/8")
	h := newHarnessWith(t, func(o *Options) { o.Trust = untrusted })
	for range 5 {
		h.do("GET", "/robots.txt", nil, nil)
	}
	out := h.logs.String()
	if got := strings.Count(out, "not a trusted proxy"); got != 1 {
		t.Errorf("untrusted warning logged %d times:\n%s", got, out)
	}
	if !strings.Contains(out, "--trusted-proxies") || !strings.Contains(out, "peer=127.0.0.1") {
		t.Errorf("the warning must name the flag and the peer:\n%s", out)
	}
	// 상태 확인은 프록시를 거치지 않으니 경고하지 않는다.
	h2 := newHarnessWith(t, func(o *Options) { o.Trust = untrusted })
	h2.do("GET", "/healthz", nil, nil)
	if strings.Contains(h2.logs.String(), "public URL is https") {
		t.Errorf("/healthz must not warn:\n%s", h2.logs.String())
	}

	// 믿는 프록시인데 https라고 알리지 않음: 이유는 "머리글 없음". https라고 알리면 경고가 없다.
	trusted, _ := clientaddr.Parse("127.0.0.0/8")
	h3 := newHarnessWith(t, func(o *Options) { o.Trust = trusted })
	h3.do("GET", "/robots.txt", map[string]string{"X-Forwarded-Proto": "https"}, nil)
	if strings.Contains(h3.logs.String(), "public URL is https") {
		t.Errorf("an https request warned:\n%s", h3.logs.String())
	}
	for range 3 {
		h3.do("GET", "/robots.txt", map[string]string{"X-Forwarded-For": "203.0.113.5"}, nil)
	}
	if got := strings.Count(h3.logs.String(), "did not send X-Forwarded-Proto"); got != 1 {
		t.Errorf("missing-header warning logged %d times:\n%s", got, h3.logs.String())
	}
}

func TestHSTSInProxyMode(t *testing.T) {
	h := newHarness(t)
	res := h.do("GET", "/robots.txt", nil, nil)
	if res.Header.Get("Strict-Transport-Security") == "" {
		t.Error("proxy mode with an https public URL keeps sending HSTS")
	}
}

// selfSigned는 시험용 서버 인증서와 그 인증서를 믿는 풀을 만든다.
func selfSigned(t *testing.T, name string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}

func TestDirectTLSServesHSTSOnlyOverTLSAndIgnoresForwardedHeaders(t *testing.T) {
	cert, pool := selfSigned(t, publicHost)
	h := newHarnessWith(t, func(o *Options) { o.Trust = clientaddr.None(); o.DirectTLS = true })

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- h.srv.ServeTLS(ctx, ln, &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{"h2", "http/1.1"}, MinVersion: tls.VersionTLS12})
	}()

	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: publicHost},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, ln.Addr().String())
		},
		ForceAttemptHTTP2: true,
	}}
	req, _ := http.NewRequest("GET", "https://"+publicHost+"/robots.txt", nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.200") // 직접 TLS에서는 누구의 머리글도 믿지 않는다
	req.Header.Set("X-Forwarded-Proto", "http")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
	if res.TLS == nil || res.Header.Get("Strict-Transport-Security") == "" {
		t.Errorf("TLS response: tls=%v HSTS=%q", res.TLS != nil, res.Header.Get("Strict-Transport-Security"))
	}
	if res.ProtoMajor != 2 {
		t.Errorf("HTTP/2 was not negotiated: %s", res.Proto)
	}
	if got := accessIP(t, h, "/robots.txt"); got != "127.0.0.1" {
		t.Errorf("direct TLS: ip = %s, forged header must be ignored", got)
	}
	if strings.Contains(h.logs.String(), "public URL is https") {
		t.Errorf("direct TLS must not print the proxy warning:\n%s", h.logs.String())
	}

	// 같은 핸들러를 평문 리스너로 열면(잘못된 구성) HSTS는 붙지 않는다.
	plain := h.do("GET", "/robots.txt", nil, nil)
	if plain.Header.Get("Strict-Transport-Security") != "" {
		t.Errorf("a plain HTTP response must not carry HSTS in direct TLS mode: %q", plain.Header.Get("Strict-Transport-Security"))
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("ServeTLS ended with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("ServeTLS did not stop with its context")
	}
}
