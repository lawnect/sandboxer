package main

import (
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strings"

	"github.com/lawnect/sandboxer/internal/clientaddr"
	"github.com/lawnect/sandboxer/internal/server"
	"github.com/lawnect/sandboxer/internal/tlsmode"
)

// tlsSettings는 `--tls`와 그에 딸린 플래그 값이다.
type tlsSettings struct {
	mode                                 tlsmode.Mode
	trustedProxies                       string
	httpsListen, httpListen              string
	acmeEmail, acmeDirectory, acmeCAFile string
	certFile, keyFile                    string
}

// modeFlags는 방식마다 쓸 수 있는 방식 전용 플래그다. 다른 방식에서 주면 조용히 무시하지 않고 거절한다(오타·잘못 붙인 설정을 알아채게).
var modeFlags = map[tlsmode.Mode]map[string]bool{
	tlsmode.Proxy: {"listen": true, "trusted-proxies": true},
	tlsmode.ACME:  {"https-listen": true, "http-listen": true, "acme-email": true, "acme-directory": true, "acme-ca-file": true},
	tlsmode.Files: {"https-listen": true, "http-listen": true, "tls-cert": true, "tls-key": true},
}

// checkTLSFlags는 명령줄에서 직접 준 플래그가 고른 방식에 맞는지 본다.
func checkTLSFlags(mode tlsmode.Mode, explicit map[string]bool) error {
	var wrong []string
	for _, owner := range []tlsmode.Mode{tlsmode.Proxy, tlsmode.ACME, tlsmode.Files} {
		if owner == mode {
			continue
		}
		for name := range modeFlags[owner] {
			if explicit[name] && !modeFlags[mode][name] {
				wrong = append(wrong, "--"+name)
			}
		}
	}
	sort.Strings(wrong)
	if len(wrong) > 0 {
		return fmt.Errorf("%s does not apply to --tls=%s (see --help for the flags of each method)", strings.Join(wrong, ", "), mode)
	}
	return nil
}

// edge는 접속 IP 판정과 TLS 설정의 묶음이다. 서버를 열기 전에 만들어 잘못된 설정을 먼저 거절한다.
type edge struct {
	mode  tlsmode.Mode
	trust *clientaddr.Trust
	// creds는 acme·files일 때만 있다.
	creds *tlsmode.Credentials
	// adminTLS는 acme·files이고 관리 리스너가 루프백이 아닐 때만 있다.
	adminTLS *tls.Config
	// redirect는 80번 리스너의 https 이동 핸들러다(acme·files).
	redirect                http.Handler
	httpsListen, httpListen string
}

func isLoopbackListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

func splitAdminHosts(list string) []string {
	var hosts []string
	for _, name := range strings.Split(list, ",") {
		if name = strings.TrimSpace(name); name != "" {
			hosts = append(hosts, name)
		}
	}
	return hosts
}

// newEdge는 설정을 읽어 접속 IP 규칙과 인증서 공급원을 만든다.
func newEdge(c serveConfig) (*edge, error) {
	e := &edge{mode: c.tls.mode, httpsListen: c.tls.httpsListen, httpListen: c.tls.httpListen}
	if !e.mode.Direct() {
		if strings.TrimSpace(c.tls.trustedProxies) == "" {
			e.trust = clientaddr.Loopback()
		} else {
			trust, err := clientaddr.Parse(c.tls.trustedProxies)
			if err != nil {
				return nil, fmt.Errorf("--trusted-proxies: %w", err)
			}
			e.trust = trust
		}
		return e, nil
	}
	// 서버가 TLS를 직접 끝내면 모든 상대가 곧 사용자다. 어떤 머리글도 믿지 않는다(믿으면 누구나 접속 주소를 위조한다).
	e.trust = clientaddr.None()
	if _, err := server.ProxyIDFor(c.publicURL); err != nil {
		return nil, err
	}
	u, err := url.Parse(c.publicURL)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "https" {
		return nil, fmt.Errorf("--tls=%s serves https, so --public-url must start with https:// (got %q)", e.mode, c.publicURL)
	}
	adminHosts := splitAdminHosts(c.adminHost)
	creds, err := tlsmode.New(tlsmode.Config{
		Mode: e.mode, PublicHost: u.Hostname(), AdminHosts: adminHosts, DataDir: c.dataDir,
		ACMEEmail: c.tls.acmeEmail, ACMEDirectory: c.tls.acmeDirectory, ACMECAFile: c.tls.acmeCAFile,
		CertFile: c.tls.certFile, KeyFile: c.tls.keyFile,
	})
	if err != nil {
		return nil, err
	}
	e.creds = creds
	adminTLS := !isLoopbackListen(c.adminListen)
	if adminTLS {
		e.adminTLS = creds.AdminTLS()
	}

	// 80번 리스너가 보낼 곳: 공개 이름은 공개 주소로, 관리 이름은 관리 리스너 포트의 https로, 낯선 이름은 공개 주소로.
	public := "https://" + strings.ToLower(u.Host)
	origins := map[string]string{strings.ToLower(u.Hostname()): public}
	if adminTLS {
		_, port, _ := net.SplitHostPort(c.adminListen)
		for _, name := range creds.Names() {
			if _, ok := origins[name]; !ok {
				origins[name] = "https://" + net.JoinHostPort(name, port)
				if port == "443" {
					origins[name] = "https://" + name
				}
			}
		}
	}
	e.redirect = tlsmode.Redirect{Origins: origins, Default: public}
	return e, nil
}

// warnAboutTrust는 믿는 프록시 설정에서 운영자가 놓치기 쉬운 것을 시작할 때 알린다.
func (e *edge) warnAboutTrust(c serveConfig) {
	if e.mode.Direct() {
		return
	}
	slog.Info("TLS is ended by the reverse proxy in front of this server; only these addresses may tell the real client address and scheme", "trustedProxies", e.trust.String())
	if e.trust.TrustsEverything() {
		slog.Warn("--trusted-proxies covers every address, so anyone who can reach the page port can forge the client address; list only your proxy's address")
	} else if e.trust.Broad() {
		slog.Warn("--trusted-proxies covers a wide range; if users' own devices are inside it they can forge the client address, so list only your proxies' addresses", "trustedProxies", e.trust.String())
	}
	if !isLoopbackListen(c.listen) && e.trust.IsLoopbackOnly() {
		slog.Warn("the page listens on a non-loopback address but only loopback proxies are trusted, so a reverse proxy at another address will not be believed and every request will look like it comes from that proxy; pass --trusted-proxies with the proxy's address", "listen", c.listen)
	}
}

// listenHint는 낮은 포트(80·443)를 못 여는 흔한 이유를 오류에 붙인다.
func listenHint(err error) error {
	var opErr *net.OpError
	if errors.As(err, &opErr) && strings.Contains(strings.ToLower(opErr.Error()), "permission denied") {
		return fmt.Errorf("%w (ports below 1024 need CAP_NET_BIND_SERVICE (systemd AmbientCapabilities), a lowered net.ipv4.ip_unprivileged_port_start, or a higher port behind a port mapping; see docs/OPERATIONS.md)", err)
	}
	return err
}
