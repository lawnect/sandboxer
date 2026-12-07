package guestagent

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// 명령이 끝난 뒤 출력 파이프가 비워지길 기다리는 시간. 배경 프로세스가 파이프를 쥐고 있어도 결과는 늦지 않는다.
const outputDrainGrace = 300 * time.Millisecond

// 명령에 줄 기본 환경. 데몬(root)의 환경은 하나도 넘기지 않는다.
const defaultPath = "/opt/guest-python/bin:/usr/local/bin:/usr/bin:/bin"

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

const (
	maxEnvEntries = 128
	maxEnvBytes   = 64 << 10
	maxArgBytes   = 256 << 10
)

// execState는 실행 중인 명령의 표다. 동시 실행 상한과 종료 때 정리에 쓴다.
type execState struct {
	mu      sync.Mutex
	running map[int64]*execProc
}

type execProc struct {
	id     int64
	mu     sync.Mutex
	pid    int
	exited bool
	killed atomic.Bool
}

func (p *execProc) setPID(pid int) {
	p.mu.Lock()
	p.pid = pid
	p.mu.Unlock()
}

func (p *execProc) markExited() {
	p.mu.Lock()
	p.exited = true
	p.mu.Unlock()
}

// signal은 프로세스가 아직 수거되지 않았을 때만 프로세스 그룹에 신호를 보낸다(PID 재사용 방지).
func (p *execProc) signal(sig syscall.Signal) (int, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.exited || p.pid <= 0 {
		return 0, false
	}
	p.killed.Store(true)
	if err := syscall.Kill(-p.pid, sig); err != nil {
		return p.pid, false
	}
	return p.pid, true
}

func newExecState() *execState { return &execState{running: map[int64]*execProc{}} }

// add는 상한 안이면 자리를 잡는다. 자리가 없으면 false다.
func (e *execState) add(p *execProc, limit int) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.running) >= limit {
		return false
	}
	e.running[p.id] = p
	return true
}

func (e *execState) remove(id int64) {
	e.mu.Lock()
	delete(e.running, id)
	e.mu.Unlock()
}

func (e *execState) get(id int64) *execProc {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.running[id]
}

// killAll은 데몬이 끝날 때 남은 명령의 프로세스 그룹을 모두 끈다.
func (e *execState) killAll(log *Logger) {
	e.mu.Lock()
	procs := make([]*execProc, 0, len(e.running))
	for _, p := range e.running {
		procs = append(procs, p)
	}
	e.mu.Unlock()
	for _, p := range procs {
		if pid, ok := p.signal(syscall.SIGKILL); ok {
			log.Infof("shutdown: killing command %d (pid %d)", p.id, pid)
		}
	}
}

type execArgs struct {
	Argv           []string          `json:"argv"`
	Shell          *string           `json:"shell"`
	Cwd            string            `json:"cwd"`
	Env            map[string]string `json:"env"`
	Input          *string           `json:"input"`
	InputBase64    *string           `json:"inputBase64"`
	Stdin          string            `json:"stdin"`
	TimeoutSeconds float64           `json:"timeoutSeconds"`
	MaxOutputBytes int64             `json:"maxOutputBytes"`
}

type execResult struct {
	PID         int     `json:"pid"`
	ExitCode    *int    `json:"exitCode"`
	Signal      *string `json:"signal"`
	TimedOut    bool    `json:"timedOut"`
	Truncated   bool    `json:"truncated"`
	Killed      bool    `json:"killed"`
	DurationMs  int64   `json:"durationMs"`
	StdoutBytes int64   `json:"stdoutBytes"`
	StderrBytes int64   `json:"stderrBytes"`
}

