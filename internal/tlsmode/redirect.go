package tlsmode

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"
)

// Redirect는 80번 리스너에서 https로 영구 이동(308)시키는 핸들러다.
//
// ## 불변식
//   - `/healthz`만 이동하지 않고 200으로 답한다(상태 확인용).
//   - 이동할 주소는 설정에서 온다. 요청의 Host는 어느 설정 항목을 고를 때만 쓰고 그대로 되돌리지 않는다(열린 리다이렉트 금지).
//   - 요청의 경로와 질의는 그대로 붙이되 항상 "/"로 시작하는 경로만 붙인다(`//evil.example` 같은 요청 줄로 다른 사이트를 가리킬 수 없다).
//   - 308은 메서드와 본문을 바꾸지 않는다. 평문으로 이미 간 요청은 되돌릴 수 없으므로, 응답은 다음 요청부터 https를 쓰게 하는 데 목적이 있다.
type Redirect struct {
	// Origins는 허용한 호스트 이름(소문자, 포트 없음) → https 출처(`https://host:port`, 끝 슬래시 없음)다.
	Origins map[string]string
	// Default는 Origins에 없는 Host(이름 없는 접속, 낯선 이름)에 쓰는 출처다.
	Default string
}

func (d Redirect) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" {
		// 컨테이너 상태 확인(`sandboxer healthcheck`)이 이 리스너에 닿는다. 페이지 서버의 /healthz와 같은 답이다.
		w.Header().Set("Cache-Control", "no-store")
		fmt.Fprintln(w, "ok")
		return
	}
	origin := d.Default
	if name, err := normalizeName(r.Host); err == nil {
		if o, ok := d.Origins[name]; ok {
			origin = o
		}
	}
	path := r.URL.EscapedPath()
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	target := origin + path
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, target, http.StatusPermanentRedirect)
}

// Serve는 ln에서 handler로 받는다. ctx가 끝나면 잠시 기다린 뒤 닫고 nil을 돌려준다.
// 80번 리스너처럼 평문이나 TLS 리스너 모두에 쓴다(TLS면 호출하는 쪽이 ln을 tls.NewListener로 감싼다).
func Serve(ctx context.Context, name string, ln net.Listener, handler http.Handler) error {
	server := &http.Server{
		Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second,
		IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10, ErrorLog: ErrorLog(),
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if server.Shutdown(shutdown) != nil {
				server.Close()
			}
		case <-done:
		}
	}()
	slog.Info("listening", "listener", name, "address", ln.Addr().String())
	if err := server.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
