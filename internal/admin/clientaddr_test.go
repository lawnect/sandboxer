package admin

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lawnect/sandboxer/internal/clientaddr"
)

// proxied는 콘솔 핸들러를 직접 불러, TCP 상대 주소와 머리글을 시험이 정한 값으로 보낸다.
func (f *apiFixture) proxied(remote string, header http.Header, name string) *httptest.ResponseRecorder {
	f.t.Helper()
	body, _ := json.Marshal(map[string]string{"name": name, "password": "wrong password here"})
	req := httptest.NewRequest("POST", "/admin/api/v1/login", strings.NewReader(string(body)))
	req.Host = "localhost"
	req.RemoteAddr = remote
	req.Header.Set("Origin", "http://localhost")
	req.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		req.Header[http.CanonicalHeaderKey(k)] = v
	}
	rec := httptest.NewRecorder()
	f.console.ServeHTTP(rec, req)
	return rec
}

func TestLoginLimitIsPerRealClientBehindATrustedProxy(t *testing.T) {
	f := newAPI(t)
	trust, err := clientaddr.Parse("10.0.0.2")
	if err != nil {
		t.Fatal(err)
	}
	f.console.cfg.Trust = trust

	// 프록시(10.0.0.2) 뒤의 한 클라이언트가 열 번 틀린다. 한도는 그 클라이언트 주소에만 걸린다.
	for i := range 10 {
		rec := f.proxied("10.0.0.2:4000", http.Header{"X-Forwarded-For": {"203.0.113.50"}}, fmt.Sprintf("ghost%d", i))
		if rec.Code != 401 {
			t.Fatalf("attempt %d = %d %s", i, rec.Code, rec.Body)
		}
	}
	if rec := f.proxied("10.0.0.2:4000", http.Header{"X-Forwarded-For": {"203.0.113.50"}}, "ghost-next"); rec.Code != 429 {
		t.Fatalf("the 11th attempt from the same client = %d, want 429", rec.Code)
	}
	// 같은 프록시를 거친 다른 클라이언트는 막히지 않는다(프록시 주소로 묶이지 않는다).
	if rec := f.proxied("10.0.0.2:4001", http.Header{"X-Forwarded-For": {"203.0.113.51"}}, "ghost-other"); rec.Code != 401 {
		t.Fatalf("another client behind the same proxy = %d, want 401", rec.Code)
	}
	// 감사 기록의 주소도 프록시가 아니라 클라이언트 주소다.
	page, err := f.store.ListAudit(t.Context(), AuditQuery{Category: "session.login_failed", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, entry := range page.Entries {
		seen[entry.IP]++
	}
	if seen["203.0.113.50"] != 10 || seen["203.0.113.51"] != 1 || seen["10.0.0.2"] != 0 {
		t.Errorf("audit addresses = %v", seen)
	}
}

func TestForgedForwardedForFromAnUntrustedPeerDoesNotEscapeTheLimit(t *testing.T) {
	f := newAPI(t)
	trust, _ := clientaddr.Parse("10.0.0.2")
	f.console.cfg.Trust = trust
	// 믿는 프록시가 아닌 주소(198.51.100.4)가 머리글마다 다른 주소를 달아도 모두 그 주소로 센다.
	for i := range 10 {
		rec := f.proxied("198.51.100.4:4000", http.Header{"X-Forwarded-For": {fmt.Sprintf("203.0.113.%d", 100+i)}}, fmt.Sprintf("ghost%d", i))
		if rec.Code != 401 {
			t.Fatalf("attempt %d = %d", i, rec.Code)
		}
	}
	if rec := f.proxied("198.51.100.4:4000", http.Header{"X-Forwarded-For": {"203.0.113.250"}}, "ghost-final"); rec.Code != 429 {
		t.Fatalf("a fresh forged address escaped the limit: %d", rec.Code)
	}
}

func TestSecureCookieFollowsTheTrustedProxyList(t *testing.T) {
	f := newAPI(t)
	c := f.browser()
	c.setupAndSignIn("owner", testPassword)
	trust, _ := clientaddr.Parse("10.0.0.0/8")
	f.console.cfg.Trust = trust

	login := func(remote, origin string, header http.Header) *http.Cookie {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"name": "owner", "password": testPassword})
		req := httptest.NewRequest("POST", "/admin/api/v1/login", strings.NewReader(string(body)))
		req.Host, req.RemoteAddr = "localhost", remote
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		for k, v := range header {
			req.Header[http.CanonicalHeaderKey(k)] = v
		}
		rec := httptest.NewRecorder()
		f.console.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("login = %d %s", rec.Code, rec.Body)
		}
		for _, cookie := range rec.Result().Cookies() {
			if cookie.Name == sessionCookie {
				return cookie
			}
		}
		t.Fatal("no cookie")
		return nil
	}
	// 같은 기계의 프록시가 아니어도(10.x), 목록에 있는 프록시가 https라고 알리면 Secure다.
	if !login("10.9.9.9:1", "https://localhost", http.Header{"X-Forwarded-Proto": {"https"}}).Secure {
		t.Error("a trusted proxy says https: the cookie must be Secure")
	}
	// 목록에 없는 주소의 X-Forwarded-Proto는 무시한다.
	if login("198.51.100.4:1", "http://localhost", http.Header{"X-Forwarded-Proto": {"https"}}).Secure {
		t.Error("an untrusted peer must not be able to set Secure")
	}
	// 루프백은 이 목록에 없으므로 더 이상 믿지 않는다(옛 하드코딩이 없다).
	if login("127.0.0.1:1", "http://localhost", http.Header{"X-Forwarded-Proto": {"https"}}).Secure {
		t.Error("loopback is trusted only when the list says so")
	}
	// 기본 목록(nil)은 루프백이다.
	f.console.cfg.Trust = nil
	if !login("127.0.0.1:1", "https://localhost", http.Header{"X-Forwarded-Proto": {"https"}}).Secure {
		t.Error("the default list trusts loopback")
	}
}

