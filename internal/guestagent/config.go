package guestagent

import (
	"context"
	"fmt"
	"os"
	"os/user"
	"strconv"
	"syscall"
	"time"

	"github.com/lawnect/sandboxer/internal/guest/storage"
)

// Account는 게스트 계정 하나의 자격이다.
type Account struct {
	Name string
	UID  int
	GID  int
	Home string
	// Inherit이 참이면 자식이 데몬과 같은 자격으로 돈다(시험 전용: root가 아닌 호스트에서 돌릴 때).
	Inherit bool
}

// LookupAccount는 /etc/passwd에서 계정을 찾는다.
func LookupAccount(name string) (Account, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return Account{}, err
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return Account{}, err
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return Account{}, err
	}
	if uid == 0 {
		return Account{}, fmt.Errorf("account %q is root", name)
	}
	return Account{Name: name, UID: uid, GID: gid, Home: u.HomeDir}, nil
}

// credential은 자식 프로세스에 줄 자격이다. 보조 그룹은 비워 root의 그룹이 새지 않게 한다.
// root(uid 0)로는 절대 만들지 않는다: agent·browser 요청으로 하는 동작은 root 자격이 되면 안 된다.
func (a Account) credential() (*syscall.Credential, error) {
	if a.Inherit {
		return nil, nil
	}
	if a.UID <= 0 || a.GID < 0 {
		return nil, fmt.Errorf("account %q has no unprivileged identity", a.Name)
	}
	return &syscall.Credential{Uid: uint32(a.UID), Gid: uint32(a.GID), Groups: []uint32{}}, nil
}

// Config는 데몬 설정이다. 한도는 모두 요청마다 더 낮출 수 있지만 높일 수는 없다.
type Config struct {
	Build string

	Agent   Account
	Browser Account

	MaxExec            int
	DefaultExecTimeout time.Duration
	MaxExecTimeout     time.Duration
	DefaultOutputBytes int64
	MaxOutputBytes     int64

	// 한 번에 읽을 수 있는 파일 바이트와 목록 항목의 상한.
	MaxReadBytes   int64
	MaxListEntries int

	// 데몬 자신의 실행 파일. 보조 프로세스를 같은 파일의 하위 명령으로 띄운다.
	Self string
	// 시험에서 하위 명령 실행 방식을 바꾼다. 비어 있으면 [Self, 하위 명령...]이다.
	HelperCommand func(args ...string) []string

	Paths Paths

	// 시험에서 화면 서버 확인·시작과 Chromium 실행 명령을 바꾼다. nil이면 실제 게스트 동작이다.
	DisplayRunning func(ctx context.Context) bool
	StartDisplay   func(ctx context.Context) error
	BrowserCommand func(flags []string, url string) []string
}

// Paths는 게스트 안의 고정 경로다. 시험에서 바꾼다.
type Paths struct {
	DisplayDir string
	BrowserDir string
	Chromium   string
	// KeptProfile은 "사이트 로그인 유지"가 켜졌을 때 Chromium 프로필 자리다(데이터 디스크의 browser 홈 안).
	// 폴더는 저장소 열기(storage open)가 만든다. 꺼졌을 때의 자리는 BrowserDir 아래 profile(메모리)이다.
	KeptProfile string
}

func (c Config) withDefaults() Config {
	if c.MaxExec <= 0 {
		c.MaxExec = 8
	}
	if c.DefaultExecTimeout <= 0 {
		c.DefaultExecTimeout = 120 * time.Second
	}
	if c.MaxExecTimeout <= 0 {
		c.MaxExecTimeout = time.Hour
	}
	if c.DefaultOutputBytes <= 0 {
		c.DefaultOutputBytes = 8 << 20
	}
	if c.MaxOutputBytes <= 0 {
		c.MaxOutputBytes = 64 << 20
	}
	if c.MaxReadBytes <= 0 {
		c.MaxReadBytes = 256 << 20
	}
	if c.MaxListEntries <= 0 {
		c.MaxListEntries = 20000
	}
	if c.Self == "" {
		if exe, err := os.Executable(); err == nil {
			c.Self = exe
		}
	}
	if c.Paths.DisplayDir == "" {
		c.Paths.DisplayDir = "/run/sandboxer-display"
	}
	if c.Paths.BrowserDir == "" {
		c.Paths.BrowserDir = "/run/sandboxer-browser"
	}
	if c.Paths.Chromium == "" {
		c.Paths.Chromium = "chromium"
	}
	if c.Paths.KeptProfile == "" {
		c.Paths.KeptProfile = storage.KeptProfile
	}
	if c.Build == "" {
		c.Build = "dev"
	}
	return c
}

// helper는 하위 명령의 실행 인자를 돌려준다.
func (c Config) helper(args ...string) []string {
	if c.HelperCommand != nil {
		return c.HelperCommand(args...)
	}
	return append([]string{c.Self}, args...)
}
