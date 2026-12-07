package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// call은 가짜 Run이 받은 호출 하나다.
type call struct {
	name string
	args []string
}

func (c call) String() string { return c.name + " " + strings.Join(c.args, " ") }

type chown struct {
	path     string
	uid, gid int
}

// rig는 임시 루트와 가짜 외부 프로그램을 묶어 준다.
type rig struct {
	t      *testing.T
	root   string
	g      *Guest
	calls  []call
	chowns []chown
	// answers는 "이름 인자…" 문자열의 앞부분이 맞는 첫 항목으로 답한다.
	answers []answer
}

type answer struct {
	prefix string
	res    RunResult
	err    error
	do     func(r *rig)
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, root: t.TempDir()}
	r.g = &Guest{
		Root: r.root,
		Now:  func() time.Time { return time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC) },
		Chown: func(path string, uid, gid int) error {
			r.chowns = append(r.chowns, chown{path, uid, gid})
			return nil
		},
		Run: func(_ context.Context, name string, args ...string) (RunResult, error) {
			c := call{name, args}
			r.calls = append(r.calls, c)
			for _, a := range r.answers {
				if strings.HasPrefix(c.String(), a.prefix) {
					if a.do != nil {
						a.do(r)
					}
					return a.res, a.err
				}
			}
			return RunResult{}, nil
		},
	}
	r.write("/etc/passwd", "root:x:0:0:root:/root:/bin/bash\n"+
		"user:x:1000:1000::/home/user:/bin/bash\n"+
		"agent:x:1001:1001::/home/agent:/bin/sh\n"+
		"browser:x:1002:1002::/home/browser:/bin/sh\n"+
		"nobody:x:65534:65534:nobody:/nonexistent:/usr/sbin/nologin\n"+
		"svc:x:1500:1500::/var/lib/svc:/usr/sbin/nologin\n")
	r.write("/etc/skel/.profile", "# profile\n")
	r.write("/dev/wdc", "") // 빈 장치(0바이트 = 전부 0)
	return r
}