// signalNames는 결과에 쓰는 신호 이름이다("KILL"처럼 SIG 접두어 없이).
var signalNames = map[syscall.Signal]string{
	syscall.SIGHUP: "HUP", syscall.SIGINT: "INT", syscall.SIGQUIT: "QUIT", syscall.SIGILL: "ILL",
	syscall.SIGTRAP: "TRAP", syscall.SIGABRT: "ABRT", syscall.SIGBUS: "BUS", syscall.SIGFPE: "FPE",
	syscall.SIGKILL: "KILL", syscall.SIGUSR1: "USR1", syscall.SIGSEGV: "SEGV", syscall.SIGUSR2: "USR2",
	syscall.SIGPIPE: "PIPE", syscall.SIGALRM: "ALRM", syscall.SIGTERM: "TERM",
}

func signalName(sig syscall.Signal) string {
	if n, ok := signalNames[sig]; ok {
		return n
	}
	return fmt.Sprintf("SIG%d", int(sig))
}

// commandEnv는 명령에 줄 환경 변수를 만든다. 깨끗한 기본값 위에 요청의 값을 얹는다.
func commandEnv(acct Account, extra map[string]string) ([]string, error) {
	if len(extra) > maxEnvEntries {
		return nil, rpcErr(CodeBadRequest, "too many environment variables (limit %d)", maxEnvEntries)
	}
	env := map[string]string{
		"PATH": defaultPath, "HOME": acct.Home, "USER": acct.Name, "LOGNAME": acct.Name,
		"SHELL": "/bin/sh", "LANG": "C.UTF-8", "TERM": "dumb",
	}
	size := 0
	for k, v := range extra {
		if !envName.MatchString(k) {
			return nil, rpcErr(CodeBadRequest, "invalid environment variable name %q", k)
		}
		if strings.ContainsRune(v, 0) {
			return nil, rpcErr(CodeBadRequest, "environment variable %q contains a NUL byte", k)
		}
		size += len(k) + len(v) + 2
		env[k] = v
	}
	if size > maxEnvBytes {
		return nil, rpcErr(CodeBadRequest, "environment is larger than %d bytes", maxEnvBytes)
	}
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	return out, nil
}

// lookPath는 execvp처럼 명령 이름을 명령의 PATH에서 찾는다(데몬의 PATH가 아니다).
// 상대 경로 항목은 명령의 작업 디렉터리(cwd) 기준으로 풀고, 비특권 계정 실행 권한을 확인한다.
func lookPath(name, pathVar, cwd string, acct Account) (string, error) {
	if strings.ContainsRune(name, '/') {
		return name, nil
	}
	for _, dir := range filepath.SplitList(pathVar) {
		if dir == "" {
			dir = "."
		}
		if !filepath.IsAbs(dir) && cwd != "" {
			dir = filepath.Join(cwd, dir)
		}
		candidate := filepath.Join(dir, name)
		info, err := os.Stat(candidate)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if canExecute(info, acct) {
			return candidate, nil
		}
	}
	return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
}

func canExecute(info os.FileInfo, acct Account) bool {
	perm := info.Mode().Perm()
	if acct.Inherit {
		return perm&0o111 != 0
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return perm&0o001 != 0
	}
	switch {
	case int(st.Uid) == acct.UID:
		return perm&0o100 != 0
	case int(st.Gid) == acct.GID:
		return perm&0o010 != 0
	default:
		return perm&0o001 != 0
	}
}

func envValue(env []string, key string) string {
	for _, kv := range env {
		if strings.HasPrefix(kv, key+"=") {
			return kv[len(key)+1:]
		}
	}
	return ""
}

// resolveCwd는 작업 디렉터리를 정한다. 비어 있으면 계정의 홈, 상대 경로는 홈 기준이다.
func resolveCwd(acct Account, cwd string) (string, error) {
	switch {
	case cwd == "":
		return acct.Home, nil
	case strings.ContainsRune(cwd, 0):
		return "", rpcErr(CodeInvalidPath, "cwd contains a NUL byte")
	case filepath.IsAbs(cwd):
		return cwd, nil
	}
	return filepath.Join(acct.Home, cwd), nil
}

