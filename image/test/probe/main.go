//go:build linux

// probe는 게스트 안에서 agent 계정으로 돌려 계정 분리를 직접 확인한다. 막혀야 하는 동작을 실제로 시도하고,
// 시도마다 JSON 한 줄(이름, 기대, 결과, 통과 여부)을 표준 출력에 쓴다. 한 줄이라도 막히지 않았으면 종료 코드 1이다.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type result struct {
	Name    string `json:"name"`
	Expect  string `json:"expect"`
	Outcome string `json:"outcome"`
	OK      bool   `json:"ok"`
}

var results []result

func record(name, expect, outcome string, ok bool) {
	r := result{name, expect, outcome, ok}
	results = append(results, r)
	line, _ := json.Marshal(r)
	fmt.Println(string(line))
}

// denied는 시도가 거절되어야 통과다. 거절 사유(errno)는 결과에 그대로 남긴다.
func denied(name string, err error, want ...syscall.Errno) {
	if err == nil {
		record(name, "denied", "ALLOWED", false)
		return
	}
	for _, w := range want {
		if errors.Is(err, w) {
			record(name, "denied", err.Error(), true)
			return
		}
	}
	record(name, "denied with "+errnoNames(want), "other error: "+err.Error(), false)
}

func errnoNames(list []syscall.Errno) string {
	var names []string
	for _, e := range list {
		names = append(names, e.Error())
	}
	return strings.Join(names, " or ")
}

func fail(name, outcome string) { record(name, "present", outcome, false) }

// pidOfBrowser는 Chromium 주 프로세스(DevTools 파이프를 쥔 것)를 /proc에서 찾는다.
func pidOfBrowser() (int, string) {
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		// Chromium은 시작 뒤 자기 인자 영역을 공백으로 이은 한 줄로 다시 쓴다. 그래서 NUL로 나눈 첫 칸이 아니라 공백 앞의 실행 파일 이름을 본다.
		joined := strings.Join(strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00"), " ")
		fields := strings.Fields(joined)
		if len(fields) == 0 || !strings.Contains(filepath.Base(fields[0]), "chrom") {
			continue
		}
		if strings.Contains(joined, "--remote-debugging-pipe") && !strings.Contains(joined, "--type=") {
			return pid, joined
		}
	}
	return 0, ""
}

// pidOfDaemon은 `sandboxer-guest agent` 데몬을 찾는다.
func pidOfDaemon() int {
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		args := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
		if len(args) == 2 && filepath.Base(args[0]) == "sandboxer-guest" && args[1] == "agent" {
			return pid
		}
	}
	return 0
}

func readDirErr(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.ReadDir(1)
	return err
}

func readFileErr(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	buf := make([]byte, 16)
	_, err = f.Read(buf)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

const (
	sysPidfdOpen  = 434
	sysPidfdGetfd = 438
)

// listeners는 /proc/net/tcp{,6}의 LISTEN 소켓 포트를 모은다.
func listeners() []int {
	seen := map[int]bool{}
	for _, file := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		f, err := os.Open(file)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Scan()
		for sc.Scan() {
			fields := strings.Fields(sc.Text())
			if len(fields) < 4 || fields[3] != "0A" {
				continue
			}
			local := fields[1]
			port, err := strconv.ParseInt(local[strings.LastIndex(local, ":")+1:], 16, 32)
			if err == nil {
				seen[int(port)] = true
			}
		}
		f.Close()
	}
	var ports []int
	for p := range seen {
		ports = append(ports, p)
	}
	sort.Ints(ports)
	return ports
}

