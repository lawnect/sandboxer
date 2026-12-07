package tlsmode

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/acme"
)

// logBuffer는 시험 중 slog 출력을 모은다.
type logBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func captureLogs(t *testing.T) *logBuffer {
	t.Helper()
	logs := &logBuffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return logs
}

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test Private CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(10 * 365 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return &testCA{cert: cert, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

// issue는 이름 목록에 대한 인증서와 키를 PEM으로 만든다.
func (ca *testCA) issue(t *testing.T, serial int64, notBefore, notAfter time.Time, names ...string) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
		NotBefore: notBefore, NotAfter: notAfter, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
}

func writeFiles(t *testing.T, dir string, certPEM, keyPEM []byte) (certFile, keyFile string) {
	t.Helper()
	certFile, keyFile = filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

func serialOf(t *testing.T, c *tls.Certificate) int64 {
	t.Helper()
	return c.Leaf.SerialNumber.Int64()
}

func TestParseMode(t *testing.T) {
	for in, want := range map[string]Mode{"": Proxy, "proxy": Proxy, "ACME": ACME, " files ": Files} {
		if got, err := ParseMode(in); err != nil || got != want {
			t.Errorf("ParseMode(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"https", "letsencrypt", "acme,files"} {
		if _, err := ParseMode(in); err == nil || !strings.Contains(err.Error(), "--tls") {
			t.Errorf("ParseMode(%q) = %v", in, err)
		}
	}
	if Proxy.Direct() || !ACME.Direct() || !Files.Direct() {
		t.Error("Direct() is true for acme and files only")
	}
}

func TestHostPolicyRefusesOtherNames(t *testing.T) {
	policy := HostPolicy([]string{"Sandbox.Example.com", "console.example.com"})
	ctx := context.Background()
	for _, ok := range []string{"sandbox.example.com", "SANDBOX.example.com", "sandbox.example.com.", "sandbox.example.com:18238", "console.example.com", "sandbox.example.com:80"} {
		if err := policy(ctx, ok); err != nil {
			t.Errorf("policy(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "example.com", "evil.sandbox.example.com", "sandbox.example.com.evil.test", "127.0.0.1", "localhost", "other.example.com", "sandbox.example.com@evil.test", strings.Repeat("a", 300) + ".example.com"} {
		err := policy(ctx, bad)
		if err == nil {
			t.Errorf("policy(%q) was accepted", bad)
		} else if len(err.Error()) > 200 {
			t.Errorf("policy error for a long name is not clipped: %d bytes", len(err.Error()))
		}
	}
}

func TestNewACMEValidation(t *testing.T) {
	dir := t.TempDir()
	for _, host := range []string{"127.0.0.1", "localhost", "intranet", "app.localhost"} {
		if _, err := New(Config{Mode: ACME, PublicHost: host, DataDir: dir}); err == nil || !strings.Contains(err.Error(), "DNS name") {
			t.Errorf("New(acme, %q) = %v", host, err)
		}
	}
	if _, err := New(Config{Mode: ACME, PublicHost: "::1", DataDir: dir}); err == nil {
		t.Error("an IPv6 address is not a DNS name")
	}
	if _, err := New(Config{Mode: Proxy, PublicHost: "sandbox.example.com", DataDir: dir}); err == nil {
		t.Error("proxy mode has no certificates")
	}
	if _, err := New(Config{Mode: ACME, PublicHost: "sandbox.example.com", DataDir: dir, ACMEDirectory: "http://ca.example.com/dir"}); err == nil || !strings.Contains(err.Error(), "https") {
		t.Errorf("plain http directory on a remote host = %v", err)
	}
	if _, err := New(Config{Mode: ACME, PublicHost: "sandbox.example.com", DataDir: dir, ACMECAFile: filepath.Join(dir, "missing.pem")}); err == nil {
		t.Error("a missing CA file must be refused")
	}
	notPEM := filepath.Join(dir, "garbage.pem")
	os.WriteFile(notPEM, []byte("hello"), 0o600)
	if _, err := New(Config{Mode: ACME, PublicHost: "sandbox.example.com", DataDir: dir, ACMECAFile: notPEM}); err == nil || !strings.Contains(err.Error(), "PEM") {
		t.Errorf("a CA file without PEM = %v", err)
	}
}

func TestACMENamesAndStorage(t *testing.T) {
	dir := t.TempDir()
	creds, err := New(Config{
		Mode: ACME, PublicHost: "Sandbox.Example.com", DataDir: dir,
		AdminHosts:    []string{"console.example.com", "localhost", "127.0.0.1", "intranet", "sandbox.example.com", "[::1]", "CONSOLE.example.com:8443"},
		ACMEDirectory: "http://127.0.0.1:1/dir", // 루프백 http는 시험용으로 허용한다
	})
	if err != nil {
		t.Fatal(err)
	}
	// 공개 이름과 관리 콘솔의 DNS 이름만 받는다. 루프백·IP·점 없는 이름·중복은 빠진다.
	if got := strings.Join(creds.Names(), ","); got != "sandbox.example.com,console.example.com" {
		t.Errorf("names = %s", got)
	}
	for _, name := range []string{"sandbox.example.com", "console.example.com", "SANDBOX.example.com:443"} {
		if !creds.Allowed(name) {
			t.Errorf("%q should be allowed", name)
		}
	}
	for _, name := range []string{"example.com", "localhost", "127.0.0.1", ""} {
		if creds.Allowed(name) {
			t.Errorf("%q must not be allowed", name)
		}
	}
	// 인증서 보관 폴더는 소유자만 쓴다(CA 주소마다 폴더가 따로다).
	cache := CacheDir(dir, "http://127.0.0.1:1/dir")
	info, err := os.Stat(cache)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("acme folder = %v %v", info, err)
	}
	// 느슨해진 권한도 시작할 때 700으로 되돌린다.
	if err := os.Chmod(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Config{Mode: ACME, PublicHost: "sandbox.example.com", DataDir: dir, ACMEDirectory: "http://127.0.0.1:1/dir"}); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(cache); info.Mode().Perm() != 0o700 {
		t.Errorf("acme folder mode after start = %v", info.Mode().Perm())
	}
}

func TestACMETLSConfigAnswersChallengesAndRefusesOtherNames(t *testing.T) {
	logs := captureLogs(t)
	creds, err := New(Config{Mode: ACME, PublicHost: "sandbox.example.com", DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	cfg := creds.PageTLS()
	if cfg.MinVersion < tls.VersionTLS12 {
		t.Errorf("min version = %x", cfg.MinVersion)
	}
	protos := strings.Join(cfg.NextProtos, ",")
	if !strings.Contains(protos, "h2") || !strings.Contains(protos, "http/1.1") || !strings.Contains(protos, "acme-tls/1") {
		t.Errorf("ALPN = %s", protos)
	}
	// 다른 이름의 접속은 CA에 요청하지 않고 거절한다(스캐너가 발급 요청을 일으키지 못한다).
	for _, name := range []string{"other.example.com", "127.0.0.1", ""} {
		cert, err := cfg.GetCertificate(&tls.ClientHelloInfo{ServerName: name, SupportedProtos: []string{"h2"}})
		if err == nil || cert != nil {
			t.Errorf("GetCertificate(%q) = %v, %v", name, cert, err)
		}
	}
	// 같은 거절을 되풀이해도, 스캐너처럼 이름을 바꿔 가며 보내도 로그는 한 줄이다(모든 낯선 이름이 열쇠 하나를 나눠 쓴다).
	for i := range 2000 {
		cfg.GetCertificate(&tls.ClientHelloInfo{ServerName: "other.example.com"})
		cfg.GetCertificate(&tls.ClientHelloInfo{ServerName: fmt.Sprintf("scan-%d.example.net", i)})
	}
	if got := strings.Count(logs.String(), "the server name is not configured"); got != 1 {
		t.Errorf("policy refusal logged %d times:\n%s", got, logs.String())
	}
}

func TestACMEWarnsAboutAdminHostsItCannotCover(t *testing.T) {
	logs := captureLogs(t)
	creds, err := New(Config{Mode: ACME, PublicHost: "sandbox.example.com", DataDir: t.TempDir(), AdminHosts: []string{"*.example.com", "localhost", "console.example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(creds.Names(), ","); got != "sandbox.example.com,console.example.com" {
		t.Errorf("names = %s", got)
	}
	// 와일드카드는 빠지되 경고가 남고, 원래 받지 않는 루프백 이름은 경고하지 않는다.
	if !strings.Contains(logs.String(), "*.example.com") || strings.Count(logs.String(), "--admin-host is not a name") != 1 {
		t.Errorf("warnings:\n%s", logs.String())
	}
}

func TestFilesRefusesClientCertificatesAndWarnsAboutSharedKeys(t *testing.T) {
	logs := captureLogs(t)
	ca := newTestCA(t)
	dir := t.TempDir()
	now := time.Now()
	// 클라이언트 인증 용도만 적힌 인증서는 서버 인증서로 쓰지 않는다.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(9), Subject: pkix.Name{CommonName: "sandbox.example.com"}, DNSNames: []string{"sandbox.example.com"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalPKCS8PrivateKey(key)
	certFile, keyFile := writeFiles(t, dir, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
	if _, err := NewReloader(certFile, keyFile, "sandbox.example.com", time.Minute, nil); err == nil || !strings.Contains(err.Error(), "serverAuth") {
		t.Errorf("a client-only certificate = %v", err)
	}
	// 다른 사용자가 읽을 수 있는 키 파일은 받되 경고한다. 600이면 경고하지 않는다.
	good, goodKey := ca.issue(t, 10, now.Add(-time.Hour), now.Add(24*time.Hour), "sandbox.example.com")
	certFile, keyFile = writeFiles(t, dir, good, goodKey)
	if _, err := NewReloader(certFile, keyFile, "sandbox.example.com", time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), "private key file can be read") {
		t.Errorf("a 600 key must not warn:\n%s", logs.String())
	}
	if err := os.Chmod(keyFile, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := NewReloader(certFile, keyFile, "sandbox.example.com", time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && !strings.Contains(logs.String(), "private key file can be read") {
		t.Errorf("a 644 key must warn:\n%s", logs.String())
	}
}

func TestFilesCredentialsAndReload(t *testing.T) {
	logs := captureLogs(t)
	ca := newTestCA(t)
	dir := t.TempDir()
	now := time.Now()
	certPEM, keyPEM := ca.issue(t, 1, now.Add(-time.Hour), now.Add(90*24*time.Hour), "sandbox.example.com")
	certFile, keyFile := writeFiles(t, dir, certPEM, keyPEM)

	creds, err := New(Config{Mode: Files, PublicHost: "sandbox.example.com", CertFile: certFile, KeyFile: keyFile})
	if err != nil {
		t.Fatal(err)
	}
	cfg := creds.PageTLS()
	get := func(name string) *tls.Certificate {
		t.Helper()
		cert, err := cfg.GetCertificate(&tls.ClientHelloInfo{ServerName: name})
		if err != nil {
			t.Fatal(err)
		}
		return cert
	}
	if serialOf(t, get("sandbox.example.com")) != 1 {
		t.Fatal("first certificate is not serial 1")
	}
	// 인증서 하나가 모든 이름에 쓰인다(files는 이름 허용 목록이 없다).
	if serialOf(t, get("other.example.com")) != 1 {
		t.Fatal("files serves the same certificate for any name")
	}

	reloader := creds.reloader
	if changed, err := reloader.Reload(); changed || err != nil {
		t.Fatalf("reload without a change = %v, %v", changed, err)
	}

	// 새 인증서 파일로 바꾸면 다시 읽는다.
	certPEM2, keyPEM2 := ca.issue(t, 2, now.Add(-time.Hour), now.Add(120*24*time.Hour), "sandbox.example.com")
	writeFiles(t, dir, certPEM2, keyPEM2)
	if changed, err := reloader.Reload(); !changed || err != nil {
		t.Fatalf("reload after replacing the files = %v, %v", changed, err)
	}
	if serialOf(t, get("sandbox.example.com")) != 2 {
		t.Fatal("the new certificate is not served")
	}

	// 키와 맞지 않는 인증서는 받지 않고 이전 것을 계속 쓴다. 같은 이유는 한 번만 적는다.
	certPEM3, _ := ca.issue(t, 3, now.Add(-time.Hour), now.Add(120*24*time.Hour), "sandbox.example.com")
	writeFiles(t, dir, certPEM3, keyPEM2)
	for range 3 {
		if changed, err := reloader.Reload(); changed || err == nil || !strings.Contains(err.Error(), "pair") {
			t.Fatalf("reload with a wrong key = %v, %v", changed, err)
		}
	}
	if serialOf(t, get("x.example.com")) != 2 {
		t.Fatal("a rejected file replaced the working certificate")
	}
	if got := strings.Count(logs.String(), "cannot be used"); got != 1 {
		t.Errorf("the same failure was logged %d times:\n%s", got, logs.String())
	}

	// 이미 만료된 인증서도 받지 않는다.
	expiredPEM, expiredKey := ca.issue(t, 4, now.Add(-48*time.Hour), now.Add(-time.Hour), "sandbox.example.com")
	writeFiles(t, dir, expiredPEM, expiredKey)
	if changed, err := reloader.Reload(); changed || err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("reload with an expired certificate = %v, %v", changed, err)
	}
	// 공개 이름을 덮지 않는 인증서로 바꾸는 실수도 받지 않는다(모든 브라우저가 실패하게 된다).
	wrongPEM, wrongKey := ca.issue(t, 6, now.Add(-time.Hour), now.Add(100*24*time.Hour), "other.example.org")
	writeFiles(t, dir, wrongPEM, wrongKey)
	if changed, err := reloader.Reload(); changed || err == nil || !strings.Contains(err.Error(), "does not cover") {
		t.Fatalf("reload with a certificate for another name = %v, %v", changed, err)
	}
	if serialOf(t, get("x.example.com")) != 2 {
		t.Fatal("a certificate for another name replaced the working one")
	}
	// 읽을 수 없는 파일(지워짐)도 마찬가지다.
	os.Remove(certFile)
	if _, err := reloader.Reload(); err == nil {
		t.Fatal("a missing file must be an error")
	}
	if serialOf(t, get("x.example.com")) != 2 {
		t.Fatal("the working certificate was dropped")
	}

	// 복구하면 다시 받고, 이전 실패 기록은 지워져 같은 실패가 나중에 또 나면 다시 적는다.
	certPEM5, keyPEM5 := ca.issue(t, 5, now.Add(-time.Hour), now.Add(100*24*time.Hour), "sandbox.example.com")
	writeFiles(t, dir, certPEM5, keyPEM5)
	if changed, err := reloader.Reload(); !changed || err != nil {
		t.Fatalf("reload after the fix = %v, %v", changed, err)
	}
	if serialOf(t, get("x.example.com")) != 5 {
		t.Fatal("the fixed certificate is not served")
	}
}

func TestFilesRefusesBadStart(t *testing.T) {
	ca := newTestCA(t)
	dir := t.TempDir()
	now := time.Now()
	good, goodKey := ca.issue(t, 1, now.Add(-time.Hour), now.Add(24*time.Hour), "sandbox.example.com")
	certFile, keyFile := writeFiles(t, dir, good, goodKey)

	if _, err := New(Config{Mode: Files, PublicHost: "sandbox.example.com", CertFile: certFile}); err == nil || !strings.Contains(err.Error(), "--tls-key") {
		t.Errorf("missing key flag = %v", err)
	}
	if _, err := New(Config{Mode: Files, PublicHost: "sandbox.example.com", CertFile: filepath.Join(dir, "nope"), KeyFile: keyFile}); err == nil {
		t.Error("a missing certificate file must stop the server from starting")
	}
	// 공개 이름을 덮지 않는 인증서는 시작할 때 거절한다(브라우저마다 오류가 나므로).
	if _, err := New(Config{Mode: Files, PublicHost: "other.example.org", CertFile: certFile, KeyFile: keyFile}); err == nil || !strings.Contains(err.Error(), "other.example.org") {
		t.Errorf("a certificate for another name = %v", err)
	}
	old, oldKey := ca.issue(t, 2, now.Add(-48*time.Hour), now.Add(-time.Hour), "sandbox.example.com")
	writeFiles(t, dir, old, oldKey)
	if _, err := New(Config{Mode: Files, PublicHost: "sandbox.example.com", CertFile: certFile, KeyFile: keyFile}); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Errorf("an expired certificate = %v", err)
	}
	if _, err := NewReloader(certFile, keyFile, "", time.Minute, func() time.Time { return now.Add(-30 * 24 * time.Hour) }); err == nil || !strings.Contains(err.Error(), "not valid before") {
		t.Errorf("a certificate from the future = %v", err)
	}
}

func TestReloaderRunNoticesChangesAndWarnsAboutExpiry(t *testing.T) {
	logs := captureLogs(t)
	ca := newTestCA(t)
	dir := t.TempDir()
	now := time.Now()
	soon, soonKey := ca.issue(t, 1, now.Add(-time.Hour), now.Add(5*24*time.Hour), "sandbox.example.com")
	certFile, keyFile := writeFiles(t, dir, soon, soonKey)
	reloader, err := NewReloader(certFile, keyFile, "sandbox.example.com", 20*time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "expires soon") {
		t.Errorf("no expiry warning at start:\n%s", logs.String())
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { reloader.Run(ctx); close(done) }()
	fresh, freshKey := ca.issue(t, 2, now.Add(-time.Hour), now.Add(200*24*time.Hour), "sandbox.example.com")
	writeFiles(t, dir, fresh, freshKey)
	deadline := time.Now().Add(5 * time.Second)
	for {
		cert, _ := reloader.GetCertificate(nil)
		if serialOf(t, cert) == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the periodic check did not pick up the new certificate")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop with its context")
	}
}

func TestFilesServeHTTPSWithReload(t *testing.T) {
	captureLogs(t)
	ca := newTestCA(t)
	dir := t.TempDir()
	now := time.Now()
	c1, k1 := ca.issue(t, 1, now.Add(-time.Hour), now.Add(24*time.Hour), "sandbox.example.com")
	certFile, keyFile := writeFiles(t, dir, c1, k1)
	creds, err := New(Config{Mode: Files, PublicHost: "sandbox.example.com", CertFile: certFile, KeyFile: keyFile, ReloadInterval: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	creds.Start(ctx)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "tls="+strings.ToLower(tls.VersionName(r.TLS.Version)))
	})
	go Serve(ctx, "test https", tls.NewListener(ln, creds.PageTLS()), handler)

	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(ca.pem)
	servedSerial := func() int64 {
		conn, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{RootCAs: roots, ServerName: "sandbox.example.com"})
		if err != nil {
			t.Fatalf("handshake: %v", err)
		}
		defer conn.Close()
		return conn.ConnectionState().PeerCertificates[0].SerialNumber.Int64()
	}
	if servedSerial() != 1 {
		t.Fatal("first handshake did not get serial 1")
	}
	c2, k2 := ca.issue(t, 2, now.Add(-time.Hour), now.Add(48*time.Hour), "sandbox.example.com")
	writeFiles(t, dir, c2, k2)
	deadline := time.Now().Add(5 * time.Second)
	for servedSerial() != 2 {
		if time.Now().After(deadline) {
			t.Fatal("a new handshake still gets the old certificate; no restart is needed but the files were not re-read")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestAdminTLSServesPublicCertificateForLoopbackNames(t *testing.T) {
	captureLogs(t)
	ca := newTestCA(t)
	dir := t.TempDir()
	now := time.Now()
	c, k := ca.issue(t, 1, now.Add(-time.Hour), now.Add(24*time.Hour), "sandbox.example.com")
	certFile, keyFile := writeFiles(t, dir, c, k)
	creds, err := New(Config{Mode: Files, PublicHost: "sandbox.example.com", CertFile: certFile, KeyFile: keyFile})
	if err != nil {
		t.Fatal(err)
	}
	cfg := creds.AdminTLS()
	for _, name := range []string{"", "localhost", "127.0.0.1", "sandbox.example.com"} {
		cert, err := cfg.GetCertificate(&tls.ClientHelloInfo{ServerName: name})
		if err != nil || serialOf(t, cert) != 1 {
			t.Errorf("admin certificate for %q = %v, %v", name, cert, err)
		}
	}
	// acme는 이름 없는 접속·루프백 이름에는 공개 이름으로 바꿔 요청하고, 그 밖의 허용 안 된 이름은 거절한다.
	acmeCreds, err := New(Config{Mode: ACME, PublicHost: "sandbox.example.com", DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := acmeCreds.AdminTLS().GetCertificate(&tls.ClientHelloInfo{ServerName: "evil.example.com"}); err == nil {
		t.Error("the admin listener must refuse names that are not configured")
	}
}

func TestRedirect(t *testing.T) {
	redirect := Redirect{
		Origins: map[string]string{"sandbox.example.com": "https://sandbox.example.com", "console.example.com": "https://console.example.com:8443"},
		Default: "https://sandbox.example.com",
	}
	cases := []struct {
		name, method, host, target, want string
	}{
		{"root", "GET", "sandbox.example.com", "/", "https://sandbox.example.com/"},
		{"path and query", "GET", "sandbox.example.com", "/a/b?x=1&y=2", "https://sandbox.example.com/a/b?x=1&y=2"},
		{"head", "HEAD", "sandbox.example.com", "/x", "https://sandbox.example.com/x"},
		{"post keeps its method with 308", "POST", "sandbox.example.com", "/sessions", "https://sandbox.example.com/sessions"},
		{"host with a port", "GET", "sandbox.example.com:80", "/x", "https://sandbox.example.com/x"},
		{"admin name goes to the admin port", "GET", "console.example.com", "/hosts", "https://console.example.com:8443/hosts"},
		{"unknown host goes to the public address", "GET", "evil.example.org", "/x", "https://sandbox.example.com/x"},
		{"no host", "GET", "", "/x", "https://sandbox.example.com/x"},
		{"double slash path stays on our host", "GET", "sandbox.example.com", "//evil.example.org/x", "https://sandbox.example.com//evil.example.org/x"},
		{"encoded path is kept", "GET", "sandbox.example.com", "/a%2Fb%20c", "https://sandbox.example.com/a%2Fb%20c"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(c.method, c.target, nil)
			r.Host = c.host
			w := httptest.NewRecorder()
			redirect.ServeHTTP(w, r)
			if w.Code != http.StatusPermanentRedirect {
				t.Fatalf("status = %d", w.Code)
			}
			if got := w.Header().Get("Location"); got != c.want {
				t.Errorf("Location = %q, want %q", got, c.want)
			}
		})
	}
	// 절대 주소 형식의 요청 줄(`GET http://evil.example.org/x`)로도 다른 사이트로 보내지 않는다.
	r := httptest.NewRequest("GET", "http://evil.example.org/x?y=1", nil)
	w := httptest.NewRecorder()
	redirect.ServeHTTP(w, r)
	if got := w.Header().Get("Location"); got != "https://sandbox.example.com/x?y=1" {
		t.Errorf("absolute-form Location = %q", got)
	}
	// 상태 확인은 이동하지 않는다.
	w = httptest.NewRecorder()
	redirect.ServeHTTP(w, httptest.NewRequest("GET", "/healthz", nil))
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != "ok" {
		t.Errorf("/healthz = %d %q", w.Code, w.Body)
	}
}

func TestHTTPHandlerAnswersChallengeOnlyForConfiguredNames(t *testing.T) {
	captureLogs(t)
	creds, err := New(Config{Mode: ACME, PublicHost: "sandbox.example.com", DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	handler := creds.HTTPHandler(Redirect{Default: "https://sandbox.example.com"})
	// 다른 이름으로 온 확인 요청은 403이다. 알 수 없는 토큰은 허용한 이름이라도 404다.
	r := httptest.NewRequest("GET", "/.well-known/acme-challenge/abc", nil)
	r.Host = "evil.example.org"
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Errorf("challenge for another name = %d", w.Code)
	}
	r = httptest.NewRequest("GET", "/.well-known/acme-challenge/abc", nil)
	r.Host = "sandbox.example.com:18238" // Pebble처럼 포트가 붙은 Host도 이름으로 본다
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound {
		t.Errorf("unknown token for a configured name = %d", w.Code)
	}
	// 확인 요청이 아닌 요청은 https로 영구 이동한다.
	r = httptest.NewRequest("GET", "/index.html", nil)
	r.Host = "sandbox.example.com"
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusPermanentRedirect || w.Header().Get("Location") != "https://sandbox.example.com/index.html" {
		t.Errorf("plain request = %d %q", w.Code, w.Header().Get("Location"))
	}
}

func TestErrorLogLowersHandshakeNoise(t *testing.T) {
	logs := captureLogs(t)
	logger := ErrorLog()
	logger.Print("http: TLS handshake error from 203.0.113.1:5555: EOF")
	logger.Print("http: Accept error: too many open files; retrying in 5ms")
	out := logs.String()
	if !strings.Contains(out, "level=DEBUG") || !strings.Contains(out, "level=WARN") {
		t.Errorf("log levels:\n%s", out)
	}
}

// ACME 보관 폴더는 CA마다 갈라진다: 기본 CA는 acme, 스테이징·사내 CA는 디렉터리 주소마다 따로다(스테이징 인증서가 운영 전환 뒤에도 나가지 않게).
func TestCacheDirSeparatesCertificateAuthorities(t *testing.T) {
	const data = "/var/lib/sandboxer"
	production := CacheDir(data, "")
	if production != filepath.Join(data, "acme") || CacheDir(data, acme.LetsEncryptURL) != production {
		t.Errorf("default CA folder = %q", production)
	}
	staging := CacheDir(data, "https://acme-staging-v02.api.letsencrypt.org/directory")
	private := CacheDir(data, "https://ca.internal.example/acme/directory")
	if staging == production || private == production || staging == private {
		t.Errorf("folders must differ: production=%q staging=%q private=%q", production, staging, private)
	}
	if !strings.HasPrefix(filepath.Base(staging), "acme-") || len(filepath.Base(staging)) != len("acme-")+8 {
		t.Errorf("staging folder = %q", staging)
	}
	if again := CacheDir(data, "https://acme-staging-v02.api.letsencrypt.org/directory"); again != staging {
		t.Errorf("the folder is not stable: %q vs %q", again, staging)
	}
	// 실제로 그 폴더가 만들어지고 700이다.
	dir := t.TempDir()
	if _, err := New(Config{Mode: ACME, PublicHost: "sandbox.example.com", DataDir: dir, ACMEDirectory: "https://acme-staging-v02.api.letsencrypt.org/directory"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(CacheDir(dir, "https://acme-staging-v02.api.letsencrypt.org/directory"))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("staging folder = %v %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "acme")); err == nil {
		t.Error("the default folder must not be created when another CA is configured")
	}
}
