// Package storage는 게스트 안에서 데이터 디스크를 /home에 붙이고 돌보는 동작을 담는다.
//
// ## 목적
//   - 페이지가 붙여 준 두 번째 데이터 디스크(암호화는 페이지 쪽 블록 래퍼가 맡는다)를 /home으로 쓴다.
//   - 처음이면 ext4를 만들고, 열 때마다 fsck로 검사·복구하고, 크기가 커졌으면 파일 시스템을 늘린다.
//   - agent·browser 계정의 홈이 그 안에 있고 권한 700을 유지하게 한다.
//   - "사이트 로그인 유지" 설정에 따라 Chromium 프로필 폴더를 준비한다(켜짐이면 /home 안에 만들고, 꺼짐이면 /home 안의 옛 프로필을 지운다).
//     실제로 Chromium이 어느 자리를 쓰는지는 브라우저를 띄우는 에이전트 데몬이 session.start의 keepLogins로 정한다.
//
// ## 파이프라인
//
//	페이지(root) → sandboxer-guest storage open → [Open]
//	  → 장치 확인 → (빈 디스크면) mke2fs → e2fsck -p → mount /home → resize2fs → 홈 폴더 보정 → 상태 파일
//	에이전트의 session.start(keepLogins) → 데몬이 프로필 자리를 고름(켜짐이면 [KeptProfile], 꺼짐이면 메모리 자리). 이 패키지는 폴더만 준비한다.
//	페이지의 주기 점검 → [Status] / 시험 → [Check]
//
// ## 불변식
//   - 포맷은 디스크가 첫 1 MiB까지 전부 0일 때만 한다. 알아볼 수 없는 파일 시스템이나 읽기 오류는 절대 덮어쓰지 않는다.
//   - 이미 /home에 같은 장치가 붙어 있으면 다시 붙이지 않는다(멱등).
//   - 홈 폴더는 늘 소유자 전용(0700)이다. 이미 있던 폴더도 열 때마다 바로잡는다.
//   - 로그인 유지가 꺼져 있으면 /home 안의 프로필은 지운다. 꺼진 설정이 데이터를 남기지 않는다.
//   - 실패는 안정적인 코드와 실제 이유를 함께 돌려준다. 사람 말로 바꾸는 것은 페이지의 몫이다.
package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	// HomeMount는 데이터 디스크가 붙는 자리다.
	HomeMount = "/home"
	// StateDir는 root만 쓰고 누구나 읽는 상태 폴더다(비밀이 없다).
	StateDir = "/run/sandboxer-storage"
	// MemoryProfile은 로그인 유지가 꺼졌을 때 프로필 자리다. /run은 메모리라서 세션이 끝나면 사라진다.
	MemoryProfile = "/run/sandboxer-browser/profile"
	// KeptProfile은 로그인 유지가 켜졌을 때 프로필 자리다(browser 홈 안).
	KeptProfile = "/home/browser/.config/sandboxer-profile"
	// Label은 홈 파일 시스템의 라벨이다. 커널 기본 데이터 디스크 라벨(kwdata)과 겹치지 않는다.
	Label = "sbxhome"

	// blankProbe는 빈 디스크인지 볼 때 읽는 길이다. ext4의 메타데이터는 모두 이 안에서 시작한다.
	blankProbe = 1 << 20
	logLimit   = 4096
)

// 실패 코드. 페이지가 이 코드로 사람 말을 고른다.
const (
	CodeDevice     = "device"     // 장치가 없거나 블록 장치가 아님
	CodeUnreadable = "unreadable" // 장치를 읽을 수 없음(변조, 열쇠 불일치 등)
	CodeUnknownFS  = "unknown-fs" // 알아볼 수 없는 파일 시스템이 있음
	CodeFormat     = "format"     // 포맷 실패
	CodeRepair     = "repair"     // fsck가 고치지 못함
	CodeMount      = "mount"      // 붙이기 실패
	CodeAccounts   = "accounts"   // 홈 폴더 보정 실패
	CodeInternal   = "internal"   // 그 밖의 오류
	exitFsckReboot = 2            // e2fsck -p가 고치고 끝낸 종료 코드의 상한(1 고침, 2 고침+다시 시작 권고)
)

