package tlsmode

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"slices"
	"sync"
	"time"
)

// expiryWarning은 인증서가 이 기간 안에 만료되면 운영자에게 알리는 기준이다.
const expiryWarning = 14 * 24 * time.Hour

func parseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("it must look like https://ca.example.com/acme/directory")
	}
	return u, nil
}

// Reloader는 인증서 파일 한 쌍을 들고 있다가, 파일 내용이 바뀌면 다시 읽는다.
//
// ## 목적
//   - 사내 CA가 준 인증서를 갱신할 때 서버를 다시 시작하지 않게 한다.
//
// ## 파이프라인
//
//	[NewReloader] 첫 읽기(실패하면 서버가 시작하지 않음) → [Reloader.Run] 주기마다 두 파일의 내용 지문을 비교 → 달라졌으면 [Reloader.Reload]
//	  → 읽기·키 짝·만료 검사를 모두 통과해야 바꿈 → [Reloader.GetCertificate]는 늘 마지막으로 통과한 인증서를 돌려줌
//
// ## 불변식
//   - 새 파일이 잘못이면(읽을 수 없음·키가 안 맞음·만료·공개 이름을 안 덮음) 이전 인증서를 계속 쓴다. 서버는 멈추지 않는다.
//   - 같은 실패 이유는 한 번만 로그에 적는다(주기마다 같은 줄이 쌓이지 않게). 이유가 바뀌거나 성공하면 다시 적는다.
//   - 파일 지문은 두 파일의 내용이다(수정 시각이 아님). 같은 시각·크기로 덮어써도, 심볼릭 링크를 바꿔도 알아챈다.
type Reloader struct {
	certFile, keyFile string
	host              string // 비어 있지 않으면 인증서가 이 이름을 덮어야 받아들인다
	interval          time.Duration
	now               func() time.Time

	mu          sync.RWMutex
	current     *tls.Certificate
	fingerprint [sha256.Size]byte
	lastError   string
	lastWarned  time.Time
}

// NewReloader는 파일을 한 번 읽고 검사한다. 읽을 수 없거나 키가 맞지 않거나 이미 만료됐거나 host를 덮지 않으면 오류다.
// host가 비어 있지 않으면 다시 읽을 때도 같은 이름 검사를 한다(엉뚱한 이름의 인증서로 바꿔 모든 브라우저가 실패하는 일을 막는다).
func NewReloader(certFile, keyFile, host string, interval time.Duration, now func() time.Time) (*Reloader, error) {
	if interval <= 0 {
		interval = DefaultReloadInterval
	}
	if now == nil {
		now = time.Now
	}
	r := &Reloader{certFile: certFile, keyFile: keyFile, host: host, interval: interval, now: now}
	cert, fingerprint, err := r.load()
	if err != nil {
		return nil, err
	}
	r.current, r.fingerprint = cert, fingerprint
	r.warnIfExpiring(cert.Leaf)
	warnIfKeyShared(keyFile)
	return r, nil
}

// warnIfKeyShared는 개인 키 파일을 그룹이나 다른 사용자가 읽을 수 있으면 시작할 때 한 번 알린다(키가 새면 누구나 이 서버를 사칭할 수 있다).
// 권한 비트가 뜻이 없는 Windows는 보지 않는다.
func warnIfKeyShared(keyFile string) {
	if runtime.GOOS == "windows" {
		return
	}
	info, err := os.Stat(keyFile)
	if err != nil {
		return
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		slog.Warn("the TLS private key file can be read by other users; restrict it to the server's user (chmod 600)", "file", keyFile, "mode", fmt.Sprintf("%#o", perm))
	}
}

