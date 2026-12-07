package guestagent

import (
	"fmt"
	"io"
	"sync"
	"time"
)

// Logger는 게스트 로그에 한 줄씩 남긴다. 모든 줄은 표준 오류(페이지가 읽어 콘솔에 요약한다)와
// 로그 파일에 같이 간다. 호스트가 부른 일의 실패는 항상 이유와 함께 남긴다.
type Logger struct {
	mu    sync.Mutex
	sinks []io.Writer
	now   func() time.Time
}

// NewLogger는 sink마다 같은 줄을 쓰는 로거를 만든다. nil sink는 건너뛴다.
func NewLogger(sinks ...io.Writer) *Logger {
	l := &Logger{now: time.Now}
	for _, s := range sinks {
		if s != nil {
			l.sinks = append(l.sinks, s)
		}
	}
	return l
}

func (l *Logger) logf(level, format string, args ...any) {
	line := fmt.Sprintf("%s %-5s %s\n", l.now().UTC().Format("2006-01-02T15:04:05.000Z"), level, fmt.Sprintf(format, args...))
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.sinks {
		_, _ = io.WriteString(s, line)
	}
}

func (l *Logger) Infof(format string, args ...any)  { l.logf("INFO", format, args...) }
func (l *Logger) Warnf(format string, args ...any)  { l.logf("WARN", format, args...) }
func (l *Logger) Errorf(format string, args ...any) { l.logf("ERROR", format, args...) }
