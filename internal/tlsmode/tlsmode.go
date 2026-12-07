// Package tlsmode는 `sandboxer serve`가 TLS를 직접 끝내는 두 방식(acme, files)의 인증서와 리스너 도우미를 담는다.
//
// ## 목적
//   - `acme`: 서버가 Let's Encrypt(또는 사내 ACME CA)에서 인증서를 받아 갱신한다(golang.org/x/crypto/acme/autocert).
//   - `files`: 사내 CA 등이 준 인증서·키 파일을 쓰고, 파일이 바뀌면 재시작 없이 다시 읽는다. 폐쇄망용이다.
//   - 세 번째 방식 `proxy`(앞단 프록시가 TLS를 끝냄)는 인증서가 없으므로 이 패키지를 쓰지 않는다.
//
// ## 파이프라인
//
//	[New] → (acme) 이름 허용 목록 + 인증서 보관 폴더 / (files) 인증서 읽기와 이름 확인
//	  → [Credentials.PageTLS]  : 페이지 리스너(443)용 TLS 설정
//	  → [Credentials.AdminTLS] : 관리 리스너(루프백이 아닐 때)용 TLS 설정
//	  → [Credentials.HTTPHandler] : 80번 리스너(HTTP-01 확인 + 나머지는 https로 308)
//	  → [Credentials.Start] : (acme) 시작하자마자 인증서를 미리 받음 / (files) 주기 검사
//
// ## 불변식
//   - acme는 공개 주소의 호스트와 `--admin-host`의 DNS 이름만 받는다(HostPolicy). 이 밖의 이름은 인증서를 요청하지 않고 거절한다.
//   - 인증서와 계정 키는 `<data-dir>/acme`(권한 700)에만 둔다.
//   - files의 새 인증서가 읽히지 않거나 키와 맞지 않거나 이미 만료됐으면 이전 인증서로 계속 받고, 이유를 로그에 남긴다(같은 이유는 한 번만).
//   - 80번 리스너는 허용한 이름만 https 주소로 보낸다. 요청의 Host를 그대로 되돌려 주소를 만들지 않는다(열린 리다이렉트 금지).
package tlsmode

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
	"golang.org/x/net/idna"
)

// Mode는 TLS를 누가 끝내는지다.
type Mode string

const (
	// Proxy는 앞단 리버스 프록시가 TLS를 끝내고 이 서버는 평문을 받는다.
	Proxy Mode = "proxy"
	// ACME는 서버가 ACME CA에서 인증서를 직접 받는다.
	ACME Mode = "acme"
	// Files는 서버가 인증서 파일을 직접 쓴다.
	Files Mode = "files"
)

// ParseMode는 `--tls` 값을 읽는다.
func ParseMode(s string) (Mode, error) {
	switch m := Mode(strings.ToLower(strings.TrimSpace(s))); m {
	case Proxy, ACME, Files:
		return m, nil
	case "":
		return Proxy, nil
	}
	return "", fmt.Errorf("--tls must be proxy, acme or files, not %q", s)
}

// Direct는 이 서버가 TLS를 직접 끝내는 방식인지다.
func (m Mode) Direct() bool { return m == ACME || m == Files }

// Config는 [New]의 입력이다.
type Config struct {
	Mode Mode
	// PublicHost는 공개 주소의 호스트 이름(포트 없음)이다.
	PublicHost string
	// AdminHosts는 `--admin-host` 이름이다. acme는 이 중 DNS 이름도 인증서를 받는다.
	AdminHosts []string
	// DataDir은 acme의 인증서 보관 폴더(<DataDir>/acme)를 만들 위치다.
	DataDir string
	// ACMEEmail은 CA가 문제를 알릴 연락처다(선택).
	ACMEEmail string
	// ACMEDirectory는 ACME 디렉터리 주소다. 비우면 Let's Encrypt 운영이다.
	ACMEDirectory string
	// ACMECAFile은 ACME 디렉터리 서버의 인증서를 확인할 때 시스템 루트에 더 믿을 CA(PEM)다. 사내 ACME CA용이다.
	ACMECAFile string
	// CertFile·KeyFile은 files 방식의 인증서 체인과 키(PEM)다.
	CertFile, KeyFile string
	// ReloadInterval은 files 방식이 파일을 다시 살피는 주기다. 0이면 [DefaultReloadInterval]이다.
	ReloadInterval time.Duration
	// Now는 시험에서 시계를 바꿀 때 쓴다. nil이면 time.Now다.
	Now func() time.Time
}

