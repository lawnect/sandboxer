package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/lawnect/sandboxer/internal/admin"
	"github.com/lawnect/sandboxer/internal/egress"
	"github.com/lawnect/sandboxer/internal/server"
	"github.com/lawnect/sandboxer/internal/session"
	"github.com/lawnect/sandboxer/internal/tlsmode"
	"github.com/lawnect/sandboxer/web"
)

const serveUsage = `usage: sandboxer serve --data-dir <directory> --public-url <https://host> [options]

Production mode. The sandbox page opens Wisp and guest DNS only for a proxy session, which a
host opens with a JWT it signed. --tls picks who ends TLS (see docs/OPERATIONS.md):

  --tls=proxy     (default) a reverse proxy in front ends TLS; this server speaks plain HTTP
  --tls=acme      this server gets its own certificate from Let's Encrypt (or another ACME CA)
  --tls=files     this server uses a certificate and key file, for example from a private CA

  --data-dir      SQLite data and secrets (required); acme keeps its certificates in <data-dir>/acme
  --public-url    the address users see, for example https://sandbox.example.com (required)
  --proxy-id      the audience (aud) host JWTs must name (default: the public host name)
  --image-dir     image directory (default <data-dir>/image)
  --admin-listen  admin console address (default 127.0.0.1:8081); with --tls=acme|files an
                  address that is not loopback speaks TLS with the same certificate
  --admin-host    extra Host name the admin console accepts (comma separated); acme also
                  gets a certificate for these names
  --web-dir       override the built page directory
  --builder       "docker" lets the console build images (needs docker and go in PATH)
  --builder-dir   source checkout that holds image/ and cmd/ (default .)

with --tls=proxy:
  --listen           sandbox page address behind the reverse proxy (default 127.0.0.1:8080)
  --trusted-proxies  addresses (CIDR, comma separated) whose X-Forwarded-For and
                     X-Forwarded-Proto are believed (default: loopback only)

with --tls=acme or --tls=files:
  --https-listen  HTTPS address (default :443)
  --http-listen   plain HTTP address: ACME HTTP-01 answers, everything else is redirected
                  to https with 308 (default :80; empty turns it off)

with --tls=acme:
  --acme-email      contact address for the CA (optional)
  --acme-directory  ACME directory URL (default Let's Encrypt production)
  --acme-ca-file    PEM file with the CA that signs the ACME directory's certificate (private CAs)

with --tls=files:
  --tls-cert      certificate chain file (PEM)
  --tls-key       private key file (PEM); both are read again when their content changes`