func (s *Server) opExecStart(r *request) (any, error) {
	var a execArgs
	if err := r.decode(&a); err != nil {
		return nil, err
	}
	var argv []string
	switch {
	case a.Shell != nil && a.Argv != nil:
		return nil, rpcErr(CodeBadRequest, "give either argv or shell, not both")
	case a.Shell != nil:
		if *a.Shell == "" || strings.ContainsRune(*a.Shell, 0) {
			return nil, rpcErr(CodeBadRequest, "shell command is empty or contains a NUL byte")
		}
		argv = []string{"/bin/sh", "-c", *a.Shell}
	case len(a.Argv) > 0:
		argv = a.Argv
	default:
		return nil, rpcErr(CodeBadRequest, "give argv or shell")
	}
	total := 0
	for _, arg := range argv {
		if strings.ContainsRune(arg, 0) {
			return nil, rpcErr(CodeBadRequest, "argument contains a NUL byte")
		}
		total += len(arg) + 1
	}
	if argv[0] == "" || total > maxArgBytes {
		return nil, rpcErr(CodeBadRequest, "command is empty or its arguments are larger than %d bytes", maxArgBytes)
	}
	if a.Input != nil && a.InputBase64 != nil {
		return nil, rpcErr(CodeBadRequest, "give either input or inputBase64, not both")
	}
	if a.Stdin != "" && a.Stdin != "pipe" {
		return nil, rpcErr(CodeBadRequest, `stdin must be "pipe" when given`)
	}
	var input []byte
	hasInput := false
	switch {
	case a.Input != nil:
		input, hasInput = []byte(*a.Input), true
	case a.InputBase64 != nil:
		b, err := base64.StdEncoding.DecodeString(*a.InputBase64)
		if err != nil {
			return nil, rpcErr(CodeBadRequest, "inputBase64 is not valid base64")
		}
		input, hasInput = b, true
	}
	if a.Stdin == "pipe" && hasInput {
		return nil, rpcErr(CodeBadRequest, `give input or stdin "pipe", not both`)
	}
	timeout := s.cfg.DefaultExecTimeout
	if math.IsNaN(a.TimeoutSeconds) || math.IsInf(a.TimeoutSeconds, 0) || a.TimeoutSeconds < 0 {
		return nil, rpcErr(CodeBadRequest, "timeoutSeconds must not be negative")
	}
	if a.TimeoutSeconds > s.cfg.MaxExecTimeout.Seconds() {
		return nil, rpcErr(CodeBadRequest, "timeoutSeconds is over the limit of %.0f", s.cfg.MaxExecTimeout.Seconds())
	}
	if a.TimeoutSeconds > 0 {
		timeout = time.Duration(a.TimeoutSeconds * float64(time.Second))
	}
	if timeout > s.cfg.MaxExecTimeout {
		return nil, rpcErr(CodeBadRequest, "timeoutSeconds is over the limit of %.0f", s.cfg.MaxExecTimeout.Seconds())
	}
	outputLimit := s.cfg.DefaultOutputBytes
	if a.MaxOutputBytes < 0 {
		return nil, rpcErr(CodeBadRequest, "maxOutputBytes must not be negative")
	}
	if a.MaxOutputBytes > 0 {
		outputLimit = a.MaxOutputBytes
	}
	if outputLimit > s.cfg.MaxOutputBytes {
		return nil, rpcErr(CodeBadRequest, "maxOutputBytes is over the limit of %d", s.cfg.MaxOutputBytes)
	}

	cred, err := s.cfg.Agent.credential()
	if err != nil {
		return nil, rpcErr(CodeInternal, "agent account unavailable: %v", err)
	}
	env, err := commandEnv(s.cfg.Agent, a.Env)
	if err != nil {
		return nil, err
	}
	dir, err := resolveCwd(s.cfg.Agent, a.Cwd)
	if err != nil {
		return nil, err
	}
	path, err := lookPath(argv[0], envValue(env, "PATH"), dir, s.cfg.Agent)
	if err != nil {
		return nil, rpcErr(CodeNotFound, "%s: command not found", argv[0])
	}

	proc := &execProc{id: r.id}
	if !s.exec.add(proc, s.cfg.MaxExec) {
		return nil, rpcErr(CodeBusy, "too many commands are running (limit %d)", s.cfg.MaxExec)
	}
	defer s.exec.remove(r.id)

	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		stdoutR.Close()
		stdoutW.Close()
		return nil, err
	}
	var stdinR, stdinW *os.File
	if hasInput || a.Stdin == "pipe" {
		stdinR, stdinW, err = os.Pipe()
	} else {
		stdinR, err = os.Open(os.DevNull)
	}
	if err != nil {
		for _, f := range []*os.File{stdoutR, stdoutW, stderrR, stderrW} {
			f.Close()
		}
		return nil, err
	}
	cmd := &exec.Cmd{
		Path: path, Args: argv, Dir: dir, Env: env,
		Stdin: stdinR, Stdout: stdoutW, Stderr: stderrW,
		SysProcAttr: &syscall.SysProcAttr{Setpgid: true, Credential: cred},
	}
	startedAt := time.Now()
	startErr := cmd.Start()
	// 자식이 쥔 끝만 남기고 이쪽 끝은 닫아야 자식이 끝날 때 읽기가 EOF를 본다.
	stdoutW.Close()
	stderrW.Close()
	stdinR.Close()
	if startErr != nil {
		stdoutR.Close()
		stderrR.Close()
		if stdinW != nil {
			stdinW.Close()
		}
		return nil, execStartError(argv[0], startErr)
	}
	pid := cmd.Process.Pid
	proc.setPID(pid)
	r.event("started", map[string]int{"pid": pid})
	s.log.Infof("request %d: exec pid %d as %s: %s", r.id, pid, s.cfg.Agent.Name, describeCommand(argv))

	killGroup := func() {
		proc.signal(syscall.SIGKILL)
	}
	var timedOut atomic.Bool
	timer := time.AfterFunc(timeout, func() {
		timedOut.Store(true)
		killGroup()
	})
	defer timer.Stop()

	// 취소(cancel 프레임·종료)는 명령을 죽인다. 명령이 끝나면 감시를 거둔다.
	finished := make(chan struct{})
	go func() {
		select {
		case <-r.ctx.Done():
			killGroup()
		case <-finished:
		}
	}()

	var budget outputBudget
	budget.remaining.Store(outputLimit)
	var readers sync.WaitGroup
	var counts [2]atomic.Int64
	pump := func(i int, stream string, f *os.File) {
		defer readers.Done()
		buf := make([]byte, ChunkBytes)
		for {
			n, err := f.Read(buf)
			if n > 0 {
				allowed := budget.take(int64(n))
				if allowed > 0 {
					counts[i].Add(allowed)
					r.event(stream, map[string]string{"data": base64.StdEncoding.EncodeToString(buf[:allowed])})
				}
				if allowed < int64(n) {
					budget.truncated.Store(true)
				}
			}
			if err != nil {
				return
			}
		}
	}
	readers.Add(2)
	go pump(0, "stdout", stdoutR)
	go pump(1, "stderr", stderrR)

	var stdinStream *inStream
	var stdinDone chan struct{}
	if stdinW != nil {
		if !hasInput {
			stdinStream = r.openInput()
		}
		stdinDone = make(chan struct{})
		go func() {
			defer close(stdinDone)
			defer stdinW.Close()
			if hasInput {
				_, _ = stdinW.Write(input)
				return
			}
			_, _ = io.Copy(stdinW, stdinStream)
		}()
	}

	waitErr := cmd.Wait()
	proc.markExited()
	timer.Stop()
	s.exec.remove(r.id)
	close(finished)
	if stdinStream != nil {
		stdinStream.close()
	}
	if stdinW != nil {
		_ = stdinW.Close()
	}
	if stdinDone != nil {
		<-stdinDone
	}
	drained := make(chan struct{})
	go func() { readers.Wait(); close(drained) }()
	select {
	case <-drained:
	case <-time.After(outputDrainGrace):
	}
	stdoutR.Close()
	stderrR.Close()
	<-drained

	res := execResult{
		PID: pid, TimedOut: timedOut.Load(), Truncated: budget.truncated.Load(),
		Killed: proc.killed.Load(), DurationMs: time.Since(startedAt).Milliseconds(),
		StdoutBytes: counts[0].Load(), StderrBytes: counts[1].Load(),
	}
	if cmd.ProcessState == nil {
		// Wait가 상태를 얻지 못한 경우: 종료 코드를 알 수 없다.
	} else if st, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && st.Signaled() {
		name := signalName(st.Signal())
		res.Signal = &name
	} else {
		code := cmd.ProcessState.ExitCode()
		res.ExitCode = &code
	}
	var exitErr *exec.ExitError
	if waitErr != nil && !errors.As(waitErr, &exitErr) {
		s.log.Warnf("request %d: wait failed: %v", r.id, waitErr)
	}
	// 입력 오류로 취소됐으면 그 원인을 응답 오류로 돌려준다.
	if cause := context.Cause(r.ctx); cause != nil {
		var rpc *RPCError
		if errors.As(cause, &rpc) && rpc.Code != CodeCancelled {
			return nil, rpc
		}
	}
	s.log.Infof("request %d: exec ended exit=%s signal=%s timedOut=%v truncated=%v killed=%v after %dms",
		r.id, intString(res.ExitCode), strPtr(res.Signal), res.TimedOut, res.Truncated, res.Killed, res.DurationMs)
	return res, nil
}