// DefaultReloadInterval은 files 방식의 기본 검사 주기다.
const DefaultReloadInterval = time.Minute

// Credentials는 직접 TLS를 끝내는 방식의 인증서 공급원이다.
type Credentials struct {
	mode     Mode
	names    []string // acme가 인증서를 받을 이름(소문자 ASCII)
	primary  string
	manager  *autocert.Manager
	reloader *Reloader
	now      func() time.Time

	logMu    sync.Mutex
	lastLog  map[string]time.Time // 같은 문제를 너무 자주 적지 않으려는 기록
	lastCert map[string]string    // 이름별로 마지막에 적은 인증서 일련번호
}

// New는 설정을 확인하고 인증서 공급원을 만든다. 잘못된 설정은 여기서 거절한다(서버가 뜨기 전).
func New(cfg Config) (*Credentials, error) {
	if !cfg.Mode.Direct() {
		return nil, fmt.Errorf("tls mode %q has no certificates of its own", cfg.Mode)
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	host, err := normalizeName(cfg.PublicHost)
	if err != nil || host == "" {
		return nil, fmt.Errorf("the public host %q is not a valid name", cfg.PublicHost)
	}
	c := &Credentials{mode: cfg.Mode, primary: host, now: now, lastLog: map[string]time.Time{}, lastCert: map[string]string{}}
	switch cfg.Mode {
	case ACME:
		if err := c.initACME(cfg); err != nil {
			return nil, err
		}
	case Files:
		if cfg.CertFile == "" || cfg.KeyFile == "" {
			return nil, errors.New("--tls=files needs both --tls-cert and --tls-key")
		}
		interval := cfg.ReloadInterval
		if interval <= 0 {
			interval = DefaultReloadInterval
		}
		reloader, err := NewReloader(cfg.CertFile, cfg.KeyFile, host, interval, now)
		if err != nil {
			return nil, fmt.Errorf("--tls-cert and --tls-key: %w", err)
		}
		c.reloader = reloader
		c.names = collectNames(host, cfg.AdminHosts, false)
	}
	return c, nil
}

func collectNames(primary string, adminHosts []string, acmeOnly bool) []string {
	seen := map[string]bool{primary: true}
	names := []string{primary}
	for _, raw := range adminHosts {
		name, err := normalizeName(raw)
		if err != nil {
			if acmeOnly {
				// 와일드카드나 잘못된 이름은 인증서 대상에서 빠진다. 조용히 빼면 콘솔 주소의 인증서가 왜 어긋나는지 운영자가 알 길이 없다.
				slog.Warn("--admin-host is not a name an ACME certificate can cover, so it was left out; the console serves the public name's certificate for it", "adminHost", clip(raw), "error", err)
			}
			continue
		}
		if name == "" || seen[name] {
			continue
		}
		if acmeOnly {
			if !IsDNSName(name) {
				continue // 루프백 이름·IP·점 없는 이름은 인증서를 받지 않는다. 콘솔은 이 이름들에 대해 공개 이름의 인증서를 낸다.
			}
		} else if isLoopbackName(name) {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	return names
}

// normalizeName은 이름을 소문자 ASCII(IDNA)로 맞춘다. 포트와 끝 점은 떼어 낸다.
func normalizeName(host string) (string, error) {
	host = strings.TrimSpace(host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if host == "" {
		return "", nil
	}
	ascii, err := idna.Lookup.ToASCII(host)
	if err != nil {
		return "", err
	}
	return ascii, nil
}

// IsDNSName은 ACME가 인증서를 줄 수 있는 모양의 이름인지 본다: IP 주소·localhost·점 없는 이름은 아니다.
func IsDNSName(name string) bool {
	if name == "" || name == "localhost" || strings.HasSuffix(name, ".localhost") || !strings.Contains(name, ".") {
		return false
	}
	if _, err := netip.ParseAddr(name); err == nil {
		return false
	}
	return true
}

func isLoopbackName(name string) bool {
	if name == "localhost" || strings.HasSuffix(name, ".localhost") {
		return true
	}
	a, err := netip.ParseAddr(strings.Trim(name, "[]"))
	return err == nil && a.IsLoopback()
}

func (c *Credentials) initACME(cfg Config) error {
	if !IsDNSName(c.primary) {
		return fmt.Errorf("--tls=acme needs a public DNS name in --public-url; %q is an IP address, localhost or a single label, which no ACME CA signs", c.primary)
	}
	c.names = collectNames(c.primary, cfg.AdminHosts, true)
	dir := CacheDir(cfg.DataDir, cfg.ACMEDirectory)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create the certificate folder: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("restrict the certificate folder to its owner: %w", err)
	}
	manager := &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		Cache:      autocert.DirCache(dir),
		HostPolicy: HostPolicy(c.names),
		Email:      cfg.ACMEEmail,
	}
	if cfg.ACMEDirectory != "" || cfg.ACMECAFile != "" {
		directory := cfg.ACMEDirectory
		if directory == "" {
			directory = acme.LetsEncryptURL
		}
		client := &acme.Client{DirectoryURL: directory}
		if directory != acme.LetsEncryptURL {
			if err := checkDirectoryURL(directory); err != nil {
				return err
			}
		}
		if cfg.ACMECAFile != "" {
			httpClient, err := httpClientTrusting(cfg.ACMECAFile)
			if err != nil {
				return err
			}
			client.HTTPClient = httpClient
		}
		manager.Client = client
	}
	c.manager = manager
	return nil
}

// CacheDir은 ACME 계정 키와 인증서를 쌓는 폴더다. 기본 CA(Let's Encrypt 운영)는 `<data-dir>/acme`, 다른 CA(스테이징·사내 CA)는 디렉터리 주소마다
// `<data-dir>/acme-<주소 해시 8자>`다. 폴더가 CA마다 갈라져 있어, 스테이징으로 시험한 뒤 옵션을 빼고 운영으로 옮겨도
// 브라우저가 믿지 않는 스테이징 인증서가 캐시에서 그대로 나가지 않는다.
func CacheDir(dataDir, directory string) string {
	if directory == "" || directory == acme.LetsEncryptURL {
		return filepath.Join(dataDir, "acme")
	}
	sum := sha256.Sum256([]byte(directory))
	return filepath.Join(dataDir, "acme-"+hex.EncodeToString(sum[:4]))
}

// checkDirectoryURL은 ACME 디렉터리 주소가 https이거나 루프백 http인지 본다. 평문 http로는 CA의 응답을 믿을 수 없다.
func checkDirectoryURL(raw string) error {
	u, err := parseURL(raw)
	if err != nil {
		return fmt.Errorf("--acme-directory %q is not a valid address: %w", raw, err)
	}
	if u.Scheme == "https" {
		return nil
	}
	if u.Scheme == "http" && isLoopbackName(strings.ToLower(u.Hostname())) {
		return nil
	}
	return fmt.Errorf("--acme-directory %q must be an https address", raw)
}

// HostPolicy는 names에 든 이름(포트가 붙어도 이름만 본다)만 허용하는 autocert 정책이다.
func HostPolicy(names []string) autocert.HostPolicy {
	allowed := make(map[string]bool, len(names))
	for _, n := range names {
		if normalized, err := normalizeName(n); err == nil && normalized != "" {
			allowed[normalized] = true
		}
	}
	return func(_ context.Context, host string) error {
		normalized, err := normalizeName(host)
		if err != nil || !allowed[normalized] {
			return fmt.Errorf("the name %q is not one this server was configured for", clip(host))
		}
		return nil
	}
}

func clip(s string) string {
	if len(s) > 80 {
		return s[:80] + "..."
	}
	return s
}

// Names는 인증서가 덮는(acme는 받을) 이름이다.
func (c *Credentials) Names() []string { return append([]string(nil), c.names...) }

// Allowed는 이름이 허용 목록에 있는지 본다.
func (c *Credentials) Allowed(host string) bool {
	normalized, err := normalizeName(host)
	if err != nil {
		return false
	}
	for _, n := range c.names {
		if n == normalized {
			return true
		}
	}
	return false
}

// canonicalSNI는 RFC 6066 TLS SNI를 엄격하게 정규화해 허용 목록의 정규 이름을 돌려준다.
// 포트·대괄호·공백·제어 문자가 섞인 원시 SNI는 거부해 로그 속도 제한 우회와 맵 무한 증가를 막는다.
func (c *Credentials) canonicalSNI(raw string) (string, bool) {
	if raw == "" || strings.ContainsAny(raw, ":[] \t\r\n") {
		return "", false
	}
	lower := strings.TrimSuffix(strings.ToLower(raw), ".")
	if lower == "" {
		return "", false
	}
	ascii, err := idna.Lookup.ToASCII(lower)
	if err != nil || ascii == "" {
		return "", false
	}
	for _, n := range c.names {
		if n == ascii {
			return n, true
		}
	}
	return "", false
}

// PageTLS는 페이지 리스너(443)의 TLS 설정이다. acme는 TLS-ALPN-01 확인 응답도 같은 리스너에서 한다.
func (c *Credentials) PageTLS() *tls.Config {
	if c.mode == ACME {
		cfg := c.manager.TLSConfig()
		cfg.GetCertificate = c.getACME
		cfg.MinVersion = tls.VersionTLS12
		return cfg
	}
	return &tls.Config{GetCertificate: c.reloader.GetCertificate, NextProtos: []string{"h2", "http/1.1"}, MinVersion: tls.VersionTLS12}
}

// AdminTLS는 루프백이 아닌 관리 리스너의 TLS 설정이다. 이름 없는 접속(IP로 열기)이나 루프백 이름(SSH 포트 포워딩의 localhost)에는
// 공개 이름의 인증서를 낸다(브라우저는 이름 불일치 경고를 보이고, 운영자는 그 연결이 포트 포워딩임을 안다). 그 밖의 허용 안 된 이름은 거절한다.
func (c *Credentials) AdminTLS() *tls.Config {
	get := func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if name := strings.ToLower(hello.ServerName); name == "" || isLoopbackName(name) {
			substitute := *hello
			substitute.ServerName = c.primary
			hello = &substitute
		}
		return c.certificate(hello)
	}
	return &tls.Config{GetCertificate: get, NextProtos: []string{"h2", "http/1.1"}, MinVersion: tls.VersionTLS12}
}

func (c *Credentials) certificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	if c.mode == ACME {
		return c.getACME(hello)
	}
	return c.reloader.GetCertificate(hello)
}

