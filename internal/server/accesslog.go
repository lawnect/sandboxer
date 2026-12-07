package server

import (
	"bufio"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/lawnect/sandboxer/internal/clientaddr"
	"github.com/lawnect/sandboxer/internal/session"
)

// recorder는 상태 코드와 보낸 바이트를 세는 ResponseWriter다. WebSocket 업그레이드를 위해 Hijack을 전달한다.
type recorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (r *recorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += int64(n)
	return n, err
}

func (r *recorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("the response writer cannot be hijacked")
	}
	conn, rw, err := hijacker.Hijack()
	if err == nil {
		r.status = http.StatusSwitchingProtocols
	}
	return conn, rw, err
}

func (r *recorder) Flush() {
	if flusher, ok := r.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// accessLog는 요청마다 한 줄을 남긴다. ip는 [clientaddr.IP]가 정한 실제 접속 IP다(믿는 프록시 뒤면 프록시 주소가 아니고, 그 프록시 주소는 proxy에 따로 남는다).
// 경로와 질의는 세션 id·토큰을 가린 값이다.
// 본문·머리글·User-Agent·Referer는 남기지 않는다. 정적 파일의 성공 응답과 상태 확인은 디버그로 낮춘다.
func accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		rec := &recorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		level := slog.LevelInfo
		quiet := r.URL.Path == "/healthz" || strings.HasPrefix(r.URL.Path, "/assets/") || strings.HasPrefix(r.URL.Path, "/sdk/") || strings.HasPrefix(r.URL.Path, "/image/")
		if quiet && status < 400 {
			level = slog.LevelDebug
		}
		attrs := []any{"method", r.Method, "path", session.MaskPath(r.URL.EscapedPath()), "query", session.MaskQuery(r.URL.RawQuery),
			"status", status, "bytes", rec.bytes, "duration", time.Since(started).Round(time.Millisecond), "ip", clientaddr.IP(r)}
		// 믿는 프록시를 거쳤으면 그 프록시 주소를 따로 남긴다(ip는 프록시가 알린 클라이언트 주소다). 프록시 체인을 짚을 때 쓴다.
		if info, ok := clientaddr.Lookup(r); ok && info.Proxied && info.Peer != info.IP {
			attrs = append(attrs, "proxy", info.Peer)
		}
		slog.Log(r.Context(), level, "request", attrs...)
	})
}