// Error는 코드가 붙은 실패다.
type Error struct {
	Code    string
	Message string
	Err     error
}

func (e *Error) Error() string {
	if e.Err != nil {
		return e.Code + ": " + e.Message + ": " + e.Err.Error()
	}
	return e.Code + ": " + e.Message
}
func (e *Error) Unwrap() error { return e.Err }

func fail(code, message string, err error) *Error {
	return &Error{Code: code, Message: message, Err: err}
}

// RunResult는 외부 프로그램 한 번의 결과다. 종료 코드가 0이 아닌 것은 오류가 아니다.
type RunResult struct {
	Stdout   string
	Output   string
	ExitCode int
}

// Guest는 게스트 안의 시스템 접근을 한곳에 모은다. 시험은 이 필드를 가짜로 바꾼다.
type Guest struct {
	// Root는 모든 경로의 앞에 붙는 접두어다. 시험이 임시 폴더로 바꾼다. 비우면 실제 루트다.
	Root string
	// Run은 외부 프로그램을 실행한다. 시작 자체가 실패한 경우에만 오류를 돌려준다.
	Run func(ctx context.Context, name string, args ...string) (RunResult, error)
	// Chown은 소유자를 바꾼다.
	Chown func(path string, uid, gid int) error
	// Now는 상태 파일의 시각이다.
	Now func() time.Time
}

// NewGuest는 실제 게스트용 구현을 만든다.
func NewGuest() *Guest {
	return &Guest{Run: runCommand, Chown: os.Lchown, Now: time.Now}
}

func runCommand(ctx context.Context, name string, args ...string) (RunResult, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	var stdout, combined bytes.Buffer
	cmd.Stdout = io.MultiWriter(&stdout, &combined)
	cmd.Stderr = &combined
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return RunResult{Stdout: stdout.String(), Output: combined.String()}, nil
	case errors.As(err, &exit):
		return RunResult{Stdout: stdout.String(), Output: combined.String(), ExitCode: exit.ExitCode()}, nil
	default:
		return RunResult{}, err
	}
}

func (g *Guest) path(p string) string {
	if g.Root == "" {
		return p
	}
	return filepath.Join(g.Root, p)
}

// OpenOptions는 Open의 입력이다.
type OpenOptions struct {
	Device     string // 페이지가 붙인 홈 디스크(예: /dev/wdc)
	KeepLogins bool   // Chromium 프로필을 /home 안에 둠
}

// Fsck는 열 때 돈 검사 결과다.
type Fsck struct {
	ExitCode int    `json:"exitCode"`
	Summary  string `json:"summary"`
}

// State는 열린 저장소의 상태다. 상태 파일과 Open의 출력이 같은 모양이다.
type State struct {
	Device     string   `json:"device"`
	Created    bool     `json:"created"`
	Mounted    bool     `json:"mounted"`
	Fsck       *Fsck    `json:"fsck,omitempty"`
	Notes      []string `json:"notes,omitempty"`
	KeepLogins bool     `json:"keepLogins"`
	ProfileDir string   `json:"profileDir"`
	OpenedAt   string   `json:"openedAt"`
}

func clip(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > logLimit {
		return s[:logLimit] + "…"
	}
	return s
}