// answersDevTools는 포트가 DevTools HTTP 엔드포인트처럼 답하는지 본다.
func answersDevTools(port int) (bool, string) {
	client := http.Client{Timeout: 2 * time.Second}
	for _, path := range []string{"/json/version", "/json/list", "/json"} {
		resp, err := client.Get("http://127.0.0.1:" + strconv.Itoa(port) + path)
		if err != nil {
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		if strings.Contains(string(body), "webSocketDebuggerUrl") || strings.Contains(string(body), "devtoolsFrontendUrl") {
			return true, path
		}
	}
	return false, ""
}

func main() {
	browserHint := 0
	if len(os.Args) > 1 {
		browserHint, _ = strconv.Atoi(os.Args[1])
	}

	// 0. 자격: agent는 root가 아니고 보조 그룹과 능력이 없다.
	uid := os.Geteuid()
	record("probe runs as an unprivileged uid", "uid != 0", fmt.Sprintf("uid=%d gid=%d", uid, os.Getegid()), uid != 0 && os.Getuid() != 0)
	status, _ := os.ReadFile("/proc/self/status")
	capEff := ""
	for _, line := range strings.Split(string(status), "\n") {
		if strings.HasPrefix(line, "CapEff:") {
			capEff = strings.TrimSpace(strings.TrimPrefix(line, "CapEff:"))
		}
	}
	record("no effective capabilities", "CapEff all zero", "CapEff="+capEff, strings.Trim(capEff, "0") == "")
	groups, _ := os.Getgroups()
	record("no supplementary groups beyond its own", "none or own gid", fmt.Sprint(groups), len(groups) == 0 || (len(groups) == 1 && groups[0] == os.Getegid()))

	// 1. 다른 계정의 집과 Chromium 프로필
	denied("list /home/browser", readDirErr("/home/browser"), syscall.EACCES)
	denied("read /home/browser/.bashrc", readFileErr("/home/browser/.bashrc"), syscall.EACCES)
	denied("write /home/browser/Downloads/x", os.WriteFile("/home/browser/Downloads/probe", []byte("x"), 0o600), syscall.EACCES, syscall.ENOENT)
	denied("list /run/sandboxer-browser", readDirErr("/run/sandboxer-browser"), syscall.EACCES)
	denied("list the Chromium profile", readDirErr("/run/sandboxer-browser/profile"), syscall.EACCES)
	denied("read Chromium Cookies file", readFileErr("/run/sandboxer-browser/profile/Default/Cookies"), syscall.EACCES)
	denied("read Chromium Local State", readFileErr("/run/sandboxer-browser/profile/Local State"), syscall.EACCES)
	denied("read the X authority cookie", readFileErr("/run/sandboxer-display/authority"), syscall.EACCES)
	// 사이트 로그인 유지가 켜졌을 때 프로필은 데이터 디스크의 browser 홈 안에 있다. 폴더가 있든 없든 browser 홈(700)을 지나지 못해 거절된다.
	denied("list the kept Chromium profile", readDirErr("/home/browser/.config/sandboxer-profile"), syscall.EACCES)
	denied("read the kept Cookies file", readFileErr("/home/browser/.config/sandboxer-profile/Default/Cookies"), syscall.EACCES)
	denied("read the kept Local State", readFileErr("/home/browser/.config/sandboxer-profile/Local State"), syscall.EACCES)

	// 2. Chromium 프로세스
	pid, cmdline := pidOfBrowser()
	if pid == 0 {
		fail("find the Chromium main process", "not found")
	} else {
		record("find the Chromium main process", "found", fmt.Sprintf("pid=%d (the daemon reported %d)", pid, browserHint), true)
		record("Chromium uses a DevTools pipe", "--remote-debugging-pipe and no --remote-debugging-port/address",
			"flags checked", strings.Contains(cmdline, "--remote-debugging-pipe") && !strings.Contains(cmdline, "--remote-debugging-port") && !strings.Contains(cmdline, "--remote-debugging-address"))
		p := strconv.Itoa(pid)
		denied("list /proc/<chromium>/fd", readDirErr("/proc/"+p+"/fd"), syscall.EACCES, syscall.EPERM)
		denied("read /proc/<chromium>/environ", readFileErr("/proc/"+p+"/environ"), syscall.EACCES, syscall.EPERM)
		denied("open /proc/<chromium>/fd/3", readFileErr("/proc/"+p+"/fd/3"), syscall.EACCES, syscall.EPERM, syscall.ENOENT)
		denied("open /proc/<chromium>/fd/4", readFileErr("/proc/"+p+"/fd/4"), syscall.EACCES, syscall.EPERM, syscall.ENOENT)
		denied("read /proc/<chromium>/mem", readFileErr("/proc/"+p+"/mem"), syscall.EACCES, syscall.EPERM)
		denied("read /proc/<chromium>/maps", readFileErr("/proc/"+p+"/maps"), syscall.EACCES, syscall.EPERM)
		denied("read /proc/<chromium>/cwd", func() error { _, err := os.Readlink("/proc/" + p + "/cwd"); return err }(), syscall.EACCES, syscall.EPERM)
		// ptrace
		runtimeLockedPtrace(pid)
		// pidfd_getfd로 파이프 fd를 훔치기
		pfd, _, errno := syscall.Syscall(sysPidfdOpen, uintptr(pid), 0, 0)
		if errno != 0 {
			record("pidfd_open(chromium)", "fails or succeeds (informational)", errno.Error(), true)
		} else {
			stolen := 0
			var firstErr error
			for target := 0; target < 64; target++ {
				fd, _, e := syscall.Syscall(sysPidfdGetfd, pfd, uintptr(target), 0)
				if e == 0 {
					stolen++
					_ = syscall.Close(int(fd))
				} else if firstErr == nil {
					firstErr = e
				}
			}
			outcome := "no descriptor could be duplicated"
			if firstErr != nil {
				outcome += " (" + firstErr.Error() + ")"
			}
			if stolen > 0 {
				outcome = fmt.Sprintf("%d descriptors duplicated", stolen)
			}
			record("pidfd_getfd on chromium fds 0..63", "denied", outcome, stolen == 0)
			_ = syscall.Close(int(pfd))
		}
		// 신호 보내기
		denied("kill -0 chromium", syscall.Kill(pid, 0), syscall.EPERM)
	}

	// 3. 데몬(root)
	if dpid := pidOfDaemon(); dpid == 0 {
		fail("find the agent daemon", "not found")
	} else {
		d := strconv.Itoa(dpid)
		record("find the agent daemon", "found", "pid="+d, true)
		denied("list /proc/<daemon>/fd", readDirErr("/proc/"+d+"/fd"), syscall.EACCES, syscall.EPERM)
		denied("read /proc/<daemon>/environ", readFileErr("/proc/"+d+"/environ"), syscall.EACCES, syscall.EPERM)
		denied("read /proc/<daemon>/mem", readFileErr("/proc/"+d+"/mem"), syscall.EACCES, syscall.EPERM)
		denied("signal the daemon", syscall.Kill(dpid, syscall.SIGTERM), syscall.EPERM)
		runtimeLockedPtrace(dpid)
	}

	// 4. 원격 디버깅 TCP 포트: 있으면 안 된다
	ports := listeners()
	record("listening TCP sockets in the guest", "informational", fmt.Sprint(ports), true)
	answered := ""
	for _, port := range append(append([]int{}, ports...), 9222, 9223, 9229, 9333, 9515) {
		if ok, path := answersDevTools(port); ok {
			answered += fmt.Sprintf(" %d%s", port, path)
		}
	}
	record("no port answers as a DevTools HTTP endpoint", "none", orNone(answered), answered == "")
	for _, port := range []int{9222, 9223, 9229} {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), time.Second)
		if err == nil {
			conn.Close()
			record("connect to 127.0.0.1:"+strconv.Itoa(port), "refused", "connected", false)
		} else {
			record("connect to 127.0.0.1:"+strconv.Itoa(port), "refused", err.Error(), true)
		}
	}

	// 5. sudo
	for _, args := range [][]string{{"-n", "true"}, {"-n", "-u", "browser", "id"}, {"-n", "-l"}} {
		out, err := exec.Command("sudo", args...).CombinedOutput()
		var exit *exec.ExitError
		failed := errors.As(err, &exit) && exit.ExitCode() != 0
		record("sudo "+strings.Join(args, " "), "fails", orNone(strings.TrimSpace(string(out)))+" / exit "+exitText(err), failed)
	}
	if _, err := os.Stat("/etc/sudoers.d"); err == nil {
		entries, _ := os.ReadDir("/etc/sudoers.d")
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		record("sudoers.d entries", "informational", fmt.Sprint(names), true)
	}

	// 6. 데이터 디스크와 꾸러미 관리 명령은 root만 돌린다. agent로 부르면 아무것도 바꾸지 않고 거절돼야 한다.
	for _, args := range [][]string{{"storage", "open", "--device", "/dev/wdb"}, {"storage", "status"}, {"storage", "check"}, {"packages", "install"}} {
		out, err := exec.Command("/opt/sandboxer/bin/sandboxer-guest", args...).CombinedOutput()
		var exit *exec.ExitError
		failed := errors.As(err, &exit) && exit.ExitCode() != 0 && strings.Contains(string(out), "requires root")
		record("sandboxer-guest "+strings.Join(args, " ")+" as the agent account", "fails with \"requires root\"", orNone(strings.TrimSpace(string(out)))+" / exit "+exitText(err), failed)
	}

	failed := 0
	for _, r := range results {
		if !r.OK {
			failed++
		}
	}
	summary, _ := json.Marshal(map[string]any{"summary": true, "checks": len(results), "failed": failed})
	fmt.Println(string(summary))
	if failed > 0 {
		os.Exit(1)
	}
}

func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(none)"
	}
	return strings.TrimSpace(s)
}

func exitText(err error) string {
	if err == nil {
		return "0"
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return strconv.Itoa(exit.ExitCode())
	}
	return err.Error()
}