func TestNoTrustedProxiesMeansHeadersNeverMakeARequestSecure(t *testing.T) {
	req := httptest.NewRequest("GET", "/admin/api/v1/session", nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.1")
	req.Header.Set("X-Forwarded-Proto", "https")
	req = clientaddr.None().Resolve(req)
	if secureRequest(req) || clientIP(req) != "192.0.2.1" {
		t.Errorf("secure=%v ip=%s", secureRequest(req), clientIP(req))
	}
}

func selfSignedFor(t *testing.T, name string) (tls.Certificate, *x509.CertPool) {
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

// 관리 리스너에 TLS 설정을 주면 TLS로 받고, 그 위의 로그인 쿠키는 Secure이며, 머리글의 X-Forwarded-*는 목록이 없으면 무시된다.
func TestConsoleServesTLSWhenConfigured(t *testing.T) {
	f := newAPI(t)
	c := f.browser()
	c.setupAndSignIn("owner", testPassword)
	cert, pool := selfSignedFor(t, "console.example.com")
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := probe.Addr().String()
	probe.Close()
	f.console.cfg.Listen = address
	f.console.cfg.Trust = clientaddr.None()
	f.console.cfg.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.console.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "console.example.com"},
	}}
	var res *http.Response
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		req, _ := http.NewRequest("POST", "https://"+address+"/admin/api/v1/login", strings.NewReader(`{"name":"owner","password":"`+testPassword+`"}`))
		req.Host = "localhost"
		req.Header.Set("Origin", "https://localhost")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-Proto", "http")
		res, err = client.Do(req)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no TLS answer from the console: %v", err)
		}
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.TLS == nil {
		t.Fatalf("login over TLS = %d tls=%v", res.StatusCode, res.TLS != nil)
	}
	secure := false
	for _, cookie := range res.Cookies() {
		secure = secure || (cookie.Name == sessionCookie && cookie.Secure)
	}
	if !secure {
		t.Errorf("the cookie set over TLS is not Secure: %v", res.Header["Set-Cookie"])
	}
	// 같은 포트에 평문으로 말하면 TLS 리스너가 거절한다(평문 응답이 새지 않는다).
	plain, err := http.Get("http://" + address + "/admin/api/v1/setup-state")
	if err == nil {
		defer plain.Body.Close()
		if plain.StatusCode == 200 {
			t.Error("the TLS listener answered a plain HTTP request with 200")
		}
	}
}