func serveCommand(args []string) {
	flags := flag.NewFlagSet("serve", flag.ExitOnError)
	flags.Usage = func() { fmt.Fprintln(os.Stderr, serveUsage) }
	dataDir := flags.String("data-dir", "", "data directory")
	publicURL := flags.String("public-url", "", "public address")
	proxyID := flags.String("proxy-id", "", "audience of host JWTs")
	listen := flags.String("listen", "127.0.0.1:8080", "sandbox page address")
	imageDir := flags.String("image-dir", "", "image directory")
	adminListen := flags.String("admin-listen", "127.0.0.1:8081", "admin console address")
	adminHost := flags.String("admin-host", "", "extra Host names the admin console accepts")
	webDir := flags.String("web-dir", "", "override the built page directory")
	builder := flags.String("builder", "", "image builder (docker)")
	builderDir := flags.String("builder-dir", ".", "source checkout with image/ and cmd/")
	mode := flags.String("tls", "proxy", "who ends TLS: proxy, acme or files")
	trustedProxies := flags.String("trusted-proxies", "", "addresses whose X-Forwarded-* headers are believed")
	httpsListen := flags.String("https-listen", ":443", "HTTPS address (acme, files)")
	httpListen := flags.String("http-listen", ":80", "plain HTTP address for ACME and the https redirect (acme, files)")
	acmeEmail := flags.String("acme-email", "", "ACME contact address")
	acmeDirectory := flags.String("acme-directory", "", "ACME directory URL")
	acmeCAFile := flags.String("acme-ca-file", "", "CA file for the ACME directory's certificate")
	tlsCert := flags.String("tls-cert", "", "certificate chain file")
	tlsKey := flags.String("tls-key", "", "private key file")
	flags.Parse(args)
	if *dataDir == "" || *publicURL == "" {
		fmt.Fprintln(os.Stderr, serveUsage)
		os.Exit(2)
	}
	explicit := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	tlsMode, err := tlsmode.ParseMode(*mode)
	if err == nil {
		err = checkTLSFlags(tlsMode, explicit)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "sandboxer serve:", err)
		os.Exit(2)
	}
	if *imageDir == "" {
		*imageDir = filepath.Join(*dataDir, "image")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err = runServe(ctx, serveConfig{
		dataDir: *dataDir, publicURL: *publicURL, proxyID: *proxyID, listen: *listen, imageDir: *imageDir,
		adminListen: *adminListen, adminHost: *adminHost, webDir: *webDir, builder: *builder, builderDir: *builderDir,
		tls: tlsSettings{
			mode: tlsMode, trustedProxies: *trustedProxies, httpsListen: *httpsListen, httpListen: *httpListen,
			acmeEmail: *acmeEmail, acmeDirectory: *acmeDirectory, acmeCAFile: *acmeCAFile, certFile: *tlsCert, keyFile: *tlsKey,
		},
	})
	if err != nil {
		slog.Error("sandboxer stopped", "error", err)
		os.Exit(1)
	}
}

type serveConfig struct {
	dataDir, publicURL, proxyID, listen, imageDir       string
	adminListen, adminHost, webDir, builder, builderDir string
	tls                                                 tlsSettings
}