// load는 두 파일을 읽어 인증서를 만든다. 한 번 읽은 바이트로 지문과 인증서를 같이 만든다(읽는 사이 파일이 바뀌어도 둘이 어긋나지 않는다).
func (r *Reloader) load() (*tls.Certificate, [sha256.Size]byte, error) {
	var zero [sha256.Size]byte
	certPEM, err := os.ReadFile(r.certFile)
	if err != nil {
		return nil, zero, fmt.Errorf("read the certificate file: %w", err)
	}
	keyPEM, err := os.ReadFile(r.keyFile)
	if err != nil {
		return nil, zero, fmt.Errorf("read the key file: %w", err)
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, zero, fmt.Errorf("the certificate and key do not form a usable pair: %w", err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return nil, zero, fmt.Errorf("parse the certificate: %w", err)
	}
	cert.Leaf = leaf
	// 용도가 적혀 있는데 서버 인증(또는 모든 용도)이 없으면 브라우저가 거절한다. 그런 인증서로 바꾸지 않는다.
	if len(leaf.ExtKeyUsage) > 0 && !slices.ContainsFunc(leaf.ExtKeyUsage, func(u x509.ExtKeyUsage) bool { return u == x509.ExtKeyUsageServerAuth || u == x509.ExtKeyUsageAny }) {
		return nil, zero, errors.New("the certificate is not for TLS servers (its extended key usage has no serverAuth)")
	}
	if r.host != "" {
		if err := leaf.VerifyHostname(r.host); err != nil {
			return nil, zero, fmt.Errorf("the certificate does not cover %q (the certificate names are %v): %w", r.host, certificateNames(leaf), err)
		}
	}
	if now := r.now(); now.After(leaf.NotAfter) {
		return nil, zero, fmt.Errorf("the certificate expired on %s", leaf.NotAfter.UTC().Format(time.RFC3339))
	} else if now.Before(leaf.NotBefore) {
		return nil, zero, fmt.Errorf("the certificate is not valid before %s (is the server clock right?)", leaf.NotBefore.UTC().Format(time.RFC3339))
	}
	h := sha256.New()
	h.Write(certPEM)
	h.Write([]byte{0})
	h.Write(keyPEM)
	var fingerprint [sha256.Size]byte
	copy(fingerprint[:], h.Sum(nil))
	return &cert, fingerprint, nil
}

func certificateNames(leaf *x509.Certificate) []string {
	names := append([]string(nil), leaf.DNSNames...)
	if len(names) == 0 && leaf.Subject.CommonName != "" {
		names = append(names, leaf.Subject.CommonName)
	}
	for _, ip := range leaf.IPAddresses {
		names = append(names, ip.String())
	}
	return names
}

// GetCertificate는 마지막으로 검사를 통과한 인증서를 돌려준다. 접속 이름은 보지 않는다(인증서 하나가 모든 이름에 쓰인다).
func (r *Reloader) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.current, nil
}

// Reload는 파일 내용이 달라졌으면 다시 읽어 바꾼다. 바뀌었는지와 오류를 돌려준다. 오류가 나면 이전 인증서가 그대로 남는다.
func (r *Reloader) Reload() (changed bool, err error) {
	cert, fingerprint, err := r.load()
	if err != nil {
		// 같은 파일이 같은 이유로 계속 틀린 것이면 한 번만 적는다.
		r.mu.Lock()
		repeated := r.lastError == err.Error()
		r.lastError = err.Error()
		r.mu.Unlock()
		if !repeated {
			slog.Warn("the certificate files cannot be used; the previous certificate stays in use", "certFile", r.certFile, "keyFile", r.keyFile, "error", err)
		}
		return false, err
	}
	r.mu.Lock()
	r.lastError = ""
	if fingerprint == r.fingerprint {
		r.mu.Unlock()
		return false, nil
	}
	r.current, r.fingerprint = cert, fingerprint
	r.lastWarned = time.Time{}
	r.mu.Unlock()
	slog.Info("reloaded the certificate files", "certFile", r.certFile, "names", certificateNames(cert.Leaf), "serial", cert.Leaf.SerialNumber.Text(16), "notAfter", cert.Leaf.NotAfter.UTC().Format(time.RFC3339))
	r.warnIfExpiring(cert.Leaf)
	return true, nil
}

// Run은 주기마다 [Reloader.Reload]를 부른다. ctx가 끝나면 돌아온다.
func (r *Reloader) Run(ctx context.Context) {
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.Reload()
			r.mu.RLock()
			leaf := r.current.Leaf
			r.mu.RUnlock()
			r.warnIfExpiring(leaf)
		}
	}
}

// warnIfExpiring은 만료가 가까운 인증서를 하루에 한 번까지 알린다.
func (r *Reloader) warnIfExpiring(leaf *x509.Certificate) {
	now := r.now()
	remaining := leaf.NotAfter.Sub(now)
	if remaining > expiryWarning {
		return
	}
	r.mu.Lock()
	if !r.lastWarned.IsZero() && now.Sub(r.lastWarned) < 24*time.Hour {
		r.mu.Unlock()
		return
	}
	r.lastWarned = now
	r.mu.Unlock()
	slog.Warn("the certificate expires soon; replace the certificate and key files (the server reads them again by itself)", "certFile", r.certFile, "notAfter", leaf.NotAfter.UTC().Format(time.RFC3339), "remaining", remaining.Round(time.Hour))
}

// httpClientTrusting은 시스템 루트에 file의 CA를 더한 HTTP 클라이언트를 만든다.
func httpClientTrusting(file string) (*http.Client, error) {
	pemBytes, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("read --acme-ca-file: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pemBytes) {
		return nil, fmt.Errorf("--acme-ca-file %q holds no PEM certificate", file)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return &http.Client{Transport: transport}, nil
}