// Open은 홈 디스크를 /home에 붙이고 홈 폴더와 프로필 자리를 맞춘다.
func (g *Guest) Open(ctx context.Context, o OpenOptions) (*State, error) {
	if o.Device == "" || !filepath.IsAbs(o.Device) || strings.ContainsAny(o.Device, "\x00\r\n") {
		return nil, fail(CodeDevice, "invalid device path", nil)
	}
	info, err := os.Stat(g.path(o.Device))
	if err != nil {
		return nil, fail(CodeDevice, "device unavailable", err)
	}
	if g.Root == "" && (info.Mode()&os.ModeDevice == 0 || info.Mode()&os.ModeCharDevice != 0) {
		return nil, fail(CodeDevice, o.Device+" is not a block device", nil)
	}
	state := &State{Device: o.Device, KeepLogins: o.KeepLogins}
	home := g.path(HomeMount)
	if g.mountedFrom(o.Device) {
		// 같은 장치가 이미 붙어 있으면 홈 폴더만 다시 맞춘다.
		state.Mounted = true
	} else {
		if err := g.prepareDevice(ctx, o, state); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(home, 0o755); err != nil {
			return nil, fail(CodeMount, "cannot create the mount point", err)
		}
		res, err := g.Run(ctx, "mount", "-t", "ext4", "-o", "noatime,nosuid,nodev", o.Device, HomeMount)
		if err != nil {
			return nil, fail(CodeMount, "mount did not start", err)
		}
		if res.ExitCode != 0 {
			return nil, fail(CodeMount, clip(res.Output), nil)
		}
		state.Mounted = true
		if !state.Created {
			// 파일 시스템이 장치보다 작으면 늘린다. 이미 맞으면 아무 일도 하지 않는다. 실패해도 열기는 계속하고 상태에 남긴다.
			res, err := g.Run(ctx, "resize2fs", o.Device)
			if err != nil {
				state.Notes = append(state.Notes, "resize2fs did not start: "+err.Error())
			} else if res.ExitCode != 0 {
				state.Notes = append(state.Notes, "resize2fs: "+clip(res.Output))
			}
		}
	}
	if err := g.ensureHomes(); err != nil {
		return nil, err
	}
	profile, err := g.prepareProfile(o.KeepLogins)
	if err != nil {
		return nil, err
	}
	state.ProfileDir = profile
	state.OpenedAt = g.Now().UTC().Format(time.RFC3339)
	if err := g.writeState(state); err != nil {
		return nil, fail(CodeInternal, "cannot write the state file", err)
	}
	return state, nil
}

// prepareDevice는 장치의 파일 시스템을 확인하고, 비어 있으면 만들고, 있으면 검사한다.
func (g *Guest) prepareDevice(ctx context.Context, o OpenOptions, state *State) error {
	res, err := g.Run(ctx, "blkid", "-o", "value", "-s", "TYPE", o.Device)
	if err != nil {
		return fail(CodeInternal, "blkid did not start", err)
	}
	kind := strings.TrimSpace(res.Output)
	switch {
	case res.ExitCode == 0 && kind == "ext4":
		return g.repair(ctx, o.Device, state)
	case res.ExitCode == 0 && kind != "":
		return fail(CodeUnknownFS, fmt.Sprintf("the disk holds a %q file system", kind), nil)
	case res.ExitCode != 0 && res.ExitCode != 2:
		// 2는 "알아볼 수 있는 것이 없음"이다. 그 밖의 실패는 읽기 오류일 수 있어 포맷하지 않는다.
		return fail(CodeUnreadable, clip(res.Output), nil)
	}
	blank, err := g.blank(o.Device)
	if err != nil {
		return fail(CodeUnreadable, "cannot read the disk", err)
	}
	if !blank {
		return fail(CodeUnknownFS, "the disk has data but no file system I recognise", nil)
	}
	res, err = g.Run(ctx, "mke2fs", "-q", "-t", "ext4", "-b", "4096", "-m", "1", "-L", Label,
		"-E", "lazy_itable_init=1,lazy_journal_init=1,nodiscard", o.Device)
	if err != nil {
		return fail(CodeFormat, "mke2fs did not start", err)
	}
	if res.ExitCode != 0 {
		return fail(CodeFormat, clip(res.Output), nil)
	}
	state.Created = true
	return nil
}