func (r *rig) write(path, content string) {
	r.t.Helper()
	full := filepath.Join(r.root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) answer(prefix string, res RunResult) {
	r.answers = append(r.answers, answer{prefix: prefix, res: res})
}

func (r *rig) ran(prefix string) bool {
	for _, c := range r.calls {
		if strings.HasPrefix(c.String(), prefix) {
			return true
		}
	}
	return false
}

func (r *rig) order() []string {
	var names []string
	for _, c := range r.calls {
		names = append(names, c.name)
	}
	return names
}

func mustErrorCode(t *testing.T, err error, code string) {
	t.Helper()
	var coded *Error
	if !errors.As(err, &coded) || coded.Code != code {
		t.Fatalf("error = %v, want code %q", err, code)
	}
}

func TestOpenFormatsABlankDiskAndMounts(t *testing.T) {
	r := newRig(t)
	r.answer("blkid", RunResult{ExitCode: 2})
	state, err := r.g.Open(context.Background(), OpenOptions{Device: "/dev/wdc"})
	if err != nil {
		t.Fatal(err)
	}
	if !state.Created || !state.Mounted || state.Fsck != nil {
		t.Fatalf("state = %+v", state)
	}
	if got := strings.Join(r.order(), ","); got != "blkid,mke2fs,mount" {
		t.Fatalf("order = %s", got)
	}
	if !r.ran("mke2fs -q -t ext4 -b 4096 -m 1 -L sbxhome") {
		t.Fatalf("mke2fs args: %v", r.calls)
	}
	if !r.ran("mount -t ext4 -o noatime,nosuid,nodev /dev/wdc /home") {
		t.Fatalf("mount args: %v", r.calls)
	}
	if r.ran("resize2fs") {
		t.Fatal("a fresh file system fills the device already; no resize expected")
	}
}

func TestOpenRefusesToFormatADiskWithData(t *testing.T) {
	r := newRig(t)
	r.answer("blkid", RunResult{ExitCode: 2})
	r.write("/dev/wdc", "\x00\x00\x00 something non-zero\x00")
	_, err := r.g.Open(context.Background(), OpenOptions{Device: "/dev/wdc"})
	mustErrorCode(t, err, CodeUnknownFS)
	if r.ran("mke2fs") || r.ran("mount") {
		t.Fatalf("must not touch a disk with unknown data: %v", r.calls)
	}
}

func TestOpenDoesNotFormatWhenBlkidFailsToRead(t *testing.T) {
	r := newRig(t)
	r.answer("blkid", RunResult{ExitCode: 4, Output: "error: Input/output error"})
	_, err := r.g.Open(context.Background(), OpenOptions{Device: "/dev/wdc"})
	mustErrorCode(t, err, CodeUnreadable)
	if r.ran("mke2fs") {
		t.Fatal("a read failure must never lead to a format")
	}
}

func TestOpenRefusesAnotherFileSystem(t *testing.T) {
	r := newRig(t)
	r.answer("blkid", RunResult{Output: "xfs\n"})
	_, err := r.g.Open(context.Background(), OpenOptions{Device: "/dev/wdc"})
	mustErrorCode(t, err, CodeUnknownFS)
	if r.ran("mke2fs") || r.ran("e2fsck") {
		t.Fatalf("calls = %v", r.calls)
	}
}

func TestOpenChecksAnExistingFileSystemBeforeMounting(t *testing.T) {
	r := newRig(t)
	r.answer("blkid", RunResult{Output: "ext4\n"})
	r.answer("e2fsck -p", RunResult{ExitCode: 1, Output: "sbxhome: recovering journal\nsbxhome: 12/524288 files\n"})
	state, err := r.g.Open(context.Background(), OpenOptions{Device: "/dev/wdc"})
	if err != nil {
		t.Fatal(err)
	}
	if state.Created || state.Fsck == nil || state.Fsck.ExitCode != 1 || state.Fsck.Summary != "sbxhome: 12/524288 files" {
		t.Fatalf("state = %+v fsck=%+v", state, state.Fsck)
	}
	if got := strings.Join(r.order(), ","); got != "blkid,e2fsck,mount,resize2fs" {
		t.Fatalf("order = %s", got)
	}
}

func TestOpenRepairsHarderWhenPreenFails(t *testing.T) {
	r := newRig(t)
	r.answer("blkid", RunResult{Output: "ext4\n"})
	r.answer("e2fsck -p", RunResult{ExitCode: 4, Output: "UNEXPECTED INCONSISTENCY"})
	r.answer("e2fsck -f -y", RunResult{ExitCode: 1, Output: "fixed\n"})
	state, err := r.g.Open(context.Background(), OpenOptions{Device: "/dev/wdc"})
	if err != nil {
		t.Fatal(err)
	}
	if state.Fsck.ExitCode != 1 {
		t.Fatalf("fsck = %+v", state.Fsck)
	}
}

func TestOpenFailsWhenTheFileSystemCannotBeRepaired(t *testing.T) {
	r := newRig(t)
	r.answer("blkid", RunResult{Output: "ext4\n"})
	r.answer("e2fsck", RunResult{ExitCode: 8, Output: "cannot continue"})
	_, err := r.g.Open(context.Background(), OpenOptions{Device: "/dev/wdc"})
	mustErrorCode(t, err, CodeRepair)
	if r.ran("mount") {
		t.Fatal("an unrepaired file system must not be mounted")
	}
}

func TestOpenReportsMountFailure(t *testing.T) {
	r := newRig(t)
	r.answer("blkid", RunResult{Output: "ext4\n"})
	r.answer("mount", RunResult{ExitCode: 32, Output: "mount: wrong fs type"})
	_, err := r.g.Open(context.Background(), OpenOptions{Device: "/dev/wdc"})
	mustErrorCode(t, err, CodeMount)
	if !strings.Contains(err.Error(), "wrong fs type") {
		t.Fatalf("the real reason must be kept: %v", err)
	}
}

func TestOpenNotesAResizeFailureAndContinues(t *testing.T) {
	r := newRig(t)
	r.answer("blkid", RunResult{Output: "ext4\n"})
	r.answer("resize2fs", RunResult{ExitCode: 1, Output: "resize2fs: no space"})
	state, err := r.g.Open(context.Background(), OpenOptions{Device: "/dev/wdc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Notes) != 1 || !strings.Contains(state.Notes[0], "no space") {
		t.Fatalf("notes = %v", state.Notes)
	}
}

func TestOpenIsIdempotentWhenAlreadyMounted(t *testing.T) {
	r := newRig(t)
	if err := os.MkdirAll(filepath.Join(r.root, "home"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.write("/proc/mounts", "/dev/wdc /home ext4 rw,noatime 0 0\n")
	state, err := r.g.Open(context.Background(), OpenOptions{Device: "/dev/wdc"})
	if err != nil {
		t.Fatal(err)
	}
	if !state.Mounted || len(r.calls) != 0 {
		t.Fatalf("a mounted disk is left alone: state=%+v calls=%v", state, r.calls)
	}
}

func TestOpenCreatesPrivateHomesFromTheSkeleton(t *testing.T) {
	r := newRig(t)
	r.answer("blkid", RunResult{ExitCode: 2})
	if _, err := r.g.Open(context.Background(), OpenOptions{Device: "/dev/wdc"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"agent", "browser", "user"} {
		dir := filepath.Join(r.root, "home", name)
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o700 {
			t.Fatalf("%s mode = %v", name, info.Mode().Perm())
		}
		if _, err := os.Stat(filepath.Join(dir, ".profile")); err != nil {
			t.Fatalf("%s lacks the skeleton: %v", name, err)
		}
	}
	for _, name := range []string{"svc", "nobody"} {
		if _, err := os.Stat(filepath.Join(r.root, "home", name)); err == nil {
			t.Fatalf("%s must not get a home", name)
		}
	}
	var seen = map[string]int{}
	for _, c := range r.chowns {
		if filepath.Base(c.path) == "agent" {
			seen["agent"] = c.uid
		}
		if filepath.Base(c.path) == "browser" {
			seen["browser"] = c.uid
		}
	}
	if seen["agent"] != 1001 || seen["browser"] != 1002 {
		t.Fatalf("owners = %v", seen)
	}
}

func TestOpenFixesLoosePermissionsOfExistingHomes(t *testing.T) {
	r := newRig(t)
	r.answer("blkid", RunResult{Output: "ext4\n"})
	dir := filepath.Join(r.root, "home", "agent")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "keep"), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := r.g.Open(context.Background(), OpenOptions{Device: "/dev/wdc"}); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(dir)
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("mode = %v", info.Mode().Perm())
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "keep")); string(b) != "data" {
		t.Fatal("existing files must stay")
	}
	// 이미 있는 폴더에는 뼈대를 다시 복사하지 않는다.
	if _, err := os.Stat(filepath.Join(dir, ".profile")); err == nil {
		t.Fatal("the skeleton belongs to new homes only")
	}
}

func TestProfileInMemoryByDefaultAndRemovedWhenLoginsAreOff(t *testing.T) {
	r := newRig(t)
	r.answer("blkid", RunResult{Output: "ext4\n"})
	kept := filepath.Join(r.root, KeptProfile)
	if err := os.MkdirAll(kept, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kept, "Cookies"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	state, err := r.g.Open(context.Background(), OpenOptions{Device: "/dev/wdc", KeepLogins: false})
	if err != nil {
		t.Fatal(err)
	}
	if state.ProfileDir != MemoryProfile {
		t.Fatalf("profile = %s", state.ProfileDir)
	}
	if _, err := os.Stat(kept); err == nil {
		t.Fatal("a kept profile must be removed when the setting is off")
	}
}

func TestProfileUnderHomeWhenLoginsAreKept(t *testing.T) {
	r := newRig(t)
	r.answer("blkid", RunResult{Output: "ext4\n"})
	state, err := r.g.Open(context.Background(), OpenOptions{Device: "/dev/wdc", KeepLogins: true})
	if err != nil {
		t.Fatal(err)
	}
	if state.ProfileDir != KeptProfile {
		t.Fatalf("profile = %s", state.ProfileDir)
	}
	info, err := os.Stat(filepath.Join(r.root, KeptProfile))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("profile folder: %v %v", info, err)
	}
	var owned bool
	for _, c := range r.chowns {
		if strings.HasSuffix(c.path, ".config/sandboxer-profile") && c.uid == 1002 {
			owned = true
		}
	}
	if !owned {
		t.Fatalf("the browser account must own the profile folder: %v", r.chowns)
	}
}

func TestOpenValidatesTheDevice(t *testing.T) {
	r := newRig(t)
	_, err := r.g.Open(context.Background(), OpenOptions{Device: ""})
	mustErrorCode(t, err, CodeDevice)
	_, err = r.g.Open(context.Background(), OpenOptions{Device: "/dev/missing"})
	mustErrorCode(t, err, CodeDevice)
}

func TestStatusWithoutStateIsNotMounted(t *testing.T) {
	r := newRig(t)
	usage, err := r.g.Status()
	if err != nil || usage.Mounted {
		t.Fatalf("usage = %+v err = %v", usage, err)
	}
}

func TestStatusReadsTheMountedFileSystem(t *testing.T) {
	r := newRig(t)
	r.answer("blkid", RunResult{Output: "ext4\n"})
	if _, err := r.g.Open(context.Background(), OpenOptions{Device: "/dev/wdc"}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(r.root, "home"), 0o755); err != nil {
		t.Fatal(err)
	}
	usage, err := r.g.Status()
	if err != nil {
		t.Fatal(err)
	}
	if !usage.Mounted || usage.TotalBytes == 0 || usage.UsedBytes > usage.TotalBytes {
		t.Fatalf("usage = %+v", usage)
	}
}

func TestCheckFreezesChecksAndAlwaysThaws(t *testing.T) {
	r := newRig(t)
	r.answer("blkid", RunResult{Output: "ext4\n"})
	if _, err := r.g.Open(context.Background(), OpenOptions{Device: "/dev/wdc"}); err != nil {
		t.Fatal(err)
	}
	r.calls = nil
	r.answer("e2fsck -f -n", RunResult{ExitCode: 4, Output: "Inode 12 has a bad block"})
	result, err := r.g.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.ExitCode != 4 || !strings.Contains(result.Output, "bad block") {
		t.Fatalf("result = %+v", result)
	}
	if got := strings.Join(r.order(), ","); got != "fsfreeze,e2fsck,fsfreeze" {
		t.Fatalf("order = %s", got)
	}
	if !r.ran("fsfreeze -u /home") {
		t.Fatal("the file system must be thawed even when the check fails")
	}
}

func TestCheckRequiresAnOpenStorage(t *testing.T) {
	r := newRig(t)
	_, err := r.g.Check(context.Background())
	mustErrorCode(t, err, CodeDevice)
}