func intString(p *int) string {
	if p == nil {
		return "-"
	}
	return fmt.Sprint(*p)
}

func strPtr(p *string) string {
	if p == nil {
		return "-"
	}
	return *p
}

// describeCommand는 로그에 남길 명령 모양이다. 인자는 길이만 남기지 않고 앞부분만 싣는다.
func describeCommand(argv []string) string {
	s := strings.Join(argv, " ")
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}

// outputBudget은 stdout·stderr가 같이 쓰는 출력 상한이다.
type outputBudget struct {
	remaining atomic.Int64
	truncated atomic.Bool
}

// take는 n바이트 중 상한 안에서 허락된 양을 돌려준다.
func (b *outputBudget) take(n int64) int64 {
	for {
		left := b.remaining.Load()
		allowed := min(n, left)
		if b.remaining.CompareAndSwap(left, left-allowed) {
			return allowed
		}
	}
}

func execStartError(name string, err error) error {
	switch {
	case errors.Is(err, os.ErrNotExist), errors.Is(err, exec.ErrNotFound):
		return rpcErr(CodeNotFound, "%s: %v", name, err)
	case errors.Is(err, os.ErrPermission):
		return rpcErr(CodePermissionDenied, "%s: %v", name, err)
	}
	return rpcErr(CodeExecFailed, "%s: %v", name, err)
}

type killArgs struct {
	Target int64  `json:"target"`
	Signal string `json:"signal"`
}

var killSignals = map[string]syscall.Signal{
	"": syscall.SIGKILL, "KILL": syscall.SIGKILL, "TERM": syscall.SIGTERM, "INT": syscall.SIGINT, "HUP": syscall.SIGHUP,
}

// opExecKill은 실행 중인 명령의 프로세스 그룹 전체에 신호를 보낸다.
func (s *Server) opExecKill(r *request) (any, error) {
	var a killArgs
	if err := r.decode(&a); err != nil {
		return nil, err
	}
	sig, ok := killSignals[a.Signal]
	if !ok {
		return nil, rpcErr(CodeBadRequest, "signal must be one of KILL, TERM, INT, HUP")
	}
	p := s.exec.get(a.Target)
	if p == nil {
		return map[string]bool{"signaled": false}, nil
	}
	_, signaled := p.signal(sig)
	return map[string]bool{"signaled": signaled}, nil
}
