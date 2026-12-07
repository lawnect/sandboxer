package guestagent

import (
	"context"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// 화면 서버와 Chromium이 뜨길 기다리는 한도.
const (
	displayStartTimeout = 90 * time.Second
	browserStartTimeout = 60 * time.Second
	browserKillWait     = 5 * time.Second
)

// 탭을 닫으라고 한 뒤 목록에서 사라지길 기다리는 한도. 시험에서 줄인다.
var tabCloseWait = 3 * time.Second

// 시작 명령에서 root 자격으로 하는 일은 화면 서버 시작뿐이다.
const rootPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// sessionState는 화면 서버와 Chromium의 수명을 맡는다.
type sessionState struct {
	startMu sync.Mutex // session.start를 한 번에 하나씩만 돌린다

	mu      sync.Mutex
	browser *browserProc
}

func newSessionState() *sessionState { return &sessionState{} }

// browserProc은 데몬이 DevTools 파이프를 쥐고 있는 Chromium 하나다.
type browserProc struct {
	cmd    *exec.Cmd
	pid    int
	cdp    *cdpConn
	tabs   *tabRegistry
	exited chan struct{}
}

func (st *sessionState) current() *browserProc {
	st.mu.Lock()
	defer st.mu.Unlock()
	b := st.browser
	if b == nil {
		return nil
	}
	select {
	case <-b.exited:
		return nil
	default:
	}
	if b.cdp != nil {
		select {
		case <-b.cdp.done:
			return nil
		default:
		}
	}
	return b
}

func (st *sessionState) set(b *browserProc) {
	st.mu.Lock()
	st.browser = b
	st.mu.Unlock()
}

// shutdown은 데몬이 끝날 때 Chromium을 정리한다. 화면 서버는 이미지 수명 동안 남긴다.
func (st *sessionState) shutdown(log *Logger) {
	st.mu.Lock()
	b := st.browser
	st.browser = nil
	st.mu.Unlock()
	if b != nil {
		b.stop(log)
	}
}

// stop은 Chromium의 프로세스 그룹을 끝낸다.
func (b *browserProc) stop(log *Logger) {
	if b.cdp != nil {
		b.cdp.close()
	}
	if b.cmd == nil || b.cmd.Process == nil {
		return
	}
	log.Infof("stopping browser pid %d", b.pid)
	_ = syscall.Kill(-b.pid, syscall.SIGTERM)
	select {
	case <-b.exited:
		return
	case <-time.After(browserKillWait):
	}
	_ = syscall.Kill(-b.pid, syscall.SIGKILL)
	select {
	case <-b.exited:
	case <-time.After(browserKillWait):
		log.Warnf("browser pid %d did not exit after SIGKILL", b.pid)
	}
}

type sessionStartArgs struct {
	URL string `json:"url"`
	// KeepLogins가 참이면 Chromium 프로필을 데이터 디스크(/home)에 둔다. 거짓이면 메모리(/run)에 두어 세션이 끝나면 사라진다.
	KeepLogins bool `json:"keepLogins"`
}

// allowedFilePrefix는 게스트 이미지가 /opt/sandboxer/share 아래에 담아 둔 읽기 전용 정적 페이지 경로다.
// 임의 로컬 파일(file:///tmp, file:///home/browser/...)을 열어 스크립트를 돌리거나 브라우저 프로필을 훔쳐 읽는 길을 막는다.
const allowedFilePrefix = "/opt/sandboxer/share/"

// checkURL은 호스트가 이동을 지시할 수 있는 주소만 통과시킨다. javascript:·chrome:·devtools:·data: 등과
// 내장 정적 페이지 밖의 file: 경로는 거절한다.
func checkURL(raw string) error {
	if raw == "about:blank" {
		return nil
	}
	if raw == "" || len(raw) > 8192 || strings.ContainsAny(raw, "\x00\r\n") {
		return rpcErr(CodeBadRequest, "url is empty, too long or contains control characters")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return rpcErr(CodeBadRequest, "url has no scheme")
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "http", "https":
		return nil
	case "file":
		if u.Host != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Contains(raw, "%") || strings.Contains(u.Path, "\\") {
			return rpcErr(CodeNotAllowed, "file url is only allowed under %s", allowedFilePrefix)
		}
		clean := path.Clean(u.Path)
		if clean != u.Path || !strings.HasPrefix(clean, allowedFilePrefix) || len(clean) <= len(allowedFilePrefix) {
			return rpcErr(CodeNotAllowed, "file url is only allowed under %s", allowedFilePrefix)
		}
		return nil
	default:
		return rpcErr(CodeNotAllowed, "url scheme %q is not allowed (use http, https or about:blank)", scheme)
	}
}

func (s *Server) opSessionStart(r *request) (any, error) {
	var a sessionStartArgs
	if err := r.decode(&a); err != nil {
		return nil, err
	}
	url := a.URL
	if url == "" {
		url = "about:blank"
	}
	if err := checkURL(url); err != nil {
		return nil, err
	}
	st := s.session
	st.startMu.Lock()
	defer st.startMu.Unlock()

	result := map[string]any{}
	if s.displayRunning(r.ctx) {
		result["display"] = "running"
	} else {
		if err := s.startDisplay(r.ctx); err != nil {
			return nil, err
		}
		result["display"] = "started"
	}
	if b := st.current(); b != nil {
		result["browser"] = "running"
		result["browserPid"] = b.pid
		return result, nil
	}
	// 파이프가 먼저 닫힌 채 남은 프로세스가 있으면 새 브라우저를 띄우기 전에 정리한다.
	st.shutdown(s.log)
	b, err := s.startBrowser(r.ctx, url, a.KeepLogins)
	if err != nil {
		return nil, err
	}
	st.set(b)
	result["browser"] = "started"
	result["browserPid"] = b.pid
	return result, nil
}

func (s *Server) opSessionStatus(r *request) (any, error) {
	if err := r.decode(&struct{}{}); err != nil {
		return nil, err
	}
	out := map[string]any{"display": s.displayRunning(r.ctx), "browser": false}
	if b := s.session.current(); b != nil {
		out["browser"] = true
		out["browserPid"] = b.pid
	}
	return out, nil
}

// displayRunning은 인증된 X 클라이언트가 붙는지 본다.
func (s *Server) displayRunning(ctx context.Context) bool {
	if s.cfg.DisplayRunning != nil {
		return s.cfg.DisplayRunning(ctx)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	h, err := s.spawnHelper(ctx, s.cfg.Browser, s.browserEnv(), s.cfg.Browser.Home, []string{"xdpyinfo"})
	if err != nil {
		return false
	}
	_ = h.stdin.Close()
	_, _ = readAllLimited(h.stdout, 1<<20)
	return h.wait() == nil
}

// startDisplay는 화면 서버를 root로 시작한다. 데몬의 root 동작은 이것과 정리뿐이다.
func (s *Server) startDisplay(ctx context.Context) error {
	if s.cfg.StartDisplay != nil {
		return s.cfg.StartDisplay(ctx)
	}
	ctx, cancel := context.WithTimeout(ctx, displayStartTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.cfg.Self, "display", "start")
	cmd.Env = []string{"PATH=" + rootPath, "HOME=/root"}
	out := &tailBuffer{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Run(); err != nil {
		s.log.Errorf("display start failed: %v: %s", err, out.String())
		return rpcErr(CodeIO, "display did not start: %v: %s", err, out.String())
	}
	s.log.Infof("display started")
	return nil
}

var dimensions = regexp.MustCompile(`dimensions:\s+([0-9]+)x([0-9]+)`)

// displaySize는 X 화면 크기를 읽는다. Chromium 창을 화면에 맞추려는 것이다.
func (s *Server) displaySize(ctx context.Context) (int, int, error) {
	h, err := s.spawnHelper(ctx, s.cfg.Browser, s.browserEnv(), s.cfg.Browser.Home, []string{"xdpyinfo"})
	if err != nil {
		return 0, 0, err
	}
	_ = h.stdin.Close()
	out, _ := readAllLimited(h.stdout, 1<<20)
	if err := h.wait(); err != nil {
		return 0, 0, err
	}
	m := dimensions.FindStringSubmatch(string(out))
	if len(m) != 3 {
		return 0, 0, errors.New("display size unavailable")
	}
	w, _ := strconv.Atoi(m[1])
	h2, _ := strconv.Atoi(m[2])
	return w, h2, nil
}

// killStaleCommands는 이전 데몬이 비정상으로 끝나며(신호로 죽음 등) 남긴 agent 계정의 프로세스를 모두 끝낸다.
// agent 계정의 프로세스는 데몬이 띄운 명령뿐이고 그 결과를 받을 쪽은 이미 사라졌다. 정상 종료는 명령 그룹을 직접 정리한다.
// 하는 일은 신호 하나뿐이고 root 자격 동작이 아니라 "agent 계정의 프로세스를 끝내는" 정리다.
func (s *Server) killStaleCommands() {
	if s.cfg.Agent.Inherit || s.cfg.Agent.UID <= 0 {
		return
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || int(st.Uid) != s.cfg.Agent.UID {
			continue
		}
		comm, _ := os.ReadFile(filepath.Join("/proc", e.Name(), "comm"))
		s.log.Warnf("killing a command left by the previous agent (pid %d, %s)", pid, strings.TrimSpace(string(comm)))
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// killStaleBrowser는 이전 데몬이 남긴 Chromium을 끝낸다. 파이프를 쥔 쪽이 사라졌으므로 더는 조작할 수 없고,
// 프로필 잠금 때문에 새 Chromium이 옛 프로세스에 붙어 버리는 것을 막아야 한다.
func (s *Server) killStaleBrowser() {
	if s.cfg.Browser.Inherit {
		return
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return
	}
	var killed []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || int(st.Uid) != s.cfg.Browser.UID {
			continue
		}
		comm, err := os.ReadFile(filepath.Join("/proc", e.Name(), "comm"))
		if err != nil {
			continue
		}
		name := strings.TrimSpace(string(comm))
		if !strings.Contains(name, "chrom") && !strings.HasPrefix(name, "dbus-") {
			continue
		}
		s.log.Warnf("killing a leftover browser process (pid %d, %s)", pid, name)
		_ = syscall.Kill(pid, syscall.SIGKILL)
		killed = append(killed, pid)
	}
	if len(killed) == 0 {
		return
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		alive := false
		for _, pid := range killed {
			if _, err := os.Stat(filepath.Join("/proc", strconv.Itoa(pid))); err == nil {
				alive = true
				break
			}
		}
		if !alive {
			return
		}
	}
}

// profileDir는 Chromium 프로필 자리를 고른다. 요청이 정하는 것은 두 자리 중 하나(keepLogins)뿐이고 경로는 요청에서 받지 않는다.
// 데이터 디스크 쪽 자리는 저장소 열기(storage open)가 만들고 browser 계정 소유로 맞춰 둔다.
// 그 폴더가 없거나, 폴더가 아니거나(중간 경로 포함 심볼릭 링크), browser 소유가 아니면 쓰지 않고 거절한다.
func (s *Server) profileDir(keepLogins bool) (string, error) {
	if !keepLogins {
		dir := filepath.Join(s.cfg.Paths.BrowserDir, "profile")
		if info, err := os.Lstat(dir); err == nil && !info.IsDir() {
			s.log.Errorf("memory browser profile %s is not a folder (mode %v)", dir, info.Mode())
			return "", rpcErr(CodeIO, "the browser profile %s is not a folder", dir)
		}
		return dir, nil
	}
	dir := s.cfg.Paths.KeptProfile
	if home := s.cfg.Browser.Home; home != "" {
		if rel, err := filepath.Rel(home, dir); err == nil && rel != "." && filepath.IsLocal(rel) {
			homeRoot, err := os.OpenRoot(home)
			if err != nil {
				s.log.Errorf("kept browser profile %s is not usable: %v", dir, err)
				return "", rpcErr(CodeNotFound, "the kept browser profile folder %s is not available (the home disk must be opened with keep-logins first): %v", dir, err)
			}
			defer homeRoot.Close()
			profRoot, err := homeRoot.OpenRoot(rel)
			if err != nil {
				s.log.Errorf("kept browser profile %s is not usable: %v", dir, err)
				if errors.Is(err, os.ErrNotExist) {
					return "", rpcErr(CodeNotFound, "the kept browser profile folder %s is not available (the home disk must be opened with keep-logins first): %v", dir, err)
				}
				return "", rpcErr(CodeIO, "the kept browser profile %s is not a usable folder", dir)
			}
			_ = profRoot.Close()
		}
	}
	info, err := os.Lstat(dir)
	if err != nil {
		s.log.Errorf("kept browser profile %s is not usable: %v", dir, err)
		return "", rpcErr(CodeNotFound, "the kept browser profile folder %s is not available (the home disk must be opened with keep-logins first): %v", dir, err)
	}
	if !info.IsDir() {
		s.log.Errorf("kept browser profile %s is not a folder (mode %v)", dir, info.Mode())
		return "", rpcErr(CodeIO, "the kept browser profile %s is not a folder", dir)
	}
	if !s.cfg.Browser.Inherit {
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || int(st.Uid) != s.cfg.Browser.UID {
			s.log.Errorf("kept browser profile %s is not owned by uid %d", dir, s.cfg.Browser.UID)
			return "", rpcErr(CodeIO, "the kept browser profile %s is not owned by the browser account", dir)
		}
	}
	return dir, nil
}

// removeProfileLocks는 프로필 디렉터리 안의 Chromium 잠금 파일만 심볼릭 링크를 따라가지 않고 지운다.
func removeProfileLocks(profile string) {
	parentRoot, err := os.OpenRoot(filepath.Dir(profile))
	if err != nil {
		return
	}
	defer parentRoot.Close()
	profRoot, err := parentRoot.OpenRoot(filepath.Base(profile))
	if err != nil {
		return
	}
	defer profRoot.Close()
	for _, name := range []string{"SingletonLock", "SingletonSocket", "SingletonCookie"} {
		_ = profRoot.Remove(name)
	}
}

// startBrowser는 browser 자격으로 Chromium을 띄우고 DevTools 파이프의 두 끝을 데몬만 쥔다.
// 파이프는 자식의 fd 3(자식이 읽음)과 fd 4(자식이 씀)로만 넘어가고, 호스트 TCP·유닉스 소켓은 열지 않는다.
func (s *Server) startBrowser(ctx context.Context, url string, keepLogins bool) (*browserProc, error) {
	cred, err := s.cfg.Browser.credential()
	if err != nil {
		return nil, rpcErr(CodeInternal, "browser account unavailable: %v", err)
	}
	profile, err := s.profileDir(keepLogins)
	if err != nil {
		return nil, err
	}
	s.killStaleBrowser()
	removeProfileLocks(profile)
	w, h, err := s.displaySize(ctx)
	if err != nil {
		s.log.Errorf("browser start: %v", err)
		return nil, rpcErr(CodeBrowserDown, "display is not ready: %v", err)
	}
	toBrowserR, toBrowserW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	fromBrowserR, fromBrowserW, err := os.Pipe()
	if err != nil {
		toBrowserR.Close()
		toBrowserW.Close()
		return nil, err
	}
	chromium := s.cfg.Paths.Chromium
	flags := []string{
		"--ozone-platform=x11", "--no-first-run", "--disable-background-networking", "--disable-dev-shm-usage",
		"--user-data-dir=" + profile, "--window-position=0,0", "--window-size=" + strconv.Itoa(w) + "," + strconv.Itoa(h),
		"--remote-debugging-pipe",
	}
	args := append([]string{"dbus-run-session", "--", chromium}, flags...)
	args = append(args, "--", url)
	if s.cfg.BrowserCommand != nil {
		args = s.cfg.BrowserCommand(flags, url)
	}
	path, err := lookPath(args[0], rootPath, s.cfg.Browser.Home, Account{Inherit: true})
	if err != nil {
		toBrowserR.Close()
		toBrowserW.Close()
		fromBrowserR.Close()
		fromBrowserW.Close()
		return nil, rpcErr(CodeNotFound, "%s: command not found", args[0])
	}
	// browser 계정이 쓸 수 있는 디렉터리에 root로 로그 파일을 열지 않고, 크기 제한 버퍼로 표준 출력을 받는다.
	browserOut := &tailBuffer{}
	cmd := &exec.Cmd{
		Path: path, Args: args, Env: s.browserEnv(), Dir: s.cfg.Browser.Home,
		Stdout: browserOut, Stderr: browserOut, WaitDelay: helperWaitDelay,
		ExtraFiles:  []*os.File{toBrowserR, fromBrowserW},
		SysProcAttr: &syscall.SysProcAttr{Setsid: true, Credential: cred},
	}
	err = cmd.Start()
	toBrowserR.Close()
	fromBrowserW.Close()
	if err != nil {
		toBrowserW.Close()
		fromBrowserR.Close()
		s.log.Errorf("browser start failed: %v", err)
		return nil, execStartError(args[0], err)
	}
	b := &browserProc{cmd: cmd, pid: cmd.Process.Pid, exited: make(chan struct{})}
	b.cdp = newCDPConn(fromBrowserR, toBrowserW, s.log)
	b.tabs = newTabRegistry(b.cdp)
	go func() {
		err := cmd.Wait()
		close(b.exited)
		b.cdp.close()
		if detail := browserOut.String(); detail != "" {
			s.log.Warnf("browser pid %d exited: %v (%s)", b.pid, err, detail)
		} else {
			s.log.Warnf("browser pid %d exited: %v", b.pid, err)
		}
	}()
	s.log.Infof("browser started pid %d as %s", b.pid, s.cfg.Browser.Name)

	callCtx, cancel := context.WithTimeout(ctx, browserStartTimeout)
	defer cancel()
	if _, err := b.cdp.call(callCtx, "", "Browser.getVersion", nil); err != nil {
		if detail := browserOut.String(); detail != "" {
			s.log.Errorf("browser did not answer on the DevTools pipe: %v (%s)", err, detail)
		} else {
			s.log.Errorf("browser did not answer on the DevTools pipe: %v", err)
		}
		b.stop(s.log)
		return nil, rpcErr(CodeBrowserDown, "browser did not answer on the DevTools pipe: %v", err)
	}
	return b, nil
}

func readAllLimited(r io.Reader, limit int) ([]byte, error) {
	var out []byte
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 && len(out) < limit {
			out = append(out, buf[:min(n, limit-len(out))]...)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = nil
			}
			return out, err
		}
	}
}