// getACME는 autocert의 인증서 요청을 감싸 결과를 로그에 남긴다: 새 인증서를 쓰기 시작하면 한 줄, 실패하면 이유와 함께 한 줄.
func (c *Credentials) getACME(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	rawName := hello.ServerName
	if wantsToken(hello) {
		return c.manager.GetCertificate(hello) // CA의 TLS-ALPN-01 확인은 로그 없이 답한다(성공하면 아래에서 인증서 한 줄이 남는다).
	}
	if rawName == "" {
		c.logEvery("no-sni", time.Hour, "TLS connection refused: the client sent no server name (it connected by IP address?)", slog.LevelDebug)
		return nil, errors.New("missing server name")
	}
	name, ok := c.canonicalSNI(rawName)
	if !ok {
		// 열쇠를 이름마다 두면 무작위 이름을 보내는 스캐너가 연결 수만큼 줄을 남기고 열쇠 상한을 넘겨 제한까지 풀린다. 모든 낯선 이름을 한 열쇠로 묶는다.
		c.logEvery("policy", time.Minute, "TLS connection refused: the server name is not configured (one line a minute for all such names)", slog.LevelInfo, "name", clip(strings.ToLower(rawName)), "allowed", strings.Join(c.names, ","))
		return nil, fmt.Errorf("the name %q is not one this server was configured for", clip(strings.ToLower(rawName)))
	}
	normalizedHello := *hello
	normalizedHello.ServerName = name
	cert, err := c.manager.GetCertificate(&normalizedHello)
	if err != nil {
		c.logEvery("fail:"+name, time.Minute, "could not get a certificate from the ACME CA", slog.LevelWarn, "name", name, "error", err)
		return nil, err
	}
	c.noteCertificate(name, cert)
	return cert, nil
}