// repair는 e2fsck -p로 저널을 되살리고 가벼운 오류를 고친다. 못 고치면 한 번 더 강하게 시도한다.
func (g *Guest) repair(ctx context.Context, device string, state *State) error {
	res, err := g.Run(ctx, "e2fsck", "-p", device)
	if err != nil {
		return fail(CodeRepair, "e2fsck did not start", err)
	}
	if res.ExitCode > exitFsckReboot {
		first := clip(res.Output)
		res, err = g.Run(ctx, "e2fsck", "-f", "-y", device)
		if err != nil {
			return fail(CodeRepair, "e2fsck did not start", err)
		}
		if res.ExitCode > exitFsckReboot {
			return fail(CodeRepair, "the file system could not be repaired: "+first+" / "+clip(res.Output), nil)
		}
	}
	state.Fsck = &Fsck{ExitCode: res.ExitCode, Summary: lastLine(res.Output)}
	return nil
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// blank는 장치의 앞부분이 전부 0인지 본다.
func (g *Guest) blank(device string) (bool, error) {
	f, err := os.Open(g.path(device))
	if err != nil {
		return false, err
	}
	defer f.Close()
	buf := make([]byte, blankProbe)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return false, err
	}
	for _, b := range buf[:n] {
		if b != 0 {
			return false, nil
		}
	}
	return true, nil
}

// mountedFrom은 /home에 이 장치가 붙어 있는지 /proc/mounts로 확인한다. 심볼릭 링크 장치 경로도 함께 비교한다.
func (g *Guest) mountedFrom(device string) bool {
	data, err := os.ReadFile(g.path("/proc/mounts"))
	if err != nil {
		return false
	}
	resolved, err := filepath.EvalSymlinks(g.path(device))
	if err == nil && g.Root != "" {
		if rel, rerr := filepath.Rel(g.Root, resolved); rerr == nil && filepath.IsLocal(rel) {
			resolved = "/" + rel
		}
	}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[1] != HomeMount {
			continue
		}
		if f[0] == device || (resolved != "" && f[0] == resolved) {
			return true
		}
		if mounted, err := filepath.EvalSymlinks(g.path(f[0])); err == nil && resolved != "" {
			if g.Root != "" {
				if rel, rerr := filepath.Rel(g.Root, mounted); rerr == nil && filepath.IsLocal(rel) {
					mounted = "/" + rel
				}
			}
			if mounted == resolved {
				return true
			}
		}
	}
	return false
}

type account struct {
	name     string
	uid, gid int
	home     string
}

// homeAccounts는 /etc/passwd에서 /home 아래에 홈이 있는 일반 계정을 찾는다.
func (g *Guest) homeAccounts() ([]account, error) {
	data, err := os.ReadFile(g.path("/etc/passwd"))
	if err != nil {
		return nil, err
	}
	var list []account
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Split(line, ":")
		if len(f) < 6 {
			continue
		}
		uid, err1 := strconv.Atoi(f[2])
		gid, err2 := strconv.Atoi(f[3])
		home := filepath.Clean(f[5])
		if err1 != nil || err2 != nil || uid < 1000 || uid == 65534 {
			continue
		}
		if filepath.Dir(home) != HomeMount {
			continue
		}
		list = append(list, account{name: f[0], uid: uid, gid: gid, home: home})
	}
	return list, nil
}

// ensureHomes는 계정마다 홈 폴더를 만들고(새 디스크는 /etc/skel을 복사) 소유자와 권한을 바로잡는다.
// 심볼릭 링크나 일반 파일이 홈 자리를 차지하고 있으면 따라가지 않고 거절한다.
func (g *Guest) ensureHomes() error {
	accounts, err := g.homeAccounts()
	if err != nil {
		return fail(CodeAccounts, "cannot read the account list", err)
	}
	homeRoot, err := os.OpenRoot(g.path(HomeMount))
	if err != nil {
		return fail(CodeAccounts, "cannot open "+HomeMount, err)
	}
	defer homeRoot.Close()
	for _, a := range accounts {
		base := filepath.Base(a.home)
		dir := g.path(a.home)
		info, statErr := homeRoot.Lstat(base)
		fresh := errors.Is(statErr, os.ErrNotExist)
		if fresh {
			if err := homeRoot.Mkdir(base, 0o700); err != nil {
				return fail(CodeAccounts, "cannot create "+a.home, err)
			}
			if err := g.copySkeleton(homeRoot, base, dir, a); err != nil {
				return fail(CodeAccounts, "cannot copy the skeleton into "+a.home, err)
			}
		} else if statErr != nil {
			return fail(CodeAccounts, "cannot inspect "+a.home, statErr)
		} else if !info.IsDir() {
			return fail(CodeAccounts, a.home+" is not a directory", nil)
		}
		if err := g.Chown(dir, a.uid, a.gid); err != nil {
			return fail(CodeAccounts, "cannot change the owner of "+a.home, err)
		}
		if err := homeRoot.Chmod(base, 0o700); err != nil {
			return fail(CodeAccounts, "cannot change the mode of "+a.home, err)
		}
	}
	return nil
}

