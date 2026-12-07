package tlsmode

import (
	"context"
	"log"
	"log/slog"
	"strings"
)

// ErrorLog는 net/http가 직접 적는 오류(TLS 핸드셰이크 실패, 프로토콜 위반 등)를 slog로 보내는 로거다.
// 스캐너와 끊긴 연결이 흔한 핸드셰이크 오류는 디버그로 낮춘다. 인증서를 못 받은 이유는 [Credentials]가 따로 경고로 남긴다.
func ErrorLog() *log.Logger { return log.New(errorWriter{}, "", 0) }

type errorWriter struct{}

func (errorWriter) Write(p []byte) (int, error) {
	message := strings.TrimSpace(string(p))
	level := slog.LevelWarn
	if strings.Contains(message, "TLS handshake error") {
		level = slog.LevelDebug
	}
	slog.Log(context.Background(), level, "http server error", "message", message)
	return len(p), nil
}