func wantsToken(hello *tls.ClientHelloInfo) bool {
	return len(hello.SupportedProtos) == 1 && hello.SupportedProtos[0] == acme.ALPNProto
}

func (c *Credentials) noteCertificate(name string, cert *tls.Certificate) {
	leaf := cert.Leaf
	if leaf == nil && len(cert.Certificate) > 0 {
		leaf, _ = x509.ParseCertificate(cert.Certificate[0])
	}
	if leaf == nil {
		return
	}
	serial := leaf.SerialNumber.Text(16)
	c.logMu.Lock()
	same := c.lastCert[name] == serial
	c.lastCert[name] = serial
	c.logMu.Unlock()
	if !same {
		slog.Info("serving a certificate", "name", name, "issuer", leaf.Issuer.CommonName, "serial", serial, "notAfter", leaf.NotAfter.UTC().Format(time.RFC3339))
	}
}

// logEvery는 같은 키의 로그를 every마다 한 번만 적는다(스캐너가 같은 실패를 쏟아도 로그가 넘치지 않게).
func (c *Credentials) logEvery(key string, every time.Duration, message string, level slog.Level, args ...any) {
	now := c.now()
	c.logMu.Lock()
	last, ok := c.lastLog[key]
	if ok && now.Sub(last) < every {
		c.logMu.Unlock()
		return
	}
	if len(c.lastLog) > 1024 { // 낯선 이름을 계속 보내는 쪽이 메모리를 키우지 못하게 한다.
		c.lastLog = map[string]time.Time{}
	}
	c.lastLog[key] = now
	c.logMu.Unlock()
	slog.Log(context.Background(), level, message, args...)
}

