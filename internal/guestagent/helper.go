package guestagent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

// 보조 프로세스가 끝난 뒤 남은 파이프를 기다리는 시간.
const helperWaitDelay = 2 * time.Second

// tailBuffer는 보조 프로세스의 표준 오류 끝부분만 보관한다.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
}

const tailBytes = 8 << 10

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > tailBytes {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-tailBytes:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.buf))
}

// helperProc은 agent 또는 browser 자격으로 띄운 보조 프로세스다.
type helperProc struct {
	ctx    context.Context
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr *tailBuffer
}

// spawnHelper는 acct 자격으로 args를 실행한다. 데몬(root)은 이 프로세스에 자신의 환경을 넘기지 않는다.
// ctx가 끝나면 프로세스 그룹 전체를 끈다.
func (s *Server) spawnHelper(ctx context.Context, acct Account, env []string, dir string, args []string) (*helperProc, error) {
	cred, err := acct.credential()
	if err != nil {
		return nil, rpcErr(CodeInternal, "account unavailable: %v", err)
	}
	if len(args) == 0 || args[0] == "" {
		return nil, rpcErr(CodeInternal, "helper command is empty")
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Env = env
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Credential: cred}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = helperWaitDelay
	h := &helperProc{ctx: ctx, cmd: cmd, stderr: &tailBuffer{}}
	cmd.Stderr = h.stderr
	if h.stdin, err = cmd.StdinPipe(); err != nil {
		return nil, err
	}
	if h.stdout, err = cmd.StdoutPipe(); err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, execStartError(args[0], err)
	}
	return h, nil
}

// wait는 프로세스가 끝나길 기다리고, 실패했으면 이유가 담긴 오류를 돌려준다.
// 표준 출력은 이 호출 전에 끝까지 읽어야 한다.
func (h *helperProc) wait() error {
	err := h.cmd.Wait()
	if err == nil {
		return nil
	}
	if h.ctx != nil && h.ctx.Err() != nil {
		return asRPCError(context.Cause(h.ctx))
	}
	return h.failure(err)
}

// failure는 보조 프로세스의 표준 오류 마지막 JSON 줄을 오류로 바꾼다. 없으면 표준 오류 글을 싣는다.
func (h *helperProc) failure(waitErr error) error {
	text := h.stderr.String()
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		var e RPCError
		if json.Unmarshal([]byte(lines[i]), &e) == nil && e.Code != "" {
			return &e
		}
	}
	var exit *exec.ExitError
	if errors.As(waitErr, &exit) {
		if text == "" {
			text = exit.ProcessState.String()
		}
		return rpcErr(CodeIO, "%s", text)
	}
	return rpcErr(CodeIO, "%v", waitErr)
}

// readLine은 r에서 개행까지 읽어 돌려준다. 한 줄이 limit을 넘으면 끝까지 읽지 않고 바로 거절한다.
func readLine(r *bufio.Reader, limit int) ([]byte, error) {
	var out []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(out)+len(chunk) > limit+1 {
			return nil, rpcErr(CodeTooLarge, "helper output line is larger than %d bytes", limit)
		}
		out = append(out, chunk...)
		if err == nil {
			line := bytes.TrimRight(out, "\n")
			if len(line) > limit {
				return nil, rpcErr(CodeTooLarge, "helper output line is larger than %d bytes", limit)
			}
			return line, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) && len(out) > 0 {
			line := bytes.TrimRight(out, "\n")
			if len(line) > limit {
				return nil, rpcErr(CodeTooLarge, "helper output line is larger than %d bytes", limit)
			}
			return line, nil
		}
		return nil, err
	}
}