func runServe(ctx context.Context, c serveConfig) error {
	// 설정 오류(믿는 프록시 목록, 인증서 파일, 방식과 맞지 않는 주소)는 아무것도 열기 전에 거절한다.
	e, err := newEdge(c)
	if err != nil {
		return err
	}
	id := c.proxyID
	if id == "" {
		derived, err := server.ProxyIDFor(c.publicURL)
		if err != nil {
			return err
		}
		id = derived
	}
	assets := web.Assets(c.imageDir)
	if c.webDir != "" {
		assets = os.DirFS(c.webDir)
	}
	if _, err := fs.Stat(assets, "admin/index.html"); err != nil {
		return fmt.Errorf("the admin page is not built (run npm run build in web/): %w", err)
	}
	holder := egress.NewHolder(nil)
	envSSO, ssoWarnings := admin.SSOFromEnv(os.Getenv)
	for _, w := range ssoWarnings {
		slog.Warn(w)
	}
	console, err := admin.New(ctx, admin.Config{
		Listen: c.adminListen, DataDir: c.dataDir, ImageDir: c.imageDir, Assets: assets, Egress: holder, AllowedHosts: splitAdminHosts(c.adminHost),
		Builder: admin.BuilderConfig{Mode: c.builder, RepoDir: c.builderDir}, Store: admin.Options{EnvSSO: envSSO}, Trust: e.trust, TLS: e.adminTLS,
	})
	if err != nil {
		return err
	}
	sessions, err := session.NewManager(session.Config{ProxyID: id, Directory: server.Directory{Store: console.Store()}})
	if err != nil {
		console.Close()
		return err
	}
	defer sessions.Close()
	server.WatchHosts(console.Store(), sessions)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	failures := make(chan error, 4)
	go func() { failures <- console.Serve(ctx) }()
	count := 1
	// 시작 중 실패하면 이미 띄운 리스너를 모두 닫고 첫 오류를 돌려준다.
	abort := func(err error) error {
		cancel()
		for range count {
			<-failures
		}
		return err
	}
	e.warnAboutTrust(c)
	var page *server.Server
	if _, err := server.LoadImage(c.imageDir); err != nil {
		// 이미지가 아직 없으면 샌드박스 페이지는 열 수 없다. 콘솔에서 이미지를 만든 뒤 다시 시작한다.
		slog.Warn("no usable image found, so only the admin console is running; add an image, then restart", "imageDir", c.imageDir, "reason", err)
	} else {
		page, err = server.New(server.Options{
			PublicURL: c.publicURL, ImageDir: c.imageDir, Assets: assets, Egress: holder, Sessions: sessions, Hosts: console.Store(),
			Trust: e.trust, DirectTLS: e.mode.Direct(),
		})
		if err != nil {
			return abort(err)
		}
	}
	switch {
	case e.mode.Direct():
		// 80번 리스너는 이미지가 없어도 연다: ACME HTTP-01 확인에 답해야 인증서가 나오고, 나머지는 https로 보낸다.
		if e.httpListen != "" {
			ln, err := net.Listen("tcp", e.httpListen)
			if err != nil {
				return abort(fmt.Errorf("http listener: %w", listenHint(err)))
			}
			count++
			label := "http (redirect)"
			if e.mode == tlsmode.ACME {
				label = "http (redirect and ACME)"
			}
			go func() {
				err := tlsmode.Serve(ctx, label, ln, e.creds.HTTPHandler(e.redirect))
				if err != nil {
					err = fmt.Errorf("http listener: %w", err)
				}
				failures <- err
			}()
		}
		if page != nil {
			ln, err := net.Listen("tcp", e.httpsListen)
			if err != nil {
				return abort(fmt.Errorf("https listener: %w", listenHint(err)))
			}
			count++
			go func() {
				err := page.ServeTLS(ctx, ln, e.creds.PageTLS())
				if err != nil {
					err = fmt.Errorf("sandbox page: %w", err)
				}
				failures <- err
			}()
		}
		e.creds.Start(ctx)
	case page != nil:
		ln, err := net.Listen("tcp", c.listen)
		if err != nil {
			return abort(err)
		}
		warnIfExposed(c.listen, c.publicURL)
		count++
		go func() {
			err := page.Serve(ctx, ln)
			if err != nil {
				err = fmt.Errorf("sandbox page: %w", err)
			}
			failures <- err
		}()
	}
	slog.Info("serving", "publicURL", c.publicURL, "proxyID", id, "tls", string(e.mode))
	var first error
	for range count {
		err := <-failures
		if first == nil {
			first = err
		}
		cancel()
	}
	return first
}

// warnIfExposed는 평문 HTTP 리스너가 루프백이 아닌 주소에 열릴 때(컨테이너 안 등) 앞단 프록시가 필요함을 알린다.
func warnIfExposed(listen, publicURL string) {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && !ip.IsLoopback()) {
		slog.Warn("the sandbox page speaks plain HTTP on a non-loopback address; only the reverse proxy in front of it may reach this port", "listen", listen)
	}
	if u, err := url.Parse(publicURL); err == nil && u.Scheme == "http" {
		slog.Warn("the public URL is plain http; browsers need https for the sandbox page (cross-origin isolation) except on localhost", "publicURL", publicURL)
	}
}

// healthcheckCommand는 컨테이너 상태 확인용이다. 이미지에 curl이 없어 서버 바이너리가 직접 /healthz를 부른다.
func healthcheckCommand(args []string) {
	flags := flag.NewFlagSet("healthcheck", flag.ExitOnError)
	target := flags.String("url", "http://127.0.0.1:8080/healthz", "address to check")
	flags.Parse(args)
	client := &http.Client{Timeout: 4 * time.Second}
	response, err := client.Get(*target)
	if err != nil {
		fmt.Fprintln(os.Stderr, "unhealthy:", err)
		os.Exit(1)
	}
	defer response.Body.Close()
	io.Copy(io.Discard, io.LimitReader(response.Body, 1<<10))
	if response.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "unhealthy: status", response.StatusCode)
		os.Exit(1)
	}
}
