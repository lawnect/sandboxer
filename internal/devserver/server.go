package devserver

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lawnect/sandboxer/internal/egress"
	"github.com/lawnect/sandboxer/internal/hostinfo"
	"github.com/lawnect/sandboxer/internal/proxy"
	"github.com/lawnect/sandboxer/internal/server"
	"github.com/lawnect/sandboxer/web"
)

const policy = "default-src 'none'; script-src 'self' 'wasm-unsafe-eval'; style-src 'self'; worker-src 'self'; connect-src 'self' ws://HOST EXTRA; img-src 'self'; font-src 'self'; base-uri 'none'; object-src 'none'; frame-ancestors 'none'; require-trusted-types-for 'script'; trusted-types sandboxer-workers svelte-trusted-html sandboxer-chunk-cache"

// Options는 개발 서버의 설정이다. Egress가 없으면 기본 정책을 쓴다.
type Options struct {
	Listen   string
	ImageDir string
	WebDir   string
	Egress   *egress.Holder
	// Hosts는 관리 콘솔의 호스트 설정이다. 있으면 페이지가 `#host=`로 시작해 그 호스트에 붙을 수 있다. 없으면 호스트 시작은 열리지 않는다.
	Hosts hostinfo.Lookup
}

// Serve는 ctx가 끝날 때까지 샌드박스 페이지 리스너를 연다. ctx가 끝나면 정상 종료로 nil을 돌려준다.
func Serve(ctx context.Context, o Options) error {
	listen, dir, webDir, holder := o.Listen, o.ImageDir, o.WebDir, o.Egress
	if holder == nil {
		holder = egress.NewHolder(nil)
	}
	host, _, err := net.SplitHostPort(listen)
	if err != nil || host != "127.0.0.1" {
		return errors.New("development only: listen on 127.0.0.1")
	}
	image, err := server.LoadImage(dir)
	if err != nil {
		return err
	}
	assets := web.Assets(dir)
	if webDir != "" {
		assets = os.DirFS(webDir)
	}
	if _, err := fs.Stat(assets, "index.html"); err != nil {
		return fmt.Errorf("build the page with npm run build: %w", err)
	}
	own, err := proxy.NewOwnAddrs()
	if err != nil {
		return err
	}
	connector := &proxy.Connector{Own: own}
	guestDNS := &proxy.DNS{Connector: connector, Egress: holder}
	guestWisp := &proxy.Wisp{Connector: connector, Egress: holder}
	sources := &hostinfo.ConnectSources{Lookup: o.Hosts}
	// 개발 서버는 프록시 세션 없이 Wisp를 연다. 페이지가 POST /sessions를 부르지 않게 proxySessions를 끈다.
	hostPublic := hostinfo.Handler{Lookup: o.Hosts}
	ln, err := net.Listen("tcp4", listen)
	if err != nil {
		return err
	}
	defer ln.Close()
	address := ln.Addr().String()
	serve := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Embedder-Policy", "require-corp")
		h.Set("Content-Security-Policy", strings.Replace(strings.ReplaceAll(policy, "HOST", address), " EXTRA;", sources.Extra(r.Context())+";", 1))
		h.Set("X-Content-Type-Options", "nosniff")
		if r.Host != address {
			http.Error(w, "invalid host", 403)
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			http.Error(w, "method not allowed", 405)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/hosts/") {
			hostPublic.ServeHTTP(w, r)
			return
		}
		switch r.URL.Path {
		case "/dns":
			guestDNS.ServeHTTP(w, r)
			return
		case "/wisp/":
			guestWisp.Serve(w, r, nil)
			return
		case "/image/" + image, "/image/chunks.json", "/image/manifest.json":
			// 서비스 워커의 조각 캐시가 받은 양을 서버 쪽에서 셀 수 있게 이미지 요청마다 한 줄 남긴다.
			// 브라우저 HTTP 캐시는 쓰지 않는다. 재방문 때 받는 양은 조각 캐시만으로 줄어야 한다.
			w.Header().Set("Cache-Control", "no-store")
			counted := &countingWriter{ResponseWriter: w, status: 200}
			http.ServeFile(counted, r, filepath.Join(dir, filepath.Base(r.URL.Path)))
			log.Printf("image-request path=%s range=%q status=%d bytes=%d", r.URL.Path, r.Header.Get("Range"), counted.status, counted.bytes)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" || name == "ko" || name == "ko/" {
			name = "index.html"
		}
		if !fs.ValidPath(name) {
			http.NotFound(w, r)
			return
		}
		st, err := fs.Stat(assets, name)
		if err != nil || !st.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		http.ServeFileFS(w, r, assets, name)
	})
	fmt.Println("development only: http://" + address)
	httpServer := &http.Server{Handler: serve, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 90 * time.Second}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if httpServer.Shutdown(shutdown) != nil {
				httpServer.Close()
			}
		case <-done:
		}
	}()
	if err := httpServer.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// countingWriter는 응답 상태와 본문 바이트 수를 센다.
type countingWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *countingWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *countingWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}