// HTTPHandler는 80번 리스너의 핸들러다. acme는 HTTP-01 확인 요청에 답하고, 나머지 요청과 files의 모든 요청은 redirect가 처리한다.
func (c *Credentials) HTTPHandler(redirect http.Handler) http.Handler {
	if c.mode == ACME {
		return c.manager.HTTPHandler(redirect)
	}
	return redirect
}

// Start는 백그라운드 일을 시작하고 ctx가 끝나면 멈춘다. 리스너를 연 뒤에 부른다.
//   - acme: 허용한 이름의 인증서를 미리 받는다. 첫 이용자가 발급을 기다리지 않고, 실패하면 시작 직후 로그에 이유가 보인다.
//   - files: 파일을 주기로 살펴 바뀌면 다시 읽는다.
func (c *Credentials) Start(ctx context.Context) {
	if c.mode == Files {
		go c.reloader.Run(ctx)
		return
	}
	go func() {
		for _, name := range c.names {
			if ctx.Err() != nil {
				return
			}
			hello := &tls.ClientHelloInfo{
				ServerName:        name,
				SupportedProtos:   []string{"h2", "http/1.1"},
				SignatureSchemes:  []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256},
				SupportedCurves:   []tls.CurveID{tls.CurveP256},
				CipherSuites:      []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256},
				SupportedVersions: []uint16{tls.VersionTLS13},
			}
			slog.Info("getting the certificate before the first visitor", "name", name)
			if _, err := c.getACME(hello); err != nil {
				slog.Warn("the certificate is not ready yet; visitors will wait for it or see an error until the CA validates the name (is port 80 or 443 reachable from the internet?)", "name", name)
			}
		}
	}()
}