func (g *Guest) copySkeleton(homeRoot *os.Root, base, dir string, a account) error {
	skel := g.path("/etc/skel")
	entries, err := os.ReadDir(skel)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	userRoot, err := homeRoot.OpenRoot(base)
	if err != nil {
		return err
	}
	defer userRoot.Close()
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(skel, e.Name()))
		if err != nil {
			return err
		}
		if err := userRoot.WriteFile(e.Name(), data, 0o644); err != nil {
			return err
		}
		if err := g.Chown(filepath.Join(dir, e.Name()), a.uid, a.gid); err != nil {
			return err
		}
	}
	return nil
}

// prepareProfile은 Chromium 프로필 자리를 정한다. 꺼져 있으면 /home 안의 옛 프로필을 지운다.
// 모든 경로 확인과 삭제·생성은 /home/browser 아래로 가둬 심볼릭 링크를 통한 권한 상승을 막는다.
func (g *Guest) prepareProfile(keep bool) (string, error) {
	browserHome := filepath.Join(HomeMount, "browser")
	relProfile, err := filepath.Rel(browserHome, KeptProfile)
	if err != nil || !filepath.IsLocal(relProfile) {
		return "", fail(CodeInternal, "invalid kept profile path", err)
	}
	browserRoot, err := os.OpenRoot(g.path(browserHome))
	if err != nil {
		if !keep && errors.Is(err, os.ErrNotExist) {
			return MemoryProfile, nil
		}
		return "", fail(CodeAccounts, "cannot open the browser home folder", err)
	}
	defer browserRoot.Close()
	parts := strings.Split(relProfile, string(filepath.Separator))
	if !keep {
		// 중간 경로가 심볼릭 링크면 따라가지 않고 거절한다.
		cur := ""
		for i, part := range parts {
			if cur == "" {
				cur = part
			} else {
				cur = filepath.Join(cur, part)
			}
			info, lerr := browserRoot.Lstat(cur)
			if errors.Is(lerr, os.ErrNotExist) {
				return MemoryProfile, nil
			}
			if lerr != nil {
				return "", fail(CodeAccounts, "cannot inspect the kept browser profile", lerr)
			}
			if i < len(parts)-1 && !info.IsDir() {
				return "", fail(CodeAccounts, "browser profile parent is not a directory", nil)
			}
		}
		if err := browserRoot.RemoveAll(relProfile); err != nil {
			return "", fail(CodeAccounts, "cannot remove the kept browser profile", err)
		}
		return MemoryProfile, nil
	}
	accounts, err := g.homeAccounts()
	if err != nil {
		return "", fail(CodeAccounts, "cannot read the account list", err)
	}
	var owner *account
	for i := range accounts {
		if accounts[i].name == "browser" {
			owner = &accounts[i]
		}
	}
	if owner == nil {
		return "", fail(CodeAccounts, "the browser account has no home under /home", nil)
	}
	// 부모 폴더(.config)부터 심볼릭 링크가 아닌 실제 디렉터리인지 확인하며 소유자와 권한을 맞춘다.
	cur := ""
	for _, part := range parts {
		if cur == "" {
			cur = part
		} else {
			cur = filepath.Join(cur, part)
		}
		info, lerr := browserRoot.Lstat(cur)
		if errors.Is(lerr, os.ErrNotExist) {
			if err := browserRoot.Mkdir(cur, 0o700); err != nil {
				return "", fail(CodeAccounts, "cannot create the browser profile folder", err)
			}
		} else if lerr != nil {
			return "", fail(CodeAccounts, "cannot inspect the browser profile folder", lerr)
		} else if !info.IsDir() {
			return "", fail(CodeAccounts, "browser profile path is not a directory", nil)
		}
		if err := g.Chown(filepath.Join(g.path(browserHome), cur), owner.uid, owner.gid); err != nil {
			return "", fail(CodeAccounts, "cannot change the owner of the browser profile folder", err)
		}
		if err := browserRoot.Chmod(cur, 0o700); err != nil {
			return "", fail(CodeAccounts, "cannot change the mode of the browser profile folder", err)
		}
	}
	return KeptProfile, nil
}

func (g *Guest) stateFile() string { return filepath.Join(g.path(StateDir), "state.json") }

func (g *Guest) writeState(s *State) error {
	if err := os.MkdirAll(g.path(StateDir), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := g.stateFile() + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, g.stateFile())
}

// ReadState는 상태 파일을 읽는다. 없으면 nil이다.
func (g *Guest) ReadState() *State {
	data, err := os.ReadFile(g.stateFile())
	if err != nil {
		return nil
	}
	var s State
	if json.Unmarshal(data, &s) != nil {
		return nil
	}
	return &s
}

// Usage는 /home의 용량이다.
type Usage struct {
	Mounted        bool   `json:"mounted"`
	TotalBytes     uint64 `json:"totalBytes"`
	UsedBytes      uint64 `json:"usedBytes"`
	AvailableBytes uint64 `json:"availableBytes"`
}

// Status는 /home의 용량을 돌려준다. 붙어 있지 않으면 Mounted가 false다.
func (g *Guest) Status() (*Usage, error) {
	state := g.ReadState()
	if state == nil || !state.Mounted {
		return &Usage{}, nil
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(g.path(HomeMount), &st); err != nil {
		return nil, fail(CodeInternal, "cannot read the disk usage", err)
	}
	size := uint64(st.Bsize)
	return &Usage{
		Mounted:        true,
		TotalBytes:     uint64(st.Blocks) * size,
		UsedBytes:      (uint64(st.Blocks) - uint64(st.Bfree)) * size,
		AvailableBytes: uint64(st.Bavail) * size,
	}, nil
}

// CheckResult는 얼린 상태에서 돌린 읽기 전용 검사의 결과다.
type CheckResult struct {
	ExitCode int    `json:"exitCode"`
	Output   string `json:"output"`
}

// Check는 /home을 잠시 얼려 저널을 비운 뒤 e2fsck -fn으로 읽기 전용 정밀 검사를 한다.
// 붙어 있는 채로 돌려도 얼린 동안은 디스크가 일관되어 오탐이 없다.
func (g *Guest) Check(ctx context.Context) (result *CheckResult, err error) {
	state := g.ReadState()
	if state == nil || !state.Mounted {
		return nil, fail(CodeDevice, "storage is not open", nil)
	}
	res, err := g.Run(ctx, "fsfreeze", "-f", HomeMount)
	if err != nil || res.ExitCode != 0 {
		return nil, fail(CodeInternal, "cannot freeze "+HomeMount+": "+clip(res.Output), err)
	}
	defer func() {
		tres, terr := g.Run(context.WithoutCancel(ctx), "fsfreeze", "-u", HomeMount)
		if err == nil && (terr != nil || tres.ExitCode != 0) {
			result = nil
			err = fail(CodeInternal, "cannot thaw "+HomeMount+": "+clip(tres.Output), terr)
		}
	}()
	res, err = g.Run(ctx, "e2fsck", "-f", "-n", state.Device)
	if err != nil {
		return nil, fail(CodeRepair, "e2fsck did not start", err)
	}
	return &CheckResult{ExitCode: res.ExitCode, Output: clip(res.Output)}, nil
}
